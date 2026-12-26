package main

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"filippo.io/age"

	"github.com/ethpandaops/ethereum-devnets/internal/keys"
	"github.com/ethpandaops/ethereum-devnets/internal/pqkeys"
	"github.com/ethpandaops/ethereum-devnets/internal/spec"
)

// A network on a key set takes the validators the set has, unchanged, and
// generates only the rest, which the set gains without its stored batches
// changing. A second publish changes nothing, and a batch in the set from
// another mnemonic stops publishing before anything is uploaded.
func TestKeysPublishReusesAndExtendsKeySet(t *testing.T) {
	const mnemonic = "abandon abandon abandon abandon abandon abandon abandon abandon abandon abandon abandon about"
	ctx := context.Background()
	c, b := newFakeBucket(t)
	id, _ := age.GenerateX25519Identity()
	recipients, ids := []age.Recipient{id.Recipient()}, []age.Identity{id}
	seed, _ := keys.Seed(mnemonic)
	set := keys.SetPrefix + "glamsterdam/" + pqkeys.Fingerprint(seed)

	// The set holds validators 0 to 2, as an earlier network left them.
	stored, _ := keys.Generate(seed, 0, 3)
	tmp := t.TempDir()
	if err := keys.Save(tmp, stored, 0, keys.BatchSize, recipients); err != nil {
		t.Fatal(err)
	}
	first, _ := os.ReadFile(filepath.Join(tmp, "batches", "0-3.age"))
	b.put(set+"/batches/0-3.age", first, 0)

	n := &spec.Network{Name: "pilot-devnet-9", Genesis: spec.Genesis{Validators: 5, BLSKeys: strings.TrimPrefix(set, keys.SetPrefix)}}
	out := t.TempDir()
	if err := publishKeys(ctx, c, n, mnemonic, recipients, ids, out); err != nil {
		t.Fatal(err)
	}
	before := b.keys()
	want := []string{set + "/batches/0-3.age", set + "/batches/3-5.age", "pilot-devnet-9/keys/batches/0-5.age"}
	if !slices.Equal(before, want) {
		t.Fatalf("bucket: %v, want %v", before, want)
	}
	if got := b.objs[set+"/batches/0-3.age"]; !bytes.Equal(got, first) {
		t.Error("the set's stored batch changed")
	}

	// Read back what the bucket holds, as the deploy job would.
	load := func(prefix string) []keys.Key {
		dir := t.TempDir()
		for _, k := range b.keys() {
			if name, ok := strings.CutPrefix(k, prefix+"/batches/"); ok {
				os.MkdirAll(filepath.Join(dir, "batches"), 0o755)
				os.WriteFile(filepath.Join(dir, "batches", name), b.objs[k], 0o644)
			}
		}
		ks, err := keys.Load(dir, ids)
		if err != nil {
			t.Fatal(err)
		}
		return ks
	}
	net, inSet := load("pilot-devnet-9/keys"), load(set)
	if len(net) != 5 || len(inSet) != 5 {
		t.Fatalf("network has %d keys and the set %d, want 5 each", len(net), len(inSet))
	}
	if err := keys.Verify(seed, 0, net); err != nil {
		t.Fatal(err)
	}
	for i := range net {
		// Reused keys keep their keystores; new ones are the same in both.
		if !bytes.Equal(net[i].Keystore, inSet[i].Keystore) || net[i].Password != inSet[i].Password {
			t.Errorf("validator %d differs between the network and the set", i)
		}
		if i < 3 && !bytes.Equal(net[i].Keystore, stored[i].Keystore) {
			t.Errorf("validator %d was regenerated instead of reused", i)
		}
	}

	if err := publishKeys(ctx, c, n, mnemonic, recipients, ids, out); err != nil {
		t.Fatal(err)
	}
	if got := b.keys(); !slices.Equal(got, before) {
		t.Errorf("a second publish changed the bucket: %v", got)
	}

	// A batch from another mnemonic, put under this mnemonic's set name.
	otherSeed, _ := keys.Seed("legal winner thank year wave sausage worth useful legal winner thank yellow")
	forged, _ := keys.Generate(otherSeed, 0, 3)
	tmp = t.TempDir()
	keys.Save(tmp, forged, 0, keys.BatchSize, recipients)
	raw, _ := os.ReadFile(filepath.Join(tmp, "batches", "0-3.age"))
	other := keys.SetPrefix + "other/" + pqkeys.Fingerprint(seed)
	b.put(other+"/batches/0-3.age", raw, 0)
	n2 := &spec.Network{Name: "pilot-devnet-8", Genesis: spec.Genesis{Validators: 5, BLSKeys: strings.TrimPrefix(other, keys.SetPrefix)}}
	err := publishKeys(ctx, c, n2, mnemonic, recipients, ids, t.TempDir())
	if err == nil || !strings.Contains(err.Error(), "validator 0 doesn't derive from this network's mnemonic") {
		t.Fatalf("forged set: %v", err)
	}
	for _, k := range b.keys() {
		if strings.HasPrefix(k, "pilot-devnet-8/") || k == other+"/batches/3-5.age" {
			t.Errorf("uploaded %s from a forged set", k)
		}
	}
}

// Batches upload in parallel, so an interrupted publish can leave a batch
// past a gap. The rerun fills the gap and replaces that batch, which nothing
// read, instead of refusing it as changed.
func TestKeysPublishRecoversFromPartialUpload(t *testing.T) {
	const mnemonic = "abandon abandon abandon abandon abandon abandon abandon abandon abandon abandon abandon about"
	c, b := newFakeBucket(t)
	id, _ := age.GenerateX25519Identity()
	recipients, ids := []age.Recipient{id.Recipient()}, []age.Identity{id}
	seed, _ := keys.Seed(mnemonic)
	ks, _ := keys.Generate(seed, 0, 3000)
	tmp := t.TempDir()
	if err := keys.Save(tmp, ks, 0, keys.BatchSize, recipients); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"0-1000.age", "2000-3000.age"} {
		raw, _ := os.ReadFile(filepath.Join(tmp, "batches", name))
		b.put("pilot-devnet-9/keys/batches/"+name, raw, 0)
	}
	kept := b.objs["pilot-devnet-9/keys/batches/0-1000.age"]

	n := &spec.Network{Name: "pilot-devnet-9", Genesis: spec.Genesis{Validators: 3000}}
	if err := publishKeys(context.Background(), c, n, mnemonic, recipients, ids, t.TempDir()); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(b.objs["pilot-devnet-9/keys/batches/0-1000.age"], kept) {
		t.Error("replaced a batch in the chain")
	}
	dir := t.TempDir()
	os.MkdirAll(filepath.Join(dir, "batches"), 0o755)
	for _, k := range b.keys() {
		os.WriteFile(filepath.Join(dir, "batches", filepath.Base(k)), b.objs[k], 0o644)
	}
	got, err := keys.Load(dir, ids)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 3000 {
		t.Fatalf("bucket chain covers %d validators, want 3000", len(got))
	}
	if err := keys.Verify(seed, 0, got); err != nil {
		t.Fatal(err)
	}
}
