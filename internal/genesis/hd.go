package genesis

import (
	"crypto/hmac"
	"crypto/sha512"
	"encoding/binary"
	"encoding/hex"
	"errors"

	"github.com/decred/dcrd/dcrec/secp256k1/v4"
	"github.com/tyler-smith/go-bip39"
)

// PremineAccounts is how many of the mnemonic's accounts the generator
// premines (indexes 0 to 20).
const PremineAccounts = 21

// ToolingAccounts are the premined mnemonic accounts the Kubernetes tooling
// spends from, by the kubernetes.sops.yaml key that holds each one's private
// key. docs/genesis.md lists every genesis allocation.
var ToolingAccounts = map[string]uint32{
	"secret_spamoor_privkey":   10,
	"secret_assertoor_privkey": 11,
	"secret_faucet_privkey":    12,
	// faucet-agents' payout wallet and its REST wallet.
	"secret_faucet_agents_privkey":      13,
	"secret_faucet_agents_rest_privkey": 14,
}

// MnemonicKey is the hex private key of the mnemonic's account i, at
// m/44'/60'/0'/0/i: the accounts the generator premines.
func MnemonicKey(mnemonic string, i uint32) (string, error) {
	seed, err := bip39.NewSeedWithErrorChecking(mnemonic, "")
	if err != nil {
		return "", err
	}
	mac := hmac.New(sha512.New, []byte("Bitcoin seed"))
	mac.Write(seed)
	I := mac.Sum(nil)
	key, chain := I[:32], I[32:]
	const hardened = 1 << 31
	for _, idx := range []uint32{44 + hardened, 60 + hardened, hardened, 0, i} {
		data := make([]byte, 0, 37)
		if idx >= hardened {
			data = append(append(data, 0), key...)
		} else {
			data = append(data, secp256k1.PrivKeyFromBytes(key).PubKey().SerializeCompressed()...)
		}
		data = binary.BigEndian.AppendUint32(data, idx)
		mac := hmac.New(sha512.New, chain)
		mac.Write(data)
		I := mac.Sum(nil)
		var k, parent secp256k1.ModNScalar
		if k.SetByteSlice(I[:32]) {
			return "", errors.New("derived key out of range")
		}
		parent.SetByteSlice(key)
		k.Add(&parent)
		if k.IsZero() {
			return "", errors.New("derived key is zero")
		}
		b := k.Bytes()
		key, chain = b[:], I[32:]
	}
	return hex.EncodeToString(key), nil
}
