package main

import (
	"bytes"
	"crypto/mldsa"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"filippo.io/age"

	"github.com/ethpandaops/ethereum-devnets/internal/bundle"
	"github.com/ethpandaops/ethereum-devnets/internal/keys"
	"github.com/ethpandaops/ethereum-devnets/internal/pqkeys"
	"github.com/ethpandaops/ethereum-devnets/internal/render"
	"github.com/ethpandaops/ethereum-devnets/internal/sign"
	"github.com/ethpandaops/ethereum-devnets/internal/spec"
)

// Anyone who can write to the bucket can put a file encrypted to a node in
// validators/, so bundle reuses one only when a manifest CI signed lists it
// with that hash, and rebuilds it otherwise.
func TestValidatorsFileReusesOnlySignedFiles(t *testing.T) {
	ci, _ := mldsa.GenerateKey(mldsa.MLDSA65())
	other, _ := mldsa.GenerateKey(mldsa.MLDSA65())
	node, _ := age.GenerateHybridIdentity()
	seed, _ := keys.Seed("abandon abandon abandon abandon abandon abandon abandon abandon abandon abandon abandon about")
	all, _ := keys.Generate(seed, 0, 2)
	h := render.Host{Name: "lighthouse-geth-1", CL: "lighthouse", Validators: []spec.Range{{Start: 0, End: 2}}, Keyrange: "0-2"}
	pub := node.Recipient().String()
	out := t.TempDir()

	first, err := validatorsFile(out, "net", h, pub, all, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	built, _ := os.ReadFile(filepath.Join(out, first.Key))
	publish := func(k *mldsa.PrivateKey) {
		m, _ := sign.Seal(k, "manifest", bundle.Manifest{Network: "net", Revision: "r1", Validators: map[string]bundle.File{h.Name: first}})
		p, _ := sign.Seal(k, "pointer", bundle.Pointer{Network: "net", Serial: 1, Revision: "r1"})
		os.MkdirAll(filepath.Join(out, "net", "revisions", "r1"), 0o755)
		os.WriteFile(filepath.Join(out, bundle.ManifestKey("net", "r1")), m, 0o644)
		os.WriteFile(filepath.Join(out, bundle.PointerKey("net")), p, 0o644)
	}
	reused := func() bool {
		f, err := validatorsFile(out, "net", h, pub, all, publishedValidators(out, "net", sign.PublicKey(ci)), nil)
		if err != nil {
			t.Fatal(err)
		}
		b, _ := os.ReadFile(filepath.Join(out, f.Key))
		if f.Key != first.Key || f.SHA256 != bundle.Hash(b) {
			t.Fatalf("validators file %s doesn't match its hash", f.Key)
		}
		return bytes.Equal(b, built)
	}

	publish(ci)
	if !reused() {
		t.Error("rebuilt a file CI's signed manifest lists")
	}
	publish(other)
	if reused() {
		t.Error("reused a file listed only by a manifest someone else signed")
	}
	// A file swapped in the bucket under a name CI signed is rebuilt too.
	os.WriteFile(filepath.Join(out, first.Key), built, 0o644)
	publish(ci)
	os.WriteFile(filepath.Join(out, first.Key), []byte("forged"), 0o644)
	if reused() {
		t.Error("reused a file whose hash differs from the signed manifest")
	}
}

// Vector masks exactly these values in a node's logs: each line of a nested
// or multi-line secret, and nothing short enough to mask ordinary text.
func TestRedactValues(t *testing.T) {
	got := redactValues(map[string]any{
		"secret_a":        map[string]any{"user": "devnet", "password": "0123456789abcdef0123"},                              // gitleaks:allow (fake fixture)
		"host_key":        "-----BEGIN PRIVATE KEY-----\nMC4CAQAwBQYDK2VwBCIEIAbcdefghijklmnop\n-----END PRIVATE KEY-----\n", // gitleaks:allow (fake fixture)
		"list":            []any{"listed-secret-value-1"},
		"control":         "has\ta-tab-in-it-somewhere",
		"same":            "0123456789abcdef0123",
		"devnet_canary":   leakCanary("pilot-devnet-0"),
		"short_but_whole": "15-chars-long!!",
	})
	want := []any{
		"-----BEGIN PRIVATE KEY-----", // gitleaks:allow
		"-----END PRIVATE KEY-----",   // gitleaks:allow
		"0123456789abcdef0123",
		"MC4CAQAwBQYDK2VwBCIEIAbcdefghijklmnop", // gitleaks:allow
		leakCanary("pilot-devnet-0"),
		"listed-secret-value-1",
	}
	if !slices.Equal(got, want) {
		t.Errorf("got %q\nwant %q", got, want)
	}
}

// Clients look for a key's caches under its keystore's name. They skip a
// cache under another name and build the key, which takes hours for a node.
func TestAddKeyCaches(t *testing.T) {
	files := map[string][]byte{
		".keyrange": nil, "keys/0xaa/voting-keystore.json": nil, "secrets/0xaa": nil,
		"teku-keys/0xaa.json": nil, "teku-secrets/0xaa.txt": nil,
	}
	addKeyCaches(files, map[string]pqkeys.KeyCache{"0xaa": {XMSS: []byte("x"), VRF: []byte("v")}, "0xbb": {}})
	for _, keystore := range []string{"keys/0xaa/voting-keystore", "teku-keys/0xaa"} {
		if string(files[keystore+".xmsscache"]) != "x" || string(files[keystore+".vrfcache"]) != "v" {
			t.Errorf("%s has no caches beside it", keystore)
		}
	}
	if len(files) != 9 {
		t.Errorf("%d files, want the 5 of the layout and 4 caches", len(files))
	}
}
