// Package pqkeys reads a precomputed post-quantum key set, written by
// eth2-val-tools pq-keys, from the networks bucket. A network on one
// (genesis.pq_keys) takes its validators' keys from it instead of deriving
// BLS keys from its mnemonic. For a set named <name>, the bucket holds,
// under pq-keys/<name>:
//
//	.json                       leanVM release and key ranges, not secret
//	.bin                        80 bytes per account: leanXMSS public key, VRF root
//	.xmss, .vrf                 one cache record per account, not secret
//	-keystores.tar.gz.age       keys/0x<pk>/voting-keystore.json and secrets/0x<pk>,
//	                            encrypted to the team and CI like key batches
//
// Every node can read the networks bucket, so the keystores, whose
// passwords are in plaintext inside, are there only encrypted; the other
// files hold no secret. Record files are indexed by account number, which
// is the validator index. Everything is read in ranges or in memory:
// nothing here writes to disk.
package pqkeys

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
	"strconv"
	"strings"

	"filippo.io/age"

	"github.com/ethpandaops/ethereum-devnets/internal/keys"
	"github.com/ethpandaops/ethereum-devnets/internal/s3"
	"github.com/ethpandaops/ethereum-devnets/internal/spec"
)

// Prefix is where key sets live in the networks bucket. Network prefixes
// all contain -devnet- or a similar part, so no network can take it.
const Prefix = "pq-keys/"

// leanVM releases by their name in a set's .json. 0.25 swapped the two halves
// of a leanXMSS public key, and 0.26 kept that; everything else of a key,
// its tree cache and VRF records included, is the same in all three.
const (
	LeanVM024 = "0.24"
	LeanVM025 = "0.25"
	LeanVM026 = "0.26"
)

const (
	binRecord   = 80 // leanXMSS public key, then VRF root
	pubkeySize  = 40
	maxArchive  = 512 << 20
	archiveExt  = "-keystores.tar.gz.age"
	keyPathRoot = "m/5326/3600/%d/0/" // ERC-8517: purpose, coin, chain ID, role (validator)
)

// Fingerprint is how eth2-val-tools names a mnemonic's key files: the first
// 8 bytes of sha256("leanxmss-erc8517-keys" | BIP-39 seed), in hex.
func Fingerprint(seed []byte) string {
	h := sha256.Sum256(append([]byte("leanxmss-erc8517-keys"), seed...))
	return hex.EncodeToString(h[:8])
}

// Set is one key set in the bucket.
type Set struct {
	c    *s3.Client
	Base string
	// Params is <base>.json, naming the release Open was asked for. The
	// genesis generator also reads it next to the .bin.
	Params []byte
	// swap is whether the bucket's public keys have their halves the other
	// way around than the release Open was asked for.
	swap bool
	// XMSSLeaves and VRFSlots are the ranges from Params, as genesis.pq
	// must name them.
	XMSSLeaves, VRFSlots string
	Leaves               [2]uint32 // first and last leanXMSS leaf, both included
	Accounts             int64
	// XMSSRecord and VRFRecord are the sizes of one account's records.
	XMSSRecord, VRFRecord int64
}

// Open checks that the key set name, under Prefix in c's bucket, is complete,
// and reads its sizes. Its keys come out in the format of the release leanVM:
// a 0.24 set also serves as a 0.25 one, so a network on Izar can reuse the
// keys of one from before it.
func Open(ctx context.Context, c *s3.Client, name, leanVM string) (*Set, error) {
	base := Prefix + name
	objs, err := c.List(ctx, base)
	if err != nil {
		return nil, err
	}
	size := map[string]int64{}
	for _, o := range objs {
		size[strings.TrimPrefix(o.Key, base)] = o.Size
	}
	for _, ext := range []string{".json", ".bin", ".xmss", ".vrf", archiveExt} {
		if size[ext] == 0 {
			return nil, fmt.Errorf("%s/%s%s: not in the bucket", c.Bucket, base, ext)
		}
	}
	s := &Set{c: c, Base: base}
	if s.Params, err = c.Get(ctx, base+".json", 1<<16); err != nil {
		return nil, err
	}
	var p struct {
		LeanVM     string `json:"leanvm"`
		XMSSLeaves string `json:"xmss_leaves"`
		VRFSlots   string `json:"vrf_slots"`
	}
	if err := json.Unmarshal(s.Params, &p); err != nil {
		return nil, fmt.Errorf("%s.json: %w", base, err)
	}
	switch {
	case p.LeanVM == leanVM:
	case leanVM == LeanVM025 && (p.LeanVM == LeanVM024 || p.LeanVM == LeanVM026):
		s.swap = p.LeanVM == LeanVM024
		if s.Params, err = relabel(s.Params, leanVM); err != nil {
			return nil, fmt.Errorf("%s.json: %w", base, err)
		}
	default:
		return nil, fmt.Errorf("%s.json: keys of leanVM %q, the network's clients load %s", base, p.LeanVM, leanVM)
	}
	first, last, ok := strings.Cut(p.XMSSLeaves, ":")
	f, err1 := strconv.ParseUint(first, 10, 32)
	l, err2 := strconv.ParseUint(last, 10, 32)
	if !ok || err1 != nil || err2 != nil || f > l {
		return nil, fmt.Errorf("%s.json: xmss_leaves %q is not first:last", base, p.XMSSLeaves)
	}
	s.Leaves = [2]uint32{uint32(f), uint32(l)}
	s.XMSSLeaves, s.VRFSlots = p.XMSSLeaves, p.VRFSlots
	// The record files hold one record per account, so their sizes give the
	// record sizes, whatever the ranges.
	if size[".bin"]%binRecord != 0 {
		return nil, fmt.Errorf("%s.bin: %d bytes is not whole records", base, size[".bin"])
	}
	s.Accounts = size[".bin"] / binRecord
	for ext, rec := range map[string]*int64{".xmss": &s.XMSSRecord, ".vrf": &s.VRFRecord} {
		if size[ext]%s.Accounts != 0 {
			return nil, fmt.Errorf("%s%s: %d bytes is not %d records", base, ext, size[ext], s.Accounts)
		}
		*rec = size[ext] / s.Accounts
	}
	return s, nil
}

// relabel names the release leanVM in a set's .json, which it leaves as it
// is when it already does.
func relabel(params []byte, leanVM string) ([]byte, error) {
	var m map[string]json.RawMessage
	if err := json.Unmarshal(params, &m); err != nil {
		return nil, err
	}
	name, _ := json.Marshal(leanVM)
	if bytes.Equal(m["leanvm"], name) {
		return params, nil
	}
	m["leanvm"] = name
	return json.Marshal(m)
}

// swapHalves turns a 0.24 public key into a 0.25 one, and back.
func swapHalves(pub []byte) []byte {
	return slices.Concat(pub[pubkeySize/2:pubkeySize], pub[:pubkeySize/2])
}

func (s *Set) check(r spec.Range) error {
	if r.Start < 0 || r.Start >= r.End || int64(r.End) > s.Accounts {
		return fmt.Errorf("validators %s: the key set has %d accounts", r, s.Accounts)
	}
	return nil
}

// Records returns the .bin records of validators r: each one's leanXMSS
// public key and VRF root.
func (s *Set) Records(ctx context.Context, r spec.Range) ([]byte, error) {
	if err := s.check(r); err != nil {
		return nil, err
	}
	bin, err := s.c.GetRange(ctx, s.Base+".bin", int64(r.Start)*binRecord, int64(r.Len())*binRecord)
	if err != nil {
		return nil, err
	}
	if s.swap {
		for b := range slices.Chunk(bin, binRecord) {
			copy(b, swapHalves(b))
		}
	}
	return bin, nil
}

// Caches returns the .json, and the .bin, .xmss and .vrf records of
// validators in ranges, keyed as "<file>@<offset>", the byte offset each run
// of records sits at in the whole file. Clients index the files by validator, so a node writes them at
// those offsets into sparse files of the same names. Each record is checked
// against the key set: a tree cache starts with the range of leaves, and a
// VRF record with the VRF root in the .bin. The .json names the release
// leanVM: 0.25 and 0.26 keys are the same, but some clients load only one name.
func (s *Set) Caches(ctx context.Context, ranges []spec.Range, leanVM string) (map[string][]byte, error) {
	name := s.Base[strings.LastIndex(s.Base, "/")+1:]
	params, err := relabel(s.Params, leanVM)
	if err != nil {
		return nil, err
	}
	var head [8]byte
	binary.LittleEndian.PutUint32(head[:4], s.Leaves[0])
	binary.LittleEndian.PutUint32(head[4:], s.Leaves[1])
	out := map[string][]byte{name + ".json@0": params}
	for _, r := range ranges {
		bin, err := s.Records(ctx, r)
		if err != nil {
			return nil, err
		}
		xmss, err := s.c.GetRange(ctx, s.Base+".xmss", int64(r.Start)*s.XMSSRecord, int64(r.Len())*s.XMSSRecord)
		if err != nil {
			return nil, err
		}
		vrf, err := s.c.GetRange(ctx, s.Base+".vrf", int64(r.Start)*s.VRFRecord, int64(r.Len())*s.VRFRecord)
		if err != nil {
			return nil, err
		}
		for i := range r.Len() {
			x := xmss[int64(i)*s.XMSSRecord:]
			v := vrf[int64(i)*s.VRFRecord:]
			b := bin[i*binRecord:]
			if !bytes.Equal(x[:8], head[:]) {
				return nil, fmt.Errorf("%s.xmss: validator %d's record isn't a tree cache over leaves %d:%d", s.Base, r.Start+i, s.Leaves[0], s.Leaves[1])
			}
			if !bytes.Equal(v[:pubkeySize], b[pubkeySize:binRecord]) {
				return nil, fmt.Errorf("%s.vrf: validator %d's record doesn't hold its VRF root", s.Base, r.Start+i)
			}
		}
		out[fmt.Sprintf("%s.bin@%d", name, int64(r.Start)*binRecord)] = bin
		out[fmt.Sprintf("%s.xmss@%d", name, int64(r.Start)*s.XMSSRecord)] = xmss
		out[fmt.Sprintf("%s.vrf@%d", name, int64(r.Start)*s.VRFRecord)] = vrf
	}
	return out, nil
}

// Keystores returns the keystores of validators 0 to n with their
// passwords, in validator order, from the keystore archive, decrypted with
// one of ids. Each is checked to be an ERC-8519 leanXMSS keystore at
// validator i's path on chainID, holding validator i's public key from the
// .bin. Only a keystore's names for the key, not its encrypted seed, depend
// on the leanVM release. The archive stays in memory, and errors name validators, never
// contents.
func (s *Set) Keystores(ctx context.Context, n int, chainID uint64, ids []age.Identity) ([]keys.Key, error) {
	if err := s.check(spec.Range{Start: 0, End: n}); err != nil {
		return nil, err
	}
	bin, err := s.Records(ctx, spec.Range{Start: 0, End: n})
	if err != nil {
		return nil, err
	}
	archive := s.Base + archiveExt
	raw, err := s.c.Get(ctx, archive, maxArchive)
	if err != nil {
		return nil, err
	}
	plain, err := age.Decrypt(bytes.NewReader(raw), ids...)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", archive, err)
	}
	gz, err := gzip.NewReader(plain)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", archive, err)
	}
	root := fmt.Sprintf(keyPathRoot, chainID)
	out := make([]keys.Key, n)
	names := make([]string, n) // each key's name in the archive
	passwords := map[string]string{}
	tr := tar.NewReader(gz)
	for {
		h, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, fmt.Errorf("%s: %w", archive, err)
		}
		if h.Typeflag != tar.TypeReg || h.Size > 1<<16 {
			continue
		}
		parts := strings.Split(strings.TrimPrefix(h.Name, "./"), "/")
		switch {
		case len(parts) == 2 && parts[0] == "secrets":
			b, err := io.ReadAll(tr)
			if err != nil {
				return nil, fmt.Errorf("%s: %w", archive, err)
			}
			passwords[parts[1]] = string(b)
		case len(parts) == 3 && parts[0] == "keys" && parts[2] == "voting-keystore.json":
			b, err := io.ReadAll(tr)
			if err != nil {
				return nil, fmt.Errorf("%s: %w", archive, err)
			}
			var ks struct {
				Version int    `json:"version"`
				Scheme  string `json:"scheme"`
				Path    string `json:"path"`
				Pubkey  string `json:"pubkey"`
			}
			if json.Unmarshal(b, &ks) != nil || ks.Version != 5 || ks.Scheme != "leanxmss" {
				return nil, fmt.Errorf("%s: %s is not an ERC-8519 leanxmss keystore", archive, parts[1])
			}
			idx, ok := strings.CutPrefix(ks.Path, root)
			i, err := strconv.Atoi(idx)
			if !ok || err != nil || i < 0 {
				return nil, fmt.Errorf("%s: keystore %s is at %s, not under %s", archive, parts[1], ks.Path, root)
			}
			if i >= n {
				continue
			}
			pub := bin[i*binRecord : i*binRecord+pubkeySize]
			want, stored := hex.EncodeToString(pub), hex.EncodeToString(pub)
			if s.swap {
				stored = hex.EncodeToString(swapHalves(pub))
			}
			if parts[1] != "0x"+ks.Pubkey || ks.Pubkey != stored {
				return nil, fmt.Errorf("%s: validator %d's keystore isn't for its public key in %s.bin", archive, i, s.Base)
			}
			if out[i].Keystore != nil {
				return nil, fmt.Errorf("%s: validator %d has two keystores", archive, i)
			}
			names[i] = parts[1]
			out[i] = keys.Key{Pubkey: "0x" + want, Keystore: bytes.ReplaceAll(b, []byte(stored), []byte(want))}
		}
	}
	for i := range out {
		if out[i].Keystore == nil {
			return nil, fmt.Errorf("%s: no keystore for validator %d", archive, i)
		}
		pw, ok := passwords[names[i]]
		if !ok || pw == "" {
			return nil, fmt.Errorf("%s: no password for validator %d", archive, i)
		}
		out[i].Password = pw
	}
	return out, nil
}
