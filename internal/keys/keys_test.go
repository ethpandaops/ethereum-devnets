package keys

import (
	"encoding/hex"
	"encoding/json"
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
	files, err := Layout("teku", keys, rs("3-5"))
	if err != nil {
		t.Fatal(err)
	}
	if string(files[".keyrange"]) != "3-5" || len(files) != 5 {
		t.Fatalf("teku layout for 3-5: %v", names(files))
	}
	if string(files["teku-secrets/"+want[0]+".txt"]) != keys[3].Password || files["teku-keys/"+want[1]+".json"] == nil {
		t.Errorf("teku files don't name validators 3 and 4: %v", names(files))
	}
	two, _ := Layout("lighthouse", keys, rs("0-1", "3-4"))
	if string(two[".keyrange"]) != "0-1,3-4" || two["keys/"+want[0]+"/voting-keystore.json"] == nil || len(two) != 5 {
		t.Errorf("lighthouse layout for two ranges: %v", names(two))
	}
	lh, _ := Layout("lighthouse", keys, rs("3-4"))
	if lh["keys/"+want[0]+"/voting-keystore.json"] == nil || string(lh["secrets/"+want[0]]) != keys[3].Password {
		t.Errorf("lighthouse layout: %v", names(lh))
	}

	// Prysm's wallet holds the selected keys and opens with its password file.
	p, err := Layout("prysm", keys, rs("3-4", "5-6", "4-5"))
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

	if _, err := Layout("lighthouse", keys, rs("0-2", "5-7")); err == nil {
		t.Error("laid out validators that were never generated")
	}
}

func TestSaveLoad(t *testing.T) {
	seed, _ := Seed(mnemonic)
	keys, _ := Generate(seed, 0, 2)
	team, _ := age.GenerateHybridIdentity()
	other, _ := age.GenerateHybridIdentity()
	dir := t.TempDir()
	if err := Save(dir, keys, []age.Recipient{team.Recipient()}); err != nil {
		t.Fatal(err)
	}
	got, err := Load(dir, []age.Identity{team})
	if err != nil || len(got) != 2 || got[1].Password != keys[1].Password || got[1].Pubkey != keys[1].Pubkey {
		t.Fatalf("load: %v", err)
	}
	if _, err := Load(dir, []age.Identity{other}); err == nil {
		t.Error("passwords opened for someone who isn't a recipient")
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
