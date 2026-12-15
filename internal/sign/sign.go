// Package sign signs what CI publishes for nodes, the pointer and each
// revision's manifest, with an ML-DSA-65 key. Nodes pin the public key from
// their user data and apply nothing that doesn't verify.
package sign

import (
	"crypto/mldsa"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"strings"
)

// Envelope is a signed document as stored in the bucket.
type Envelope struct {
	Payload   string `json:"payload"`
	Signature string `json:"signature"`
}

// LoadKey reads a signing key: 32 bytes of hex, the ML-DSA seed.
func LoadKey(path string) (*mldsa.PrivateKey, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	seed, err := hex.DecodeString(strings.TrimSpace(string(raw)))
	if err != nil || len(seed) != mldsa.PrivateKeySize {
		return nil, fmt.Errorf("%s: want %d bytes of hex", path, mldsa.PrivateKeySize)
	}
	return mldsa.NewPrivateKey(mldsa.MLDSA65(), seed)
}

// PublicKey encodes the key nodes pin, as base64.
func PublicKey(k *mldsa.PrivateKey) string {
	return base64.StdEncoding.EncodeToString(k.PublicKey().Bytes())
}

// Seal signs v as JSON under kind, which names what the document is, so a
// signed pointer can never pass as a manifest.
func Seal(k *mldsa.PrivateKey, kind string, v any) ([]byte, error) {
	payload, err := json.Marshal(v)
	if err != nil {
		return nil, err
	}
	sig, err := k.Sign(nil, payload, &mldsa.Options{Context: "ethereum-devnets/" + kind})
	if err != nil {
		return nil, err
	}
	return json.MarshalIndent(Envelope{
		Payload:   base64.StdEncoding.EncodeToString(payload),
		Signature: base64.StdEncoding.EncodeToString(sig),
	}, "", "  ")
}

// Open verifies an envelope of kind against the pinned public key and decodes
// its payload into v.
func Open(publicKey, kind string, raw []byte, v any) error {
	pkb, err := base64.StdEncoding.DecodeString(strings.TrimSpace(publicKey))
	if err != nil {
		return fmt.Errorf("signing public key: %w", err)
	}
	pk, err := mldsa.NewPublicKey(mldsa.MLDSA65(), pkb)
	if err != nil {
		return fmt.Errorf("signing public key: %w", err)
	}
	var e Envelope
	if err := json.Unmarshal(raw, &e); err != nil {
		return fmt.Errorf("%s: not a signed envelope", kind)
	}
	payload, err1 := base64.StdEncoding.DecodeString(e.Payload)
	sig, err2 := base64.StdEncoding.DecodeString(e.Signature)
	if err1 != nil || err2 != nil {
		return fmt.Errorf("%s: not a signed envelope", kind)
	}
	if err := mldsa.Verify(pk, payload, sig, &mldsa.Options{Context: "ethereum-devnets/" + kind}); err != nil {
		return fmt.Errorf("%s: bad signature", kind)
	}
	return json.Unmarshal(payload, v)
}
