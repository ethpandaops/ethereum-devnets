package main

import (
	"strings"
	"testing"
)

// infra.json carries each node's public key, never its seed, and an output
// from a newer module is refused instead of half-read.
func TestInfraFromOutputs(t *testing.T) {
	seed := "000102030405060708090a0b0c0d0e0f101112131415161718191a1b1c1d1e1f"
	out := `{"schema":{"value":1},"hosts":{"value":{"bootnode-1":{"ipv4":"203.0.113.1","ipv6":"2001:db8::1"}}},"age_seeds":{"sensitive":true,"value":{"bootnode-1":"` + seed + `"}}}`
	in, err := infraFromOutputs([]byte(out))
	if err != nil {
		t.Fatal(err)
	}
	h := in.Hosts["bootnode-1"]
	if h.IPv4 != "203.0.113.1" || !strings.HasPrefix(h.AgePublicKey, "age1pq1") {
		t.Errorf("got %+v", h)
	}
	if _, err := infraFromOutputs([]byte(strings.Replace(out, `"value":1}`, `"value":2}`, 1))); err == nil {
		t.Error("schema 2: want an error")
	}
}
