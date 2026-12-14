package nodekey

import (
	"bytes"
	"io"
	"strings"
	"testing"

	"filippo.io/age"
)

// A file encrypted to the recipient devnetctl publishes decrypts with the
// identity the applier derives from the same seed, and age's own parser
// accepts the encoding byte for byte.
func TestIdentityRoundTrip(t *testing.T) {
	seed := "000102030405060708090a0b0c0d0e0f101112131415161718191a1b1c1d1e1f"
	id, err := Identity(seed)
	if err != nil {
		t.Fatal(err)
	}
	if want := strings.ToUpper(bech32("age-secret-key-pq-", mustHex(seed))); id.String() != want {
		t.Fatalf("age re-encodes the identity as %s, want %s", id.String(), want)
	}
	if !strings.HasPrefix(id.Recipient().String(), "age1pq1") {
		t.Fatalf("recipient %s is not post-quantum", id.Recipient())
	}
	var ct bytes.Buffer
	w, _ := age.Encrypt(&ct, id.Recipient())
	io.WriteString(w, "secret")
	w.Close()
	r, err := age.Decrypt(&ct, id)
	if err != nil {
		t.Fatal(err)
	}
	if got, _ := io.ReadAll(r); string(got) != "secret" {
		t.Fatalf("decrypted %q", got)
	}
	if _, err := Identity(seed[:62]); err == nil {
		t.Error("31-byte seed: want an error")
	}
}

func mustHex(s string) []byte {
	b := make([]byte, len(s)/2)
	for i := range b {
		var v byte
		for _, c := range s[2*i : 2*i+2] {
			v = v<<4 | byte(strings.IndexRune("0123456789abcdef", c))
		}
		b[i] = v
	}
	return b
}
