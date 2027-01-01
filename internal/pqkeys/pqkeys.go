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
// A set whose name ends in -g0 is of the merged ERC-8517 and ERC-8519. In
// place of .xmss and .vrf it has
//
//	.xmsscache, .vrfcache       every account's ERC-8519 cache files, one after the other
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
	"math/bits"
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
	// Params is <base>.json as it is in the bucket, which the genesis
	// generator also reads next to the .bin.
	Params []byte
	// LeanVM, XMSSLeaves and VRFSlots are the release and the ranges from
	// Params, as genesis.pq must name them.
	LeanVM, XMSSLeaves, VRFSlots string
	Leaves                       [2]uint32 // first and last leanXMSS leaf, both included
	Accounts                     int64
	// XMSSRecord and VRFRecord are the sizes of one account's records.
	XMSSRecord, VRFRecord int64
	keyCaches             bool
	xmssHead, vrfHead     []byte // headers of the caches of a set with keyCaches
}

// Open checks that the key set name, under Prefix in c's bucket, is complete,
// and reads its parameters and sizes.
func Open(ctx context.Context, c *s3.Client, name string) (*Set, error) {
	base := Prefix + name
	objs, err := c.List(ctx, base)
	if err != nil {
		return nil, err
	}
	size := map[string]int64{}
	for _, o := range objs {
		size[strings.TrimPrefix(o.Key, base)] = o.Size
	}
	keyCaches, xmssExt, vrfExt := spec.PQKeyCaches(name), ".xmss", ".vrf"
	if keyCaches {
		xmssExt, vrfExt = ".xmsscache", ".vrfcache"
	}
	for _, ext := range []string{".json", ".bin", xmssExt, vrfExt, archiveExt} {
		if size[ext] == 0 {
			return nil, fmt.Errorf("%s/%s%s: not in the bucket", c.Bucket, base, ext)
		}
	}
	s := &Set{c: c, Base: base, keyCaches: keyCaches}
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
	if p.LeanVM == "" {
		return nil, fmt.Errorf("%s.json: names no leanVM release", base)
	}
	first, last, ok := strings.Cut(p.XMSSLeaves, ":")
	f, err1 := strconv.ParseUint(first, 10, 32)
	l, err2 := strconv.ParseUint(last, 10, 32)
	if !ok || err1 != nil || err2 != nil || f > l {
		return nil, fmt.Errorf("%s.json: xmss_leaves %q is not first:last", base, p.XMSSLeaves)
	}
	s.Leaves = [2]uint32{uint32(f), uint32(l)}
	s.LeanVM, s.XMSSLeaves, s.VRFSlots = p.LeanVM, p.XMSSLeaves, p.VRFSlots
	// The record files hold one record per account, so their sizes give the
	// record sizes, whatever the ranges.
	if size[".bin"]%binRecord != 0 {
		return nil, fmt.Errorf("%s.bin: %d bytes is not whole records", base, size[".bin"])
	}
	s.Accounts = size[".bin"] / binRecord
	for ext, rec := range map[string]*int64{xmssExt: &s.XMSSRecord, vrfExt: &s.VRFRecord} {
		if size[ext]%s.Accounts != 0 {
			return nil, fmt.Errorf("%s%s: %d bytes is not %d records", base, ext, size[ext], s.Accounts)
		}
		*rec = size[ext] / s.Accounts
	}
	if keyCaches {
		if s.xmssHead, err = cacheHead(p.XMSSLeaves, xmssCacheLevel, xmssNode, s.XMSSRecord); err != nil {
			return nil, fmt.Errorf("%s%s: %w", base, xmssExt, err)
		}
		if s.vrfHead, err = cacheHead(p.VRFSlots, -1, vrfNode, s.VRFRecord); err != nil {
			return nil, fmt.Errorf("%s%s: %w", base, vrfExt, err)
		}
	}
	return s, nil
}

// The ERC-8519 cache format: a header, then the nodes of one level of the
// tree. eth2-val-tools writes XMSS caches of level 13 and VRF caches of half
// the log lifetime, rounded up, which every client has to read.
const (
	cacheHeader    = 10
	xmssCacheLevel = 13
	xmssNode       = 20
	vrfNode        = 40
)

// cacheHead returns the header of the ERC-8519 caches of keys over the
// range first:last, and checks that such a cache has size bytes. A level of
// -1 is the VRF's.
func cacheHead(keyRange string, level, node int, size int64) ([]byte, error) {
	last, ok := strings.CutPrefix(keyRange, "0:")
	l, err := strconv.ParseUint(last, 10, 32)
	if !ok || err != nil || l&(l+1) != 0 {
		return nil, fmt.Errorf("the keys are over %q, not over 0:2^b-1", keyRange)
	}
	b := bits.Len64(l)
	if level < 0 {
		level = (b + 1) / 2
	}
	if want := int64(cacheHeader + node<<max(b-level, 0)); size != want {
		return nil, fmt.Errorf("%d bytes a key, want %d for keys over %s", size, want, keyRange)
	}
	head := []byte{1, byte(level), 0, 0, 0, 0}
	return binary.LittleEndian.AppendUint32(head, uint32(l)), nil
}

// KeyCache is one key's ERC-8519 cache files.
type KeyCache struct{ XMSS, VRF []byte }

// KeyCaches returns the caches of the keys of validators in ranges by public
// key, as keys.Key has it. Clients check them against the keystore.
func (s *Set) KeyCaches(ctx context.Context, ranges []spec.Range) (map[string]KeyCache, error) {
	if !s.keyCaches {
		return nil, fmt.Errorf("%s: the key set has no caches per key", s.Base)
	}
	out := map[string]KeyCache{}
	for _, r := range ranges {
		bin, err := s.Records(ctx, r)
		if err != nil {
			return nil, err
		}
		xmss, err := s.c.GetRange(ctx, s.Base+".xmsscache", int64(r.Start)*s.XMSSRecord, int64(r.Len())*s.XMSSRecord)
		if err != nil {
			return nil, err
		}
		vrf, err := s.c.GetRange(ctx, s.Base+".vrfcache", int64(r.Start)*s.VRFRecord, int64(r.Len())*s.VRFRecord)
		if err != nil {
			return nil, err
		}
		for i := range int64(r.Len()) {
			c := KeyCache{XMSS: xmss[i*s.XMSSRecord : (i+1)*s.XMSSRecord], VRF: vrf[i*s.VRFRecord : (i+1)*s.VRFRecord]}
			if !bytes.HasPrefix(c.XMSS, s.xmssHead) || !bytes.HasPrefix(c.VRF, s.vrfHead) {
				return nil, fmt.Errorf("%s: validator %d's caches aren't over leaves %s and slots %s", s.Base, int64(r.Start)+i, s.XMSSLeaves, s.VRFSlots)
			}
			out["0x"+hex.EncodeToString(bin[i*binRecord:i*binRecord+pubkeySize])] = c
		}
	}
	return out, nil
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
	return s.c.GetRange(ctx, s.Base+".bin", int64(r.Start)*binRecord, int64(r.Len())*binRecord)
}

// Caches returns the .json, and the .bin, .xmss and .vrf records of
// validators in ranges, keyed as "<file>@<offset>", the byte offset each run
// of records sits at in the whole file. Clients index the files by validator, so a node writes them at
// those offsets into sparse files of the same names. Each record is checked
// against the key set: a tree cache starts with the range of leaves, and a
// VRF record with the VRF root in the .bin.
func (s *Set) Caches(ctx context.Context, ranges []spec.Range) (map[string][]byte, error) {
	name := s.Base[strings.LastIndex(s.Base, "/")+1:]
	var head [8]byte
	binary.LittleEndian.PutUint32(head[:4], s.Leaves[0])
	binary.LittleEndian.PutUint32(head[4:], s.Leaves[1])
	out := map[string][]byte{name + ".json@0": s.Params}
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
// .bin. The archive stays in memory, and errors name validators, never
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
				VRFRoot string `json:"vrf_root"`
			}
			if json.Unmarshal(b, &ks) != nil || ks.Version != 5 || ks.Scheme != "leanxmss" {
				return nil, fmt.Errorf("%s: %s is not an ERC-8519 leanxmss keystore", archive, parts[1])
			}
			idx, ok := strings.CutPrefix(ks.Path, root)
			if ok && s.keyCaches {
				idx, ok = strings.CutSuffix(idx, "/0") // generation
			}
			i, err := strconv.Atoi(idx)
			if !ok || err != nil || i < 0 {
				return nil, fmt.Errorf("%s: keystore %s is at %s, not under %s", archive, parts[1], ks.Path, root)
			}
			if i >= n {
				continue
			}
			want := hex.EncodeToString(bin[i*binRecord : i*binRecord+pubkeySize])
			if parts[1] != "0x"+ks.Pubkey || ks.Pubkey != want {
				return nil, fmt.Errorf("%s: validator %d's keystore isn't for its public key in %s.bin", archive, i, s.Base)
			}
			if vrf := hex.EncodeToString(bin[i*binRecord+pubkeySize : (i+1)*binRecord]); s.keyCaches && ks.VRFRoot != vrf {
				return nil, fmt.Errorf("%s: validator %d's keystore isn't for its VRF root in %s.bin", archive, i, s.Base)
			}
			if out[i].Keystore != nil {
				return nil, fmt.Errorf("%s: validator %d has two keystores", archive, i)
			}
			out[i] = keys.Key{Pubkey: parts[1], Keystore: b}
		}
	}
	for i := range out {
		if out[i].Keystore == nil {
			return nil, fmt.Errorf("%s: no keystore for validator %d", archive, i)
		}
		pw, ok := passwords[out[i].Pubkey]
		if !ok || pw == "" {
			return nil, fmt.Errorf("%s: no password for validator %d", archive, i)
		}
		out[i].Password = pw
	}
	return out, nil
}
