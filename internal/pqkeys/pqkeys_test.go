package pqkeys

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"encoding/binary"
	"encoding/hex"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"filippo.io/age"
	"github.com/tyler-smith/go-bip39"

	"github.com/ethpandaops/ethereum-devnets/internal/s3"
	"github.com/ethpandaops/ethereum-devnets/internal/spec"
)

// The fingerprint names a mnemonic's key files; a wrong one means genesis
// and the keystores come from different mnemonics. Expected value computed
// with Python's hashlib from the BIP-39 seed.
func TestFingerprint(t *testing.T) {
	m := "abandon abandon abandon abandon abandon abandon abandon abandon abandon abandon abandon about"
	if got := Fingerprint(bip39.NewSeed(m, "")); got != "8a1442acbe2579e4" {
		t.Errorf("Fingerprint = %s", got)
	}
}

const name = "net-7/0011223344556677-7-validator"

var base = Prefix + name

// team stands for the .sops.yaml recipients the archive is encrypted to.
var team, _ = age.GenerateHybridIdentity()

// bucket serves a key set of 4 accounts with record sizes no real set has,
// so the sizes must come from the files, and offsets that differ per file.
func bucket(t *testing.T, objects map[string][]byte) *Set { return bucketNamed(t, objects, name) }

func bucketNamed(t *testing.T, objects map[string][]byte, name string) *Set {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("list-type") == "2" {
			fmt.Fprint(w, "<ListBucketResult>")
			for k, b := range objects {
				if strings.HasPrefix(k, r.URL.Query().Get("prefix")) {
					fmt.Fprintf(w, "<Contents><Key>%s</Key><Size>%d</Size></Contents>", k, len(b))
				}
			}
			fmt.Fprint(w, "</ListBucketResult>")
			return
		}
		b, ok := objects[strings.TrimPrefix(r.URL.Path, "/networks/")]
		if !ok {
			http.NotFound(w, r)
			return
		}
		http.ServeContent(w, r, "", time.Time{}, bytes.NewReader(b))
	}))
	t.Cleanup(srv.Close)
	c := &s3.Client{Endpoint: srv.URL, Bucket: "networks", Region: "auto", AccessKey: "a", SecretKey: "s"}
	s, err := Open(context.Background(), c, name)
	if err != nil {
		t.Fatal(err)
	}
	return s
}

const xmssRec, vrfRec = 28, 100

func keySet(t *testing.T) map[string][]byte {
	var bin, xmss, vrf []byte
	var tgz bytes.Buffer
	gz := gzip.NewWriter(&tgz)
	tw := tar.NewWriter(gz)
	add := func(name, body string) {
		tw.WriteHeader(&tar.Header{Name: name, Mode: 0o600, Size: int64(len(body)), Typeflag: tar.TypeReg})
		tw.Write([]byte(body))
	}
	for i := range 4 {
		pub := bytes.Repeat([]byte{byte(0x10 + i)}, 40)
		root := bytes.Repeat([]byte{byte(0x80 + i)}, 40)
		bin = append(append(bin, pub...), root...)
		x := make([]byte, xmssRec)
		binary.LittleEndian.PutUint32(x[4:], 1023)
		xmss = append(xmss, x...)
		v := make([]byte, vrfRec)
		copy(v, root)
		v[vrfRec-1] = byte(i)
		vrf = append(vrf, v...)
		pk := hex.EncodeToString(pub)
		// Passwords come before their keystores, as tar may order them.
		add(fmt.Sprintf("secrets/0x%s", pk), fmt.Sprintf("password-%d", i))
		add(fmt.Sprintf("keys/0x%s/voting-keystore.json", pk),
			fmt.Sprintf(`{"version":5,"scheme":"leanxmss","path":"m/5326/3600/7/0/%d","pubkey":"%s","crypto":{}}`, i, pk))
	}
	tw.Close()
	gz.Close()
	var enc bytes.Buffer
	w, _ := age.Encrypt(&enc, team.Recipient())
	w.Write(tgz.Bytes())
	w.Close()
	return map[string][]byte{
		base + ".json": []byte(`{"leanvm":"0.24","xmss_leaves":"0:1023","vrf_slots":"0:4095"}`),
		base + ".bin":  bin, base + ".xmss": xmss, base + ".vrf": vrf,
		base + "-keystores.tar.gz.age": enc.Bytes(),
	}
}

func TestCaches(t *testing.T) {
	objs := keySet(t)
	s := bucket(t, objs)
	if s.LeanVM != "0.24" || s.XMSSLeaves != "0:1023" || s.VRFSlots != "0:4095" {
		t.Fatalf("Open: leanVM %q, ranges %q and %q", s.LeanVM, s.XMSSLeaves, s.VRFSlots)
	}
	if s.Accounts != 4 || s.XMSSRecord != xmssRec || s.VRFRecord != vrfRec {
		t.Fatalf("Open: %d accounts, records %d and %d", s.Accounts, s.XMSSRecord, s.VRFRecord)
	}
	got, err := s.Caches(context.Background(), []spec.Range{{Start: 1, End: 3}})
	if err != nil {
		t.Fatal(err)
	}
	name := "0011223344556677-7-validator"
	x, v := got[fmt.Sprintf("%s.xmss@%d", name, xmssRec)], got[fmt.Sprintf("%s.vrf@%d", name, vrfRec)]
	if len(got) != 4 || !bytes.Equal(x, objs[base+".xmss"][xmssRec:3*xmssRec]) || !bytes.Equal(v, objs[base+".vrf"][vrfRec:3*vrfRec]) {
		t.Fatalf("Caches(1-3) = %d files, want validators 1 and 2's records at their offsets", len(got))
	}
	if !bytes.Equal(got[name+".json@0"], objs[base+".json"]) || !bytes.Equal(got[name+".bin@80"], objs[base+".bin"][80:240]) {
		t.Error("Caches(1-3) lacks the parameters, or validators 1 and 2's public keys at their offset")
	}
	if _, err := s.Caches(context.Background(), []spec.Range{{Start: 3, End: 5}}); err == nil {
		t.Error("cut records past the key set")
	}
	// A VRF record that doesn't start with the validator's root is another
	// key's: the client would fail to load it, or sign with the wrong key.
	objs[base+".vrf"][2*vrfRec] ^= 1
	if _, err := s.Caches(context.Background(), []spec.Range{{Start: 1, End: 3}}); err == nil || !strings.Contains(err.Error(), "validator 2") {
		t.Errorf("Caches with a wrong VRF record: %v", err)
	}
}

func TestKeystores(t *testing.T) {
	objs := keySet(t)
	s := bucket(t, objs)
	ids := []age.Identity{team}
	ks, err := s.Keystores(context.Background(), 3, 7, ids)
	if err != nil {
		t.Fatal(err)
	}
	for i, k := range ks {
		if k.Pubkey != "0x"+strings.Repeat(fmt.Sprintf("%02x", 0x10+i), 40) || k.Password != fmt.Sprintf("password-%d", i) {
			t.Errorf("validator %d: %s with password %q", i, k.Pubkey, k.Password)
		}
	}
	if len(ks) != 3 {
		t.Errorf("%d keys, want 3", len(ks))
	}
	if _, err := s.Keystores(context.Background(), 3, 8, ids); err == nil {
		t.Error("took keystores built for chain 7 for chain 8")
	}
	other, _ := age.GenerateHybridIdentity()
	if _, err := s.Keystores(context.Background(), 3, 7, []age.Identity{other}); err == nil {
		t.Error("read the archive without a recipient's key")
	}
	// A keystore that isn't for the public key genesis has would never sign.
	objs[base+".bin"][80] ^= 1
	if _, err := s.Keystores(context.Background(), 3, 7, ids); err == nil || !strings.Contains(err.Error(), "validator 1") {
		t.Errorf("Keystores with a wrong public key: %v", err)
	}
}

// A set of the merged ERCs has generations in its paths and one cache file
// per key, which must be the ones its keystores name.
func TestKeyCaches(t *testing.T) {
	const xmssRec, vrfRec = 10 + 20*2, 10 + 40*128 // 2^14 leaves at level 13, 2^14 slots at level 7
	g0 := base + "-g0"
	var bin, xmss, vrf, tgz, enc bytes.Buffer
	gz := gzip.NewWriter(&tgz)
	tw := tar.NewWriter(gz)
	for i := range 3 {
		pk, root := strings.Repeat(fmt.Sprintf("%02x", 0x10+i), 40), strings.Repeat(fmt.Sprintf("%02x", 0x80+i), 40)
		b, _ := hex.DecodeString(pk + root)
		bin.Write(b)
		xmss.Write(append([]byte{1, 13, 0, 0, 0, 0, 0xff, 0x3f, 0, 0}, bytes.Repeat([]byte{byte(i)}, xmssRec-10)...))
		vrf.Write(append([]byte{1, 7, 0, 0, 0, 0, 0xff, 0x3f, 0, 0}, bytes.Repeat([]byte{byte(i)}, vrfRec-10)...))
		for name, body := range map[string]string{
			"secrets/0x" + pk:                        "pw",
			"keys/0x" + pk + "/voting-keystore.json": fmt.Sprintf(`{"version":5,"scheme":"leanxmss","path":"m/5326/3600/7/0/%d/0","pubkey":"%s","vrf_root":"%s"}`, i, pk, root),
		} {
			tw.WriteHeader(&tar.Header{Name: name, Mode: 0o600, Size: int64(len(body)), Typeflag: tar.TypeReg})
			tw.Write([]byte(body))
		}
	}
	tw.Close()
	gz.Close()
	w, _ := age.Encrypt(&enc, team.Recipient())
	w.Write(tgz.Bytes())
	w.Close()
	objs := map[string][]byte{
		g0 + ".json": []byte(`{"generation":0,"leanvm":"0.25","xmss_leaves":"0:16383","vrf_slots":"0:16383"}`),
		g0 + ".bin":  bin.Bytes(), g0 + ".xmsscache": xmss.Bytes(), g0 + ".vrfcache": vrf.Bytes(),
		g0 + "-keystores.tar.gz.age": enc.Bytes(),
	}
	s := bucketNamed(t, objs, name+"-g0")
	got, err := s.KeyCaches(context.Background(), []spec.Range{{Start: 1, End: 3}})
	if err != nil {
		t.Fatal(err)
	}
	pk := "0x" + strings.Repeat("12", 40)
	if len(got) != 2 || !bytes.Equal(got[pk].XMSS, xmss.Bytes()[2*xmssRec:]) || !bytes.Equal(got[pk].VRF, vrf.Bytes()[2*vrfRec:]) {
		t.Errorf("KeyCaches(1-3) = %d keys, want validators 1 and 2's caches by public key", len(got))
	}
	if ks, err := s.Keystores(context.Background(), 3, 7, []age.Identity{team}); err != nil || len(ks) != 3 {
		t.Errorf("Keystores = %d, %v", len(ks), err)
	}
	vrf.Bytes()[vrfRec+1] = 8 // another level
	if _, err := s.KeyCaches(context.Background(), []spec.Range{{Start: 1, End: 2}}); err == nil || !strings.Contains(err.Error(), "validator 1") {
		t.Errorf("KeyCaches with a cache of another level: %v", err)
	}
	for keyRange, level := range map[string]int{"0:16384": 13, "1:16383": 13, "0:32767": 13} {
		if _, err := cacheHead(keyRange, level, xmssNode, xmssRec); err == nil {
			t.Errorf("took caches of 2^14 leaves for %s", keyRange)
		}
	}
}
