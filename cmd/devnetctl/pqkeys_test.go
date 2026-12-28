package main

import (
	"strings"
	"testing"

	"github.com/ethpandaops/ethereum-devnets/internal/pqkeys"
	"github.com/ethpandaops/ethereum-devnets/internal/spec"
)

// Two sets can share a mnemonic, chain ID and ranges and differ only in
// their leanVM release, which nothing but genesis.pq tells apart.
func TestCheckPQParams(t *testing.T) {
	set := &pqkeys.Set{LeanVM: "0.25", XMSSLeaves: "0:1023", VRFSlots: "0:4095"}
	for _, tc := range []struct {
		name string
		pq   *spec.PQ
		ok   bool
	}{
		{"same", &spec.PQ{LeanVM: "0.25", XMSSLeaves: "0:1023", VRFSlots: "0:4095"}, true},
		{"other release", &spec.PQ{LeanVM: "0.24", XMSSLeaves: "0:1023", VRFSlots: "0:4095"}, false},
		{"other leaves", &spec.PQ{LeanVM: "0.25", XMSSLeaves: "0:2047", VRFSlots: "0:4095"}, false},
		{"none", nil, false},
	} {
		err := checkPQParams(&spec.Network{Genesis: spec.Genesis{PQ: tc.pq}}, set)
		if (err == nil) != tc.ok {
			t.Errorf("%s: error %v, want ok %v", tc.name, err, tc.ok)
		}
		if err != nil && !strings.Contains(err.Error(), `leanvm: "0.25"`) {
			t.Errorf("%s: error %v doesn't name the set's release", tc.name, err)
		}
	}
}
