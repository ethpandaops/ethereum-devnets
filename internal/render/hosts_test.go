package render

import (
	"testing"

	"github.com/ethpandaops/ethereum-devnets/internal/spec"
)

// Placements Terraform chose for glamsterdam-devnet-8 (its inventory.ini),
// with the DigitalOcean region list from defaults/clouds.yaml.
func TestPickRegionMatchesTerraform(t *testing.T) {
	d, err := spec.LoadDefaults()
	if err != nil {
		t.Fatal(err)
	}
	for name, want := range map[string]string{
		"lighthouse-besu-1":   "nyc3",
		"lighthouse-besu-2":   "sgp1",
		"lighthouse-erigon-1": "sfo3",
		"lighthouse-erigon-2": "sgp1",
		"lighthouse-ethrex-1": "fra1",
		"lighthouse-ethrex-2": "tor1",
	} {
		if got := pickRegion(name, d.Regions["digitalocean"]); got != want {
			t.Errorf("%s: region %s, want %s", name, got, want)
		}
	}
}

// Hosts come in group and number order, lighthouse-geth-10 after -9, each
// with its ranges sorted, the supernode default from its validator count,
// and its builder index as written.
func TestHosts(t *testing.T) {
	d, _ := spec.LoadDefaults()
	tr := true
	zero, three := 0, 3
	n := &spec.Network{
		Bootnodes: spec.Bootnodes{Count: 1, Cloud: "digitalocean", Regions: []string{"ams3"}},
		Nodes: map[string]spec.Node{
			"lighthouse-geth-10":         {Cloud: "hetzner", Arch: "amd64", Supernode: &tr, Validators: []string{"130-140"}},
			"lighthouse-geth-9":          {Cloud: "digitalocean", Arch: "amd64", Validators: []string{"300-400", "0-100"}},
			"lighthouse-geth-2":          {Cloud: "digitalocean", Arch: "amd64", Validators: []string{"100-130"}},
			"buildoor-prysm-reth-1":      {Cloud: "hetzner", Arch: "amd64", BuilderIndex: &three},
			"buildoor-lighthouse-geth-4": {Cloud: "digitalocean", Arch: "amd64", BuilderIndex: &zero},
			"prysm-reth-1":               {Cloud: "hetzner", Arch: "arm64"},
		},
	}
	type want struct {
		name, group, ranges string
		super               bool
		builderIndex        int
	}
	wants := []want{
		{"bootnode-1", "bootnode", "", true, -1},
		{"buildoor-lighthouse-geth-4", "buildoor-lighthouse-geth", "", false, 0},
		{"buildoor-prysm-reth-1", "buildoor-prysm-reth", "", false, 3},
		{"lighthouse-geth-2", "lighthouse-geth", "100-130", false, -1},
		{"lighthouse-geth-9", "lighthouse-geth", "0-100,300-400", true, -1},
		{"lighthouse-geth-10", "lighthouse-geth", "130-140", true, -1},
		{"prysm-reth-1", "prysm-reth", "", false, -1},
	}
	hosts := Hosts(n, d)
	if len(hosts) != len(wants) {
		t.Fatalf("got %d hosts, want %d", len(hosts), len(wants))
	}
	for i, w := range wants {
		h := hosts[i]
		if h.Name != w.name || h.Group != w.group || h.Keyrange != w.ranges || h.Supernode != w.super {
			t.Errorf("host %d = %s %s %q super=%v, want %s %s %q super=%v",
				i, h.Name, h.Group, h.Keyrange, h.Supernode, w.name, w.group, w.ranges, w.super)
		}
		got, ok := HostVars(h, InfraHost{})["builder_index"]
		if (w.builderIndex >= 0) != (ok && h.Builder) || ok && got != w.builderIndex {
			t.Errorf("%s: builder=%v builder_index=%v, want %d", h.Name, h.Builder, got, w.builderIndex)
		}
	}
}

// silver's image has no validator client: a silver node with validators must
// run Lighthouse's, never ask the silver role for its own.
func TestSilverValidators(t *testing.T) {
	for _, tc := range []struct {
		cl                 string
		validators         bool
		clVC, lighthouseVC any
	}{
		{"silver", true, false, true},
		{"silver", false, false, false},
		{"lighthouse", true, true, nil},
	} {
		h := Host{Name: tc.cl + "-geth-1", CL: tc.cl}
		if tc.validators {
			h.Validators, h.Keyrange = []spec.Range{{Start: 0, End: 10}}, "0-10"
		}
		v := HostVars(h, InfraHost{})
		if v["ethereum_node_cl_validator_enabled"] != tc.clVC || v["lighthouse_validator_enabled"] != tc.lighthouseVC {
			t.Errorf("%s validators=%v: cl vc=%v lighthouse vc=%v, want %v %v", tc.cl, tc.validators,
				v["ethereum_node_cl_validator_enabled"], v["lighthouse_validator_enabled"], tc.clVC, tc.lighthouseVC)
		}
		if _, ok := v["validator_keys_expected_range"]; ok != tc.validators || v["devnet_validators_enabled"] != tc.validators {
			t.Errorf("%s validators=%v: validator_keys_expected_range set=%v, devnet_validators_enabled=%v",
				tc.cl, tc.validators, ok, v["devnet_validators_enabled"])
		}
	}
}
