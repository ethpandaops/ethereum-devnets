// Package keys generates a network's validator keystores once, stores them
// for CI, and lays out one node's keys the way its consensus client reads
// them, matching what eth2-val-tools keystores writes today.
//
// In the networks bucket, under <network>/keys/:
//
//	batches/<start>-<end>.age  validators [start, end): each one's public key,
//	                           EIP-2335 keystore and password, encrypted to
//	                           the team and CI
//
// One object per batch, not per validator, keeps transfers bound by
// bandwidth instead of round trips: a 168,000-validator network is 168
// objects. Keys never change once generated, so moving validators between
// nodes only rebuilds their validators files.
//
// A BLS key set, which networks on the same mnemonic share and which
// outlives each of them, has the same batches under
// bls-keys/<group>/<fingerprint>/ (SetPrefix), by validator index, whatever
// nodes hold them. devnetctl keys publish copies the validators a network
// needs into its own keys/, so nothing downstream reads the set.
//
// Networks created before batches have the legacy layout, which keygen
// converts without regenerating anything:
//
//	pubkeys.json               every validator's public key, in index order
//	keystores/<pubkey>.json    EIP-2335 keystore, each with its own password
//	passwords.age              pubkey -> password, encrypted to the team and CI
package keys

import (
	"bytes"
	"compress/gzip"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"

	"filippo.io/age"
	"github.com/google/uuid"
	blshd "github.com/protolambda/bls12-381-hd"
	blsu "github.com/protolambda/bls12-381-util"
	keystorev4 "github.com/protolambda/go-keystorev4"
	"github.com/tyler-smith/go-bip39"

	"github.com/ethpandaops/ethereum-devnets/internal/spec"
)

// SetPrefix is where BLS key sets live in the networks bucket. Network
// prefixes all contain -devnet- or a similar part, so no network can take
// it, and prune never deletes it.
const SetPrefix = "bls-keys/"

// Key is one validator's keystore and the password that opens it.
type Key struct {
	Pubkey   string // 0x-prefixed hex, as clients name key files
	Keystore []byte
	Password string
}

// Seed turns the genesis mnemonic into the seed validator keys derive from,
// as the genesis generator and eth2-val-tools do.
func Seed(mnemonic string) ([]byte, error) {
	mnemonic = strings.TrimSpace(mnemonic)
	if !bip39.IsMnemonicValid(mnemonic) {
		return nil, errors.New("secret_genesis_mnemonic is not a valid BIP-39 mnemonic")
	}
	return bip39.NewSeed(mnemonic, ""), nil
}

// Generate derives validators [from, to) from seed at m/12381/3600/i/0/0,
// the path genesis deposits use, and encrypts each with a random password.
func Generate(seed []byte, from, to int) ([]Key, error) {
	out := make([]Key, to-from)
	errs := make([]error, to-from)
	var wg sync.WaitGroup
	sem := make(chan struct{}, runtime.NumCPU())
	for i := from; i < to; i++ {
		wg.Add(1)
		sem <- struct{}{}
		go func(i int) {
			defer wg.Done()
			defer func() { <-sem }()
			out[i-from], errs[i-from] = generate(seed, i)
		}(i)
	}
	wg.Wait()
	return out, errors.Join(errs...)
}

func generate(seed []byte, i int) (Key, error) {
	sk, pub, err := derive(seed, i)
	if err != nil {
		return Key{}, err
	}
	var pw [32]byte
	rand.Read(pw[:])
	pass := base64.URLEncoding.EncodeToString(pw[:])
	var salt [32]byte
	rand.Read(salt[:])
	// Two PBKDF2 rounds, as eth2-val-tools --insecure: the password is 32
	// random bytes, so a slow KDF adds nothing but generation time.
	kdf := &keystorev4.PBKDF2Params{Dklen: 32, C: 2, Prf: "hmac-sha256", Salt: salt[:]}
	ks, err := seal(sk[:], pass, kdf, pub[:])
	if err != nil {
		return Key{}, err
	}
	return Key{Pubkey: "0x" + hex.EncodeToString(pub[:]), Keystore: ks, Password: pass}, nil
}

func derive(seed []byte, i int) (*[32]byte, [48]byte, error) {
	sk, err := blshd.SecretKeyFromHD(seed, fmt.Sprintf("m/12381/3600/%d/0/0", i))
	if err != nil {
		return nil, [48]byte{}, fmt.Errorf("validator %d: %w", i, err)
	}
	var bsk blsu.SecretKey
	if err := bsk.Deserialize(sk); err != nil {
		return nil, [48]byte{}, fmt.Errorf("validator %d: %w", i, err)
	}
	pub, err := blsu.SkToPk(&bsk)
	if err != nil {
		return nil, [48]byte{}, fmt.Errorf("validator %d: %w", i, err)
	}
	return sk, pub.Serialize(), nil
}

// Pubkey is validator i's public key, to check stored keys against the
// mnemonic before adding to them.
func Pubkey(seed []byte, i int) (string, error) {
	_, pub, err := derive(seed, i)
	return "0x" + hex.EncodeToString(pub[:]), err
}

// Verify checks that ks[i] is validator from+i of seed: its public key is
// the one derived at that index, and its keystore opens with its password
// to the derived secret key. Errors name the validator, never key material.
func Verify(seed []byte, from int, ks []Key) error {
	errs := make([]error, len(ks))
	var wg sync.WaitGroup
	sem := make(chan struct{}, runtime.NumCPU())
	for i := range ks {
		wg.Add(1)
		sem <- struct{}{}
		go func(i int) {
			defer wg.Done()
			defer func() { <-sem }()
			bad := fmt.Errorf("validator %d doesn't derive from this network's mnemonic", from+i)
			sk, pub, err := derive(seed, from+i)
			if err != nil {
				errs[i] = err
				return
			}
			if ks[i].Pubkey != "0x"+hex.EncodeToString(pub[:]) {
				errs[i] = bad
				return
			}
			var store keystorev4.Keystore
			if json.Unmarshal(ks[i].Keystore, &store) != nil {
				errs[i] = fmt.Errorf("validator %d: not an EIP-2335 keystore", from+i)
				return
			}
			got, err := store.Decrypt([]byte(ks[i].Password))
			if err != nil || !bytes.Equal(got, sk[:]) {
				errs[i] = bad
			}
		}(i)
	}
	wg.Wait()
	// One validator is enough to name; a wrong set fails every key.
	for _, err := range errs {
		if err != nil {
			return err
		}
	}
	return nil
}

func seal(secret []byte, pass string, kdf keystorev4.KDFParams, pub []byte) ([]byte, error) {
	cipher, err := keystorev4.NewAES128CTRParams()
	if err != nil {
		return nil, err
	}
	crypto, err := keystorev4.Encrypt(secret, []byte(pass), kdf, keystorev4.Sha256ChecksumParams, cipher)
	if err != nil {
		return nil, err
	}
	ks := &keystorev4.Keystore{Crypto: *crypto, Pubkey: pub, UUID: uuid.New(), Version: 4}
	if pub != nil {
		ks.Description = "0x" + hex.EncodeToString(pub)
	}
	return json.Marshal(ks)
}

// BatchSize is how many validators keygen puts in one batch: about 410 KB
// for BLS keys.
const BatchSize = 1000

// batchKey is one validator in a batch.
type batchKey struct {
	Pubkey   string          `json:"pubkey"`
	Keystore json.RawMessage `json:"keystore"`
	Password string          `json:"password"`
}

// Save writes keys[from:] as batches of at most size validators under
// dir/batches, each gzipped and encrypted to recipients. keys[:from] are
// stored already, and their batches stay as they are.
func Save(dir string, keys []Key, from, size int, recipients []age.Recipient) error {
	if err := os.MkdirAll(filepath.Join(dir, "batches"), 0o755); err != nil {
		return err
	}
	for start := from; start < len(keys); start += size {
		end := min(start+size, len(keys))
		batch := make([]batchKey, 0, end-start)
		for _, k := range keys[start:end] {
			batch = append(batch, batchKey{k.Pubkey, k.Keystore, k.Password})
		}
		var enc bytes.Buffer
		w, err := age.Encrypt(&enc, recipients...)
		if err != nil {
			return err
		}
		gz, _ := gzip.NewWriterLevel(w, gzip.BestCompression)
		if err := json.NewEncoder(gz).Encode(batch); err != nil {
			return err
		}
		if err := errors.Join(gz.Close(), w.Close()); err != nil {
			return err
		}
		name := fmt.Sprintf("%d-%d.age", start, end)
		if err := os.WriteFile(filepath.Join(dir, "batches", name), enc.Bytes(), 0o644); err != nil {
			return err
		}
	}
	return nil
}

// Batch is one batch file's range of validators, [Start, End).
type Batch struct {
	Name       string
	Start, End int
}

// Chain returns the batches that cover validators 0 to n without gaps, in
// order, from batch file names such as "0-1000.age"; n is where they stop.
// Names that aren't batches, or lie past a gap, are left out: a later batch
// of the same range replaces them. When two batches start at the same
// validator, the longer one wins.
func Chain(names []string) ([]Batch, int) {
	var all []Batch
	for _, name := range names {
		s, e, ok := strings.Cut(strings.TrimSuffix(name, ".age"), "-")
		start, err1 := strconv.Atoi(s)
		end, err2 := strconv.Atoi(e)
		if ok && strings.HasSuffix(name, ".age") && err1 == nil && err2 == nil && 0 <= start && start < end {
			all = append(all, Batch{name, start, end})
		}
	}
	sort.Slice(all, func(i, j int) bool {
		return all[i].Start < all[j].Start || all[i].Start == all[j].Start && all[i].End > all[j].End
	})
	var chain []Batch
	n := 0
	for _, b := range all {
		if b.Start == n {
			chain = append(chain, b)
			n = b.End
		}
	}
	return chain, n
}

// Load reads the batches under dir/batches, from validator 0 up to the
// first gap, decrypting them with one of ids. It returns no keys when there
// are no batches.
func Load(dir string, ids []age.Identity) ([]Key, error) {
	entries, err := os.ReadDir(filepath.Join(dir, "batches"))
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var names []string
	for _, e := range entries {
		names = append(names, e.Name())
	}
	chain, n := Chain(names)
	keys := make([]Key, 0, n)
	for _, b := range chain {
		p := filepath.Join(dir, "batches", b.Name)
		batch, err := loadBatch(p, ids)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", p, err)
		}
		if len(batch) != b.End-b.Start {
			return nil, fmt.Errorf("%s: %d keys, want %d", p, len(batch), b.End-b.Start)
		}
		for _, k := range batch {
			keys = append(keys, Key{Pubkey: k.Pubkey, Keystore: k.Keystore, Password: k.Password})
		}
	}
	return keys, nil
}

func loadBatch(p string, ids []age.Identity) ([]batchKey, error) {
	f, err := os.Open(p)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	r, err := age.Decrypt(f, ids...)
	if err != nil {
		return nil, err
	}
	gz, err := gzip.NewReader(r)
	if err != nil {
		return nil, err
	}
	var batch []batchKey
	if err := json.NewDecoder(gz).Decode(&batch); err != nil {
		return nil, errors.New("not a batch of keys")
	}
	return batch, nil
}

// IsLegacy reports whether rel, a path relative to a network's keys
// directory, belongs to the legacy per-keystore layout.
func IsLegacy(rel string) bool {
	rel = filepath.ToSlash(rel)
	return rel == "pubkeys.json" || rel == "passwords.age" || strings.HasPrefix(rel, "keystores/")
}

// LoadLegacy reads every key of the legacy layout under dir, decrypting the
// passwords with one of ids.
func LoadLegacy(dir string, ids []age.Identity) ([]Key, error) {
	raw, err := os.ReadFile(filepath.Join(dir, "pubkeys.json"))
	if err != nil {
		return nil, err
	}
	var pubkeys []string
	if err := json.Unmarshal(raw, &pubkeys); err != nil {
		return nil, fmt.Errorf("%s: %w", filepath.Join(dir, "pubkeys.json"), err)
	}
	enc, err := os.ReadFile(filepath.Join(dir, "passwords.age"))
	if err != nil {
		return nil, err
	}
	r, err := age.Decrypt(bytes.NewReader(enc), ids...)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", filepath.Join(dir, "passwords.age"), err)
	}
	plain, err := io.ReadAll(r)
	if err != nil {
		return nil, err
	}
	var passwords map[string]string
	if err := json.Unmarshal(plain, &passwords); err != nil {
		return nil, fmt.Errorf("%s: not a password map", filepath.Join(dir, "passwords.age"))
	}
	keys := make([]Key, len(pubkeys))
	for i, p := range pubkeys {
		ks, err := os.ReadFile(filepath.Join(dir, "keystores", p+".json"))
		if err != nil {
			return nil, err
		}
		pw, ok := passwords[p]
		if !ok {
			return nil, fmt.Errorf("passwords.age has no password for validator %d", i)
		}
		keys[i] = Key{Pubkey: p, Keystore: ks, Password: pw}
	}
	return keys, nil
}

// Select returns the keys in ranges, in order.
func Select(keys []Key, ranges []spec.Range) ([]Key, error) {
	var sel []Key
	for _, r := range ranges {
		if r.Start < 0 || r.End > len(keys) || r.Start >= r.End {
			return nil, fmt.Errorf("validators %s: only %d keys generated; run devnetctl keygen", r, len(keys))
		}
		sel = append(sel, keys[r.Start:r.End]...)
	}
	return sel, nil
}

// Layout returns the files the cl client's validator_keys_sync_files read,
// relative to validator_keys_local_dir, for the validators in ranges: the
// directories eth2-val-tools writes, only those this client uses, and the
// .keyrange marker the validator_keys role compares. pq says the keys are
// leanXMSS keystores, which Prysm reads from Teku's layout instead of a
// wallet (--xmss-keys-dir and --xmss-secrets-dir), and Lodestar from Teku's
// layout too (--pq.keystoresDir and --pq.secretsDir).
func Layout(cl string, keys []Key, ranges []spec.Range, pq bool) (map[string][]byte, error) {
	sel, err := Select(keys, ranges)
	if err != nil {
		return nil, err
	}
	files := map[string][]byte{".keyrange": []byte(spec.Ranges(ranges))}
	for _, k := range sel {
		switch cl {
		// silver-vc and Lighthouse's validator client read the same layout.
		case "lighthouse", "lodestar", "ethlambda", "silver":
			files["keys/"+k.Pubkey+"/voting-keystore.json"] = k.Keystore
			files["secrets/"+k.Pubkey] = []byte(k.Password)
			if pq && cl == "lodestar" {
				files["teku-keys/"+k.Pubkey+".json"] = k.Keystore
				files["teku-secrets/"+k.Pubkey+".txt"] = []byte(k.Password)
			}
		case "nimbus":
			files["nimbus-keys/"+k.Pubkey+"/keystore.json"] = k.Keystore
			files["secrets/"+k.Pubkey] = []byte(k.Password)
		case "teku", "grandine":
			files["teku-keys/"+k.Pubkey+".json"] = k.Keystore
			files["teku-secrets/"+k.Pubkey+".txt"] = []byte(k.Password)
		case "prysm":
			if pq {
				files["teku-keys/"+k.Pubkey+".json"] = k.Keystore
				files["teku-secrets/"+k.Pubkey+".txt"] = []byte(k.Password)
			}
		default:
			return nil, fmt.Errorf("no validator key layout for %q", cl)
		}
	}
	if cl == "prysm" && !pq {
		wallet, err := prysmWallet(sel)
		if err != nil {
			return nil, err
		}
		files["prysm/direct/accounts/all-accounts.keystore.json"] = wallet
		files["prysm/keymanageropts.json"] = []byte(`{"direct_eip_version": "EIP-2335"}`)
		files["prysm_wallet_pass.txt"] = []byte(prysmPass)
	}
	return files, nil
}

// prysmPass is the wallet password every devnet has used; the wallet sits
// next to it, so it protects nothing on its own.
const prysmPass = "prysm"

// prysmWallet builds Prysm's direct wallet: every key in one keystore whose
// secret is a JSON list of private and public keys.
func prysmWallet(sel []Key) ([]byte, error) {
	var store struct {
		PrivateKeys [][]byte `json:"private_keys"`
		PublicKeys  [][]byte `json:"public_keys"`
	}
	for _, k := range sel {
		var ks keystorev4.Keystore
		if err := json.Unmarshal(k.Keystore, &ks); err != nil {
			return nil, fmt.Errorf("keystore %s: %w", k.Pubkey, err)
		}
		sk, err := ks.Decrypt([]byte(k.Password))
		if err != nil {
			return nil, fmt.Errorf("keystore %s: %w", k.Pubkey, err)
		}
		pub, err := hex.DecodeString(strings.TrimPrefix(k.Pubkey, "0x"))
		if err != nil {
			return nil, err
		}
		store.PrivateKeys = append(store.PrivateKeys, sk)
		store.PublicKeys = append(store.PublicKeys, pub)
	}
	b, err := json.MarshalIndent(&store, "", "\t")
	if err != nil {
		return nil, err
	}
	kdf, err := keystorev4.NewPBKDF2Params()
	if err != nil {
		return nil, err
	}
	return seal(b, prysmPass, kdf, nil)
}
