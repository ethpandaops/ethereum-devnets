// Package genesis generates a network's genesis with
// ethereum-genesis-generator and computes its bootnodes' ENRs with
// bootnodoor, both in Docker, so CI produces the files that today's
// controller run produces.
package genesis

import (
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/decred/dcrd/dcrec/secp256k1/v4"
	"golang.org/x/crypto/sha3"
	"gopkg.in/yaml.v3"

	"github.com/ethpandaops/ethereum-devnets/internal/spec"
)

// Params are derived from the network name, so every run for a network
// agrees on them without storing them.
type Params struct {
	ChainID uint64
	// ForkSuffix is six digits; fork versions are 0x10<suffix>, 0x20<suffix>…
	ForkSuffix string
}

// Derive picks the chain ID and fork version suffix in the template's ranges
// (70 followed by seven digits, and six digits) from a hash of the name.
// genesis.chain_id replaces the derived chain ID.
func Derive(n *spec.Network) Params {
	h := sha256.Sum256([]byte("ethereum-devnets/" + n.Name))
	a := binary.BigEndian.Uint64(h[:8])
	b := binary.BigEndian.Uint64(h[8:16])
	p := Params{
		ChainID:    701000000 + a%8999999,
		ForkSuffix: fmt.Sprintf("%06d", 100000+b%899999),
	}
	if n.Genesis.ChainID > 0 {
		p.ChainID = n.Genesis.ChainID
	}
	return p
}

// Forks in activation order, with their fork version prefixes.
var Forks = []struct{ Name, Prefix string }{
	{"altair", "20"}, {"bellatrix", "30"}, {"capella", "40"}, {"deneb", "50"},
	{"electra", "60"}, {"fulu", "70"}, {"gloas", "80"}, {"heze", "90"}, {"pq", "ef"}, {"izar", "a0"},
}

const farFuture = "18446744073709551615"

// gloasGasLimit is the default of a network with Gloas: of the genesis block
// when Gloas is at genesis, and of the schedule from the Gloas epoch. Without
// a schedule, clients vote for their own 60M default.
const gloasGasLimit = 200000000

// blobRetentionEpochs is how long beacon nodes keep blobs and data columns by
// default. The generator's 4096 epochs fill the disks of small nodes within
// days.
const blobRetentionEpochs = 256

// configValues are the consensus config values that network.yaml sets apart
// from the forks, by their name in both the generator's environment and
// config.yaml.
func configValues(g spec.Genesis, includeRetention bool) [][2]string {
	var out [][2]string
	if includeRetention {
		retention := g.BlobRetentionEpochs
		if retention == 0 {
			retention = blobRetentionEpochs
		}
		epochs := strconv.Itoa(retention)
		out = [][2]string{
			{"MIN_EPOCHS_FOR_BLOB_SIDECARS_REQUESTS", epochs},
			{"MIN_EPOCHS_FOR_DATA_COLUMN_SIDECARS_REQUESTS", epochs},
		}
	}
	if e := g.AttesterSlashingsDisabledEpoch; e != nil {
		out = append(out, [2]string{"ATTESTER_SLASHINGS_DISABLED_EPOCH", strconv.Itoa(*e)})
	}
	if s := g.AttestingSet; s != nil {
		out = append(out, [2]string{"ORBIT_SIZE", strconv.Itoa(s.OrbitSize)}, [2]string{"CORE_SIZE", strconv.Itoa(s.CoreSize)})
		if c := s.CoreSweep; c != nil {
			out = append(out,
				[2]string{"CORE_SIZE_MAX", strconv.Itoa(c.MaxSize)},
				[2]string{"CORE_SIZE_CYCLE_EPOCHS", strconv.Itoa(c.Levels)},
				[2]string{"CORE_SIZE_HOLD_EPOCHS", strconv.Itoa(c.HoldEpochs)})
		}
	}
	return out
}

// gasLimitSchedule is the EIP-8261 GAS_LIMIT_SCHEDULE as the generator's
// JSON, empty for a network without Gloas.
func gasLimitSchedule(set []spec.GasLimitEntry, gloas string) (string, error) {
	if gloas == farFuture {
		if len(set) > 0 {
			return "", fmt.Errorf("genesis.gas_limit_schedule needs the gloas fork")
		}
		return "", nil
	}
	first, err := strconv.Atoi(gloas)
	if err != nil {
		return "", err
	}
	if len(set) == 0 {
		set = []spec.GasLimitEntry{{Epoch: first, GasLimit: gloasGasLimit}}
	}
	for _, e := range set {
		if e.Epoch < first {
			return "", fmt.Errorf("genesis.gas_limit_schedule: epoch %d is before gloas at epoch %d", e.Epoch, first)
		}
	}
	out, err := json.Marshal(set)
	return string(out), err
}

// ForkEpochs fills in the epochs network.yaml leaves out: forks before the
// last scheduled one activate at genesis, forks after it stay far in the
// future. Epochs must not decrease. A later fork never implies pq, the fork
// that Izar replaced.
func ForkEpochs(set map[string]int) ([]string, error) {
	last := -1
	for i, f := range Forks {
		if _, ok := set[f.Name]; ok {
			last = i
		}
	}
	out := make([]string, len(Forks))
	prev := 0
	for i, f := range Forks {
		e, ok := set[f.Name]
		switch {
		case ok:
			if e < prev {
				return nil, fmt.Errorf("genesis.forks.%s: epoch %d is before an earlier fork's epoch %d", f.Name, e, prev)
			}
			prev = e
			out[i] = strconv.Itoa(e)
		case i < last && f.Name != "pq":
			out[i] = strconv.Itoa(prev)
		default:
			out[i] = farFuture
		}
	}
	return out, nil
}

var mnemonicRe = regexp.MustCompile(`^[a-z]+( [a-z]+){11,23}$`)

// Env is the generator's values.env, as template-devnets writes it. premine
// adds EL accounts to fund at genesis, by address, such as the builder
// wallet; the generator also premines the mnemonic's first 21 accounts.
func Env(n *spec.Network, p Params, mnemonic string, timestamp int64, premine map[string]string) (string, error) {
	if !mnemonicRe.MatchString(mnemonic) {
		return "", fmt.Errorf("secret_genesis_mnemonic is not 12 to 24 lowercase words")
	}
	epochs, err := ForkEpochs(n.Genesis.Forks)
	if err != nil {
		return "", err
	}
	var b strings.Builder
	w := func(k, v string) { fmt.Fprintf(&b, "export %s=%q\n", k, v) }
	w("CHAIN_ID", strconv.FormatUint(p.ChainID, 10))
	w("EL_AND_CL_MNEMONIC", mnemonic)
	w("NUMBER_OF_VALIDATORS", strconv.Itoa(n.Genesis.Validators))
	w("GENESIS_FORK_VERSION", "0x10"+p.ForkSuffix)
	for i, f := range Forks {
		up := strings.ToUpper(f.Name)
		w(up+"_FORK_VERSION", "0x"+f.Prefix+p.ForkSuffix)
		w(up+"_FORK_EPOCH", epochs[i])
	}
	gloas := epochs[slices.IndexFunc(Forks, func(f struct{ Name, Prefix string }) bool { return f.Name == "gloas" })]
	gasLimit := n.Genesis.GasLimit
	if gasLimit == 0 && gloas == "0" {
		gasLimit = gloasGasLimit
	}
	if gasLimit > 0 {
		w("GENESIS_GASLIMIT", strconv.FormatInt(gasLimit, 10))
	}
	schedule, err := gasLimitSchedule(n.Genesis.GasLimitSchedule, gloas)
	if err != nil {
		return "", err
	}
	if schedule != "" {
		w("GAS_LIMIT_SCHEDULE", schedule)
	}
	for _, v := range configValues(n.Genesis, true) {
		w(v[0], v[1])
	}
	w("GENESIS_TIMESTAMP", strconv.FormatInt(timestamp, 10))
	w("GENESIS_DELAY", "60")
	w("WITHDRAWAL_TYPE", "0x02")
	if a := n.Genesis.WithdrawalAccount; a != nil {
		key, err := MnemonicKey(mnemonic, *a)
		if err != nil {
			return "", err
		}
		addr, err := Address(key)
		if err != nil {
			return "", err
		}
		w("WITHDRAWAL_ADDRESS", addr)
	}
	if pq := n.Genesis.PQ; pq != nil {
		w("XMSS_LEAVES", pq.XMSSLeaves)
		w("VRF_SLOTS", pq.VRFSlots)
	}
	if t := n.Genesis.BalanceTiers; t != "" {
		w("VALIDATOR_BALANCE_TIERS", t)
	}
	if c := n.Genesis.BalanceTierChunk; c > 0 {
		w("VALIDATOR_BALANCE_TIER_CHUNK", strconv.Itoa(c))
	}
	if n.Genesis.PQKeys != "" {
		// Generate mounts the key set's .json and .bin here; the generator
		// takes every validator's public key from them instead of deriving it.
		w("XMSS_PUBKEY_CACHE", PQCacheDir)
	}
	// arbitrum, optimism, lido, as in template-devnets.
	addrs := map[string]map[string]string{
		"0x9a97ee9d32a0d68406e32b34c92afb81ce2bc467": {"balance": "100000ETH"},
		"0x107781Bc6FA8f66B843f4216fd6D5862D3aa4fcd": {"balance": "100000ETH"},
		"0x118A1030baf8Fa56f9B8235C163d3112FA8c3b89": {"balance": "100000ETH"},
	}
	for addr, balance := range premine {
		addrs[addr] = map[string]string{"balance": balance}
	}
	js, err := json.Marshal(addrs)
	if err != nil {
		return "", err
	}
	fmt.Fprintf(&b, "export EL_PREMINE_ADDRS='%s'\n", js)
	return b.String(), nil
}

// mnemonics is the generator's mnemonics.yaml for a network with
// genesis.credentials_0x00 or credentials_0x01: the one mnemonic as
// consecutive entries in index order, so every validator keeps its key. The
// generator fills in the variables, so the file holds no secret. It ignores
// wd_address for 0x00 and derives the withdrawal key from the mnemonic.
func mnemonics(n *spec.Network) string {
	var b strings.Builder
	entry := func(start, end int, prefix string) {
		if start < end {
			fmt.Fprintf(&b, `- mnemonic: "${EL_AND_CL_MNEMONIC}"
  name: "main-mnemonic"
  start: %d
  count: %d
  wd_address: $WITHDRAWAL_ADDRESS
  wd_prefix: %s
  balance: $VALIDATOR_BALANCE
  status: 0
`, start, end-start, prefix)
		}
	}
	next := 0
	for _, r := range n.CredentialRanges() {
		entry(next, r.Start, "$WITHDRAWAL_TYPE")
		entry(r.Start, r.End, r.Prefix)
		next = r.End
	}
	entry(next, n.Genesis.Validators, "$WITHDRAWAL_TYPE")
	return b.String()
}

// Address is the Ethereum address of a hex secp256k1 private key, such as
// secret_buildoor_wallet_privkey.
func Address(privHex string) (string, error) {
	raw, err := hex.DecodeString(strings.TrimPrefix(strings.TrimSpace(privHex), "0x"))
	if err != nil || len(raw) != 32 {
		return "", fmt.Errorf("not a 32-byte hex private key")
	}
	pub := secp256k1.PrivKeyFromBytes(raw).PubKey().SerializeUncompressed()
	h := sha3.NewLegacyKeccak256()
	h.Write(pub[1:])
	return "0x" + hex.EncodeToString(h.Sum(nil)[12:]), nil
}

// Outputs are the generator's metadata files nodes and tooling need. The
// generator also writes mnemonics.yaml, with the mnemonic in plaintext, and
// a JWT secret; neither is ever copied out.
var Outputs = []string{
	"config.yaml", "genesis.json", "genesis.ssz", "genesis_validators_root.txt",
	"deposit_contract.txt", "deposit_contract_block.txt", "deposit_contract_block_hash.txt",
}

// PQCacheDir is where the generator finds a key set's public keys.
const PQCacheDir = "/xmss-keys"

// Generate runs the generator image and writes Outputs to dest, after
// checking that they are the genesis n asks for. secrets are
// values that must not appear in its output or in any error it returns.
// pqCache, when set, holds a key set's files by name, which the generator
// reads from PQCacheDir.
func Generate(n *spec.Network, image, env, dest string, secrets []string, pqCache map[string][]byte) error {
	_, tag, ok := strings.Cut(image, ":")
	if !ok || !regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]*$`).MatchString(tag) {
		return fmt.Errorf("genesis generator image %s needs a tag, such as a release like 6.2.1", image)
	}
	// The example configs at the image's tag, as the template's lookups
	// fetch: a release's from its v<tag> tag, and a branch build's, such as
	// :pq-orb, from the branch of the same name.
	ref := tag
	if regexp.MustCompile(`^\d+\.\d+\.\d+$`).MatchString(tag) {
		ref = "v" + tag
	}
	in, err := os.MkdirTemp("", "devnetctl-genesis-in-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(in)
	out, err := os.MkdirTemp("", "devnetctl-genesis-out-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(out)

	base := "https://raw.githubusercontent.com/ethpandaops/ethereum-genesis-generator/" + ref + "/config-example/"
	for _, f := range []string{"cl/config.yaml", "cl/mnemonics.yaml", "el/genesis-config.yaml"} {
		body, err := fetch(base + f)
		if err != nil {
			return err
		}
		if err := writeFile(filepath.Join(in, f), body, 0o644); err != nil {
			return err
		}
	}
	if len(n.CredentialRanges()) > 0 {
		if err := writeFile(filepath.Join(in, "cl/mnemonics.yaml"), []byte(mnemonics(n)), 0o644); err != nil {
			return err
		}
	}
	if err := writeFile(filepath.Join(in, "values.env"), []byte(env), 0o600); err != nil {
		return err
	}

	// The entrypoint sources values.env under set -x, so its log carries the
	// mnemonic: keep it in memory and print it only redacted.
	args := []string{"run", "--rm", "--pull=always", "-u", fmt.Sprintf("%d:%d", os.Getuid(), os.Getgid()), "-v", out + ":/data", "-v", in + ":/config"}
	if len(pqCache) > 0 {
		cache, err := os.MkdirTemp("", "devnetctl-genesis-pq-")
		if err != nil {
			return err
		}
		defer os.RemoveAll(cache)
		for name, b := range pqCache {
			if err := writeFile(filepath.Join(cache, name), b, 0o644); err != nil {
				return err
			}
		}
		os.Chmod(cache, 0o755)
		args = append(args, "-v", cache+":"+PQCacheDir+":ro")
	}
	var log bytes.Buffer
	cmd := exec.Command("docker", append(args, image, "all")...)
	cmd.Stdout, cmd.Stderr = &log, &log
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("genesis generator failed (%v):\n%s", err, Redact(lastLines(log.String(), 30), secrets))
	}

	// Checked before anything reaches dest, which up keeps once it exists.
	metadata := filepath.Join(out, "metadata")
	if err := CheckConfig(metadata, n.Genesis, false); err != nil {
		return fmt.Errorf("%w; does %s support it?", err, image)
	}
	if err := checkPQKeys(metadata, pqCache); err != nil {
		return fmt.Errorf("%w; does %s support this network's forks and genesis.pq?", err, image)
	}
	if err := checkHashes(metadata); err != nil {
		return fmt.Errorf("%w; %s may not support this network's genesis fork", err, image)
	}
	if err := os.MkdirAll(dest, 0o755); err != nil {
		return err
	}
	for _, f := range Outputs {
		body, err := os.ReadFile(filepath.Join(metadata, f))
		if err != nil {
			return fmt.Errorf("genesis generator wrote no %s", f)
		}
		if err := os.WriteFile(filepath.Join(dest, f), body, 0o644); err != nil {
			return err
		}
	}
	if err := CheckLeaks(dest, secrets); err != nil {
		os.RemoveAll(dest)
		return err
	}
	return nil
}

// CheckConfig compares fresh or saved consensus settings with network.yaml.
// After launch operators may tune retention directly in config.yaml.
func CheckConfig(dir string, g spec.Genesis, launched bool) error {
	raw, err := os.ReadFile(filepath.Join(dir, "config.yaml"))
	if err != nil {
		return err
	}
	var config map[string]yaml.Node
	if err := yaml.Unmarshal(raw, &config); err != nil {
		return fmt.Errorf("config.yaml: %w", err)
	}
	epochs, err := ForkEpochs(g.Forks)
	if err != nil {
		return err
	}
	want := configValues(g, !launched)
	for i, f := range Forks {
		if f.Name == "pq" {
			continue
		}
		key := strings.ToUpper(f.Name) + "_FORK_EPOCH"
		// Older generators omit unknown forks. If present, an unscheduled
		// fork must be disabled, even if it used to be scheduled.
		if _, present := config[key]; present || epochs[i] != farFuture {
			want = append(want, [2]string{key, epochs[i]})
		}
	}
	for _, v := range want {
		got, ok := config[v[0]]
		if !ok {
			return fmt.Errorf("config.yaml has no %s, which network.yaml needs at %s", v[0], v[1])
		}
		if got.Value != v[1] {
			return fmt.Errorf("config.yaml has %s: %s, but network.yaml needs %s", v[0], got.Value, v[1])
		}
	}
	return nil
}

// pqPubkeySize is the size of a leanXMSS public key, which starts each
// record of a key set's .bin.
const pqPubkeySize = 40

// checkPQKeys fails unless genesis.ssz in dir holds the first public key of
// the key set in pqCache. A generator without the network's post-quantum
// fork, or for keys of another leanVM release, gives validators other keys
// and may report no error.
func checkPQKeys(dir string, pqCache map[string][]byte) error {
	for name, bin := range pqCache {
		if !strings.HasSuffix(name, ".bin") {
			continue
		}
		state, err := os.ReadFile(filepath.Join(dir, "genesis.ssz"))
		if err != nil {
			return errors.New("genesis generator wrote no genesis.ssz")
		}
		if len(bin) < pqPubkeySize || !bytes.Contains(state, bin[:pqPubkeySize]) {
			return errors.New("genesis state doesn't hold the public keys of genesis.pq_keys")
		}
	}
	return nil
}

var hash32 = regexp.MustCompile(`^0x[0-9a-fA-F]{64}$`)

// checkHashes fails unless the generator's hash files in dir each hold one
// 32-byte hash. It reads them from the parsed state with jq, which writes
// "null" for a field the state lacks, and bootnode ENRs and the clients
// need both hashes.
func checkHashes(dir string) error {
	for _, f := range []string{"deposit_contract_block_hash.txt", "genesis_validators_root.txt"} {
		b, err := os.ReadFile(filepath.Join(dir, f))
		if err != nil {
			return fmt.Errorf("genesis generator wrote no %s", f)
		}
		if v := strings.TrimSpace(string(b)); !hash32.MatchString(v) {
			if len(v) > 80 {
				v = v[:80] + "..."
			}
			return fmt.Errorf("genesis generator wrote %q to %s, not a 32-byte hash", v, f)
		}
	}
	return nil
}

// CheckLeaks fails if any file under dir contains one of the secret values.
func CheckLeaks(dir string, secrets []string) error {
	return filepath.WalkDir(dir, func(path string, e os.DirEntry, err error) error {
		if err != nil || e.IsDir() {
			return err
		}
		body, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		for _, s := range secrets {
			if s != "" && bytes.Contains(body, []byte(s)) {
				return fmt.Errorf("%s contains a secret value; refusing to keep it", path)
			}
		}
		return nil
	})
}

// Redact replaces every secret value in s.
func Redact(s string, secrets []string) string {
	for _, v := range secrets {
		if v != "" {
			s = strings.ReplaceAll(s, v, "<redacted>")
		}
	}
	return s
}

func lastLines(s string, n int) string {
	lines := strings.Split(strings.TrimRight(s, "\n"), "\n")
	if len(lines) > n {
		lines = lines[len(lines)-n:]
	}
	return strings.Join(lines, "\n")
}

func writeFile(path string, body []byte, mode os.FileMode) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	return os.WriteFile(path, body, mode)
}

func fetch(url string) ([]byte, error) {
	c := &http.Client{Timeout: 30 * time.Second}
	resp, err := c.Get(url)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("%s: %s", url, resp.Status)
	}
	return io.ReadAll(resp.Body)
}
