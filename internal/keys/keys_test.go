package keys

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"filippo.io/age"
	"github.com/ethpandaops/ethereum-devnets/internal/spec"
	keystorev4 "github.com/protolambda/go-keystorev4"
)

const mnemonic = "abandon abandon abandon abandon abandon abandon abandon abandon abandon abandon abandon about"

// From eth2-val-tools keystores --source-min=3 --source-max=6 with the same
// mnemonic: the keys genesis deposits, so a node signs for its own validators.
var want = []string{
	"0x9948ea3862b8889636c3caeaa1b9877a12cffca9bf6a1ef2264fa7e69604d55c56b4f519062e6785d21d3c9593c2adcd",
	"0x849b4bcd8670f81909baad27c4d9c8d9b956b19192f12af8fe57d30731fa11a55a97a1ab72bb1cfd76c1461dcaba714a",
	"0xa3c18d49ec861b44daf7700508d493f0df9a0fbc0221801084ced63e104248e0bc2550efa6a1dfbdd2c4f637d53147c4",
}

func TestGenerateMatchesGenesisKeys(t *testing.T) {
	seed, err := Seed(mnemonic)
	if err != nil {
		t.Fatal(err)
	}
	keys, err := Generate(seed, 3, 6)
	if err != nil {
		t.Fatal(err)
	}
	for i, k := range keys {
		if k.Pubkey != want[i] {
			t.Errorf("validator %d: %s, want %s", i+3, k.Pubkey, want[i])
		}
		var ks keystorev4.Keystore
		json.Unmarshal(k.Keystore, &ks)
		if _, err := ks.Decrypt([]byte(k.Password)); err != nil {
			t.Errorf("validator %d: keystore doesn't open with its password: %v", i+3, err)
		}
		if _, err := ks.Decrypt([]byte(keys[(i+1)%3].Password)); err == nil {
			t.Errorf("validator %d: keystore opens with another validator's password", i+3)
		}
	}
	if _, err := Seed("abandon abandon"); err == nil {
		t.Error("accepted an invalid mnemonic")
	}
}

func TestLayout(t *testing.T) {
	seed, _ := Seed(mnemonic)
	keys, _ := Generate(seed, 0, 6)
	files, err := Layout("teku", keys, rs("3-5"), false)
	if err != nil {
		t.Fatal(err)
	}
	if string(files[".keyrange"]) != "3-5" || len(files) != 5 {
		t.Fatalf("teku layout for 3-5: %v", names(files))
	}
	if string(files["teku-secrets/"+want[0]+".txt"]) != keys[3].Password || files["teku-keys/"+want[1]+".json"] == nil {
		t.Errorf("teku files don't name validators 3 and 4: %v", names(files))
	}
	two, _ := Layout("lighthouse", keys, rs("0-1", "3-4"), false)
	if string(two[".keyrange"]) != "0-1,3-4" || two["keys/"+want[0]+"/voting-keystore.json"] == nil || len(two) != 5 {
		t.Errorf("lighthouse layout for two ranges: %v", names(two))
	}
	lh, _ := Layout("lighthouse", keys, rs("3-4"), false)
	if lh["keys/"+want[0]+"/voting-keystore.json"] == nil || string(lh["secrets/"+want[0]]) != keys[3].Password {
		t.Errorf("lighthouse layout: %v", names(lh))
	}

	// Prysm's wallet holds the selected keys and opens with its password file.
	p, err := Layout("prysm", keys, rs("3-4", "5-6", "4-5"), false)
	if err != nil {
		t.Fatal(err)
	}
	var ks keystorev4.Keystore
	json.Unmarshal(p["prysm/direct/accounts/all-accounts.keystore.json"], &ks)
	plain, err := ks.Decrypt(p["prysm_wallet_pass.txt"])
	if err != nil {
		t.Fatal(err)
	}
	var store struct {
		PublicKeys [][]byte `json:"public_keys"`
	}
	json.Unmarshal(plain, &store)
	// Three ranges, out of order, still give exactly validators 3, 4 and 5.
	if len(store.PublicKeys) != 3 || "0x"+hex.EncodeToString(store.PublicKeys[1]) != want[2] || "0x"+hex.EncodeToString(store.PublicKeys[2]) != want[1] {
		t.Errorf("prysm wallet keys: %d", len(store.PublicKeys))
	}

	// leanXMSS keystores aren't BLS keys, so Prysm can't wallet them: it
	// reads Teku's layout through --xmss-keys-dir and --xmss-secrets-dir.
	pqKeys := []Key{{Pubkey: "0xaa", Keystore: []byte(`{"version":5}`), Password: "pa"}, {Pubkey: "0xbb", Keystore: []byte(`{"version":5}`), Password: "pb"}}
	pq, err := Layout("prysm", pqKeys, rs("1-2"), true)
	if err != nil {
		t.Fatal(err)
	}
	if len(pq) != 3 || string(pq["teku-secrets/0xbb.txt"]) != "pb" || pq["teku-keys/0xbb.json"] == nil {
		t.Errorf("prysm pq layout: %v", names(pq))
	}

	if _, err := Layout("lighthouse", keys, rs("0-2", "5-7"), false); err == nil {
		t.Error("laid out validators that were never generated")
	}
}

func TestSaveLoad(t *testing.T) {
	seed, _ := Seed(mnemonic)
	keys, _ := Generate(seed, 0, 7)
	team, _ := age.GenerateHybridIdentity()
	other, _ := age.GenerateHybridIdentity()
	to := []age.Recipient{team.Recipient()}
	dir := t.TempDir()
	if got, err := Load(dir, []age.Identity{team}); err != nil || len(got) != 0 {
		t.Fatalf("load with no batches: %d keys, %v", len(got), err)
	}
	// A network of 5 that grows to 7 keeps its batches and adds one.
	if err := Save(dir, keys[:5], 0, 2, to); err != nil {
		t.Fatal(err)
	}
	if err := Save(dir, keys, 5, 2, to); err != nil {
		t.Fatal(err)
	}
	batches, _ := filepath.Glob(filepath.Join(dir, "batches", "*"))
	slices.Sort(batches)
	if len(batches) != 4 || filepath.Base(batches[3]) != "5-7.age" {
		t.Fatalf("batches %v; want 0-2, 2-4, 4-5, 5-7", batches)
	}
	got, err := Load(dir, []age.Identity{team})
	if err != nil || len(got) != 7 {
		t.Fatalf("load: %d keys, %v", len(got), err)
	}
	for i := range keys {
		if got[i].Pubkey != keys[i].Pubkey || got[i].Password != keys[i].Password || !bytes.Equal(got[i].Keystore, keys[i].Keystore) {
			t.Errorf("validator %d doesn't round-trip", i)
		}
	}
	if _, err := Load(dir, []age.Identity{other}); err == nil {
		t.Error("batches opened for someone who isn't a recipient")
	}
	// Keys past a gap don't count, so keygen fills the gap instead of
	// lining up the wrong keys with validator indices.
	os.Remove(filepath.Join(dir, "batches", "2-4.age"))
	if got, err := Load(dir, []age.Identity{team}); err != nil || len(got) != 2 {
		t.Errorf("load past a gap: %d keys, %v; want 2", len(got), err)
	}
}

// Converting keeps every keystore and password, so the validators files
// built from them stay valid.
func TestConvertLegacy(t *testing.T) {
	seed, _ := Seed(mnemonic)
	keys, _ := Generate(seed, 0, 3)
	team, _ := age.GenerateHybridIdentity()
	dir := t.TempDir()
	os.MkdirAll(filepath.Join(dir, "keystores"), 0o755)
	pubkeys, passwords := []string{}, map[string]string{}
	for _, k := range keys {
		pubkeys = append(pubkeys, k.Pubkey)
		passwords[k.Pubkey] = k.Password
		os.WriteFile(filepath.Join(dir, "keystores", k.Pubkey+".json"), k.Keystore, 0o644)
	}
	b, _ := json.Marshal(pubkeys)
	os.WriteFile(filepath.Join(dir, "pubkeys.json"), b, 0o644)
	var enc bytes.Buffer
	w, _ := age.Encrypt(&enc, team.Recipient())
	json.NewEncoder(w).Encode(passwords)
	w.Close()
	os.WriteFile(filepath.Join(dir, "passwords.age"), enc.Bytes(), 0o644)

	legacy, err := LoadLegacy(dir, []age.Identity{team})
	if err != nil {
		t.Fatal(err)
	}
	if err := Save(dir, legacy, 0, BatchSize, []age.Recipient{team.Recipient()}); err != nil {
		t.Fatal(err)
	}
	got, err := Load(dir, []age.Identity{team})
	if err != nil || len(got) != 3 {
		t.Fatalf("load: %d keys, %v", len(got), err)
	}
	for i := range keys {
		if got[i].Pubkey != keys[i].Pubkey || got[i].Password != keys[i].Password || !bytes.Equal(got[i].Keystore, keys[i].Keystore) {
			t.Errorf("validator %d changed in conversion", i)
		}
	}
	if !IsLegacy("keystores/"+keys[0].Pubkey+".json") || !IsLegacy("passwords.age") || IsLegacy("batches/0-3.age") {
		t.Error("IsLegacy misclassifies the layouts")
	}
}

func TestChain(t *testing.T) {
	chain, n := Chain([]string{"1000-2000.age", "0-600.age", "0-1000.age", "3000-4000.age", "2000-x.age", "notes.txt", "2000-2500.age"})
	var got []string
	for _, b := range chain {
		got = append(got, b.Name)
	}
	if n != 2500 || !slices.Equal(got, []string{"0-1000.age", "1000-2000.age", "2000-2500.age"}) {
		t.Errorf("chain %v to %d; want 0-1000, 1000-2000, 2000-2500 to 2500", got, n)
	}
}

func names(m map[string][]byte) []string {
	var out []string
	for k := range m {
		out = append(out, strings.ReplaceAll(k, want[0], "V3"))
	}
	slices.Sort(out)
	return out
}

func rs(ranges ...string) []spec.Range {
	var out []spec.Range
	for _, r := range ranges {
		x, _ := spec.ParseRange(r)
		out = append(out, x)
	}
	return out
}

// Verify takes a key only at its own index, and only when its keystore holds
// that index's secret, whatever public key the batch claims.
func TestVerify(t *testing.T) {
	seed, _ := Seed(mnemonic)
	keys, _ := Generate(seed, 3, 6)
	if err := Verify(seed, 3, keys); err != nil {
		t.Fatalf("generated keys: %v", err)
	}
	if err := Verify(seed, 4, keys); err == nil {
		t.Error("accepted keys at the wrong index")
	}
	swapped := slices.Clone(keys)
	swapped[1].Keystore, swapped[1].Password = keys[2].Keystore, keys[2].Password
	if err := Verify(seed, 3, swapped); err == nil || !strings.Contains(err.Error(), "validator 4 ") {
		t.Errorf("another validator's keystore under validator 4's public key: %v", err)
	}
	other, _ := Seed("legal winner thank year wave sausage worth useful legal winner thank yellow")
	if err := Verify(other, 3, keys); err == nil {
		t.Error("accepted keys from another mnemonic")
	}
}
