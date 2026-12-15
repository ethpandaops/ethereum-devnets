package sign

import (
	"crypto/mldsa"
	"encoding/json"
	"strings"
	"testing"
)

type doc struct {
	Revision string `json:"revision"`
}

func TestSealOpen(t *testing.T) {
	k, _ := mldsa.NewPrivateKey(mldsa.MLDSA65(), []byte(strings.Repeat("k", 32)))
	other, _ := mldsa.NewPrivateKey(mldsa.MLDSA65(), []byte(strings.Repeat("o", 32)))
	raw, err := Seal(k, "pointer", doc{Revision: "r1"})
	if err != nil {
		t.Fatal(err)
	}
	var got doc
	if err := Open(PublicKey(k), "pointer", raw, &got); err != nil || got.Revision != "r1" {
		t.Fatalf("valid envelope: %v %+v", err, got)
	}
	if err := Open(PublicKey(k), "manifest", raw, &got); err == nil {
		t.Error("a pointer opened as a manifest")
	}
	if err := Open(PublicKey(other), "pointer", raw, &got); err == nil {
		t.Error("opened with another key")
	}
	// Swap in a payload naming another revision, keeping the signature.
	var e Envelope
	json.Unmarshal(raw, &e)
	forged, _ := Seal(other, "pointer", doc{Revision: "r2"})
	var f Envelope
	json.Unmarshal(forged, &f)
	e.Payload = f.Payload
	tampered, _ := json.Marshal(e)
	if err := Open(PublicKey(k), "pointer", tampered, &got); err == nil {
		t.Error("opened a tampered payload")
	}
}
