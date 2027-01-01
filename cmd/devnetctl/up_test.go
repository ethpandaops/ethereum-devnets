package main

import (
	"slices"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

// A replaced server is destroyed, so up must ask for the network name.
func TestPlanSummary(t *testing.T) {
	create, update, destroy, err := planSummary([]byte(`{"resource_changes": [
		{"address": "a.new", "change": {"actions": ["create"]}},
		{"address": "a.same", "change": {"actions": ["no-op"]}},
		{"address": "a.dns", "change": {"actions": ["update"]}},
		{"address": "a.replaced", "change": {"actions": ["create", "delete"]}},
		{"address": "a.gone", "change": {"actions": ["delete"]}}]}`))
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(create, []string{"a.new"}) || !slices.Equal(update, []string{"a.dns"}) || !slices.Equal(destroy, []string{"a.replaced", "a.gone"}) {
		t.Errorf("create %v, update %v, destroy %v", create, update, destroy)
	}
}

func TestNewSpec(t *testing.T) {
	const src = `# The pilot.
name: pilot-devnet-0
genesis:
  validators: 1000
  forks: { electra: 0, fulu: 0, gloas: 1 }
  bls_keys: glamsterdam/a7e8b3b74ee07fec
nodes:
  lighthouse-geth-1: { cloud: hetzner, validators: [0-1000] }
  lighthouse-geth-2: { cloud: hetzner }
unassigned: []
`
	for _, drop := range []bool{false, true} {
		raw, err := newSpec([]byte(src), "bogota-devnet-4", "pilot-devnet-0", 300, map[string]int{"gloas": 2, "fulu": 0}, drop)
		if err != nil {
			t.Fatal(err)
		}
		var got struct {
			Name    string
			Genesis struct {
				Validators int
				Forks      map[string]int
			}
			Nodes map[string]struct{ Validators []string }
		}
		if err := yaml.Unmarshal(raw, &got); err != nil {
			t.Fatal(err)
		}
		if got.Name != "bogota-devnet-4" || got.Genesis.Validators != 300 || len(got.Genesis.Forks) != 2 || got.Genesis.Forks["gloas"] != 2 || len(got.Nodes) != 2 {
			t.Errorf("drop=%v: got %+v", drop, got)
		}
		if (got.Nodes["lighthouse-geth-1"].Validators == nil) != drop {
			t.Errorf("drop=%v: lighthouse-geth-1 validators %v", drop, got.Nodes["lighthouse-geth-1"].Validators)
		}
		if strings.Contains(string(raw), "bls_keys") {
			t.Errorf("drop=%v: kept the source's key set, which the new mnemonic can't use", drop)
		}
		if strings.Contains(string(raw), "The pilot") {
			t.Errorf("drop=%v: kept the source's opening comment", drop)
		}
	}
}
