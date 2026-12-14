// Package nodekey turns a node's 32-byte age seed, which OpenTofu generates
// and puts in the node's user data, into its post-quantum age identity.
// devnetctl uses it for the public key in infra.json; the applier uses it to
// decrypt the node's secrets.
package nodekey

import (
	"encoding/hex"
	"fmt"
	"strings"

	"filippo.io/age"
)

// Identity parses a hex seed into an age1pq1 identity. The seed is the
// ML-KEM-768+X25519 private key, which age encodes as Bech32 with the
// AGE-SECRET-KEY-PQ- prefix.
func Identity(seedHex string) (*age.HybridIdentity, error) {
	seed, err := hex.DecodeString(strings.TrimSpace(seedHex))
	if err != nil || len(seed) != 32 {
		return nil, fmt.Errorf("age seed must be 32 bytes of hex")
	}
	return age.ParseHybridIdentity(strings.ToUpper(bech32("age-secret-key-pq-", seed)))
}

const charset = "qpzry9x8gf2tvdw0s3jn54khce6mua7l"

func polymod(values []byte) uint32 {
	gen := []uint32{0x3b6a57b2, 0x26508e6d, 0x1ea119fa, 0x3d4233dd, 0x2a1462b3}
	chk := uint32(1)
	for _, v := range values {
		b := chk >> 25
		chk = (chk&0x1ffffff)<<5 ^ uint32(v)
		for i := 0; i < 5; i++ {
			if (b>>uint(i))&1 == 1 {
				chk ^= gen[i]
			}
		}
	}
	return chk
}

// bech32 encodes data with the BIP 173 checksum, without its 90-character
// limit, as age does.
func bech32(hrp string, data []byte) string {
	var conv []byte
	acc, bits := 0, 0
	for _, b := range data {
		acc = acc<<8 | int(b)
		bits += 8
		for bits >= 5 {
			bits -= 5
			conv = append(conv, byte(acc>>bits&31))
		}
	}
	if bits > 0 {
		conv = append(conv, byte(acc<<(5-bits)&31))
	}
	var values []byte
	for _, c := range hrp {
		values = append(values, byte(c>>5))
	}
	values = append(values, 0)
	for _, c := range hrp {
		values = append(values, byte(c&31))
	}
	values = append(values, conv...)
	mod := polymod(append(values, 0, 0, 0, 0, 0, 0)) ^ 1
	var b strings.Builder
	b.WriteString(hrp + "1")
	for _, v := range conv {
		b.WriteByte(charset[v])
	}
	for i := 0; i < 6; i++ {
		b.WriteByte(charset[(mod>>uint(5*(5-i)))&31])
	}
	return b.String()
}
