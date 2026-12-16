// Package keys generates a network's validator keystores once, stores them
// for CI, and lays out one node's keys the way its consensus client reads
// them, matching what eth2-val-tools keystores writes today.
//
// In the networks bucket, under <network>/keys/:
//
//	pubkeys.json               every validator's public key, in index order
//	keystores/<pubkey>.json    EIP-2335 keystore, each with its own password
//	passwords.age              pubkey -> password, encrypted to the team and CI
//
// Keystores never change once generated, so moving validators between nodes
// only moves passwords: CI puts a node's keystores and their passwords in
// that node's secrets.age.
package keys

import (
	"bytes"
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

// Save writes keys under dir, with the passwords encrypted to recipients.
func Save(dir string, keys []Key, recipients []age.Recipient) error {
	if err := os.MkdirAll(filepath.Join(dir, "keystores"), 0o755); err != nil {
		return err
	}
	pubkeys := make([]string, len(keys))
	passwords := map[string]string{}
	for i, k := range keys {
		pubkeys[i] = k.Pubkey
		passwords[k.Pubkey] = k.Password
		if err := os.WriteFile(filepath.Join(dir, "keystores", k.Pubkey+".json"), k.Keystore, 0o644); err != nil {
			return err
		}
	}
	var enc bytes.Buffer
	w, err := age.Encrypt(&enc, recipients...)
	if err != nil {
		return err
	}
	if err := json.NewEncoder(w).Encode(passwords); err != nil {
		return err
	}
	if err := w.Close(); err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(dir, "passwords.age"), enc.Bytes(), 0o644); err != nil {
		return err
	}
	b, _ := json.MarshalIndent(pubkeys, "", "  ")
	return os.WriteFile(filepath.Join(dir, "pubkeys.json"), append(b, '\n'), 0o644)
}

// Load reads every key Save wrote under dir, decrypting the passwords with
// one of ids.
func Load(dir string, ids []age.Identity) ([]Key, error) {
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
// .keyrange marker the validator_keys role compares.
func Layout(cl string, keys []Key, ranges []spec.Range) (map[string][]byte, error) {
	sel, err := Select(keys, ranges)
	if err != nil {
		return nil, err
	}
	files := map[string][]byte{".keyrange": []byte(spec.Ranges(ranges))}
	for _, k := range sel {
		switch cl {
		// silver's nodes run Lighthouse's validator client (ansible/group_vars/silver.yaml).
		case "lighthouse", "lodestar", "ethlambda", "silver":
			files["keys/"+k.Pubkey+"/voting-keystore.json"] = k.Keystore
			files["secrets/"+k.Pubkey] = []byte(k.Password)
		case "nimbus":
			files["nimbus-keys/"+k.Pubkey+"/keystore.json"] = k.Keystore
			files["secrets/"+k.Pubkey] = []byte(k.Password)
		case "teku", "grandine":
			files["teku-keys/"+k.Pubkey+".json"] = k.Keystore
			files["teku-secrets/"+k.Pubkey+".txt"] = []byte(k.Password)
		case "prysm":
		default:
			return nil, fmt.Errorf("no validator key layout for %q", cl)
		}
	}
	if cl == "prysm" {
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
