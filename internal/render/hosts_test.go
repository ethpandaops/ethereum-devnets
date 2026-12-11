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

// A client pair split over two fleet entries keeps numbering, and validator
// ranges run on across entries without gaps.
func TestHostsNumberingAndRanges(t *testing.T) {
	d, _ := spec.LoadDefaults()
	tr := true
	n := &spec.Network{
		Bootnodes: spec.Bootnodes{Count: 1, Cloud: "digitalocean", Regions: []string{"ams3"}},
		Fleet: []spec.FleetEntry{
			{Clients: "lighthouse-geth", Count: 2, Cloud: "digitalocean", Validators: 100, Arch: "amd64"},
			{Clients: "prysm-reth", Count: 1, Cloud: "hetzner", Arch: "amd64"},
			{Clients: "lighthouse-geth", Count: 1, Cloud: "hetzner", Validators: 200, Arch: "amd64", Supernode: &tr},
		},
	}
	type want struct {
		name       string
		start, end int
		super      bool
	}
	wants := []want{
		{"bootnode-1", 0, 0, true},
		{"lighthouse-geth-1", 0, 100, false},
		{"lighthouse-geth-2", 100, 200, false},
		{"prysm-reth-1", 0, 0, false},
		{"lighthouse-geth-3", 200, 400, true},
	}
	hosts := Hosts(n, d)
	if len(hosts) != len(wants) {
		t.Fatalf("got %d hosts, want %d", len(hosts), len(wants))
	}
	for i, w := range wants {
		h := hosts[i]
		if h.Name != w.name || h.ValidatorStart != w.start || h.ValidatorEnd != w.end || h.Supernode != w.super {
			t.Errorf("host %d = %s [%d,%d) super=%v, want %s [%d,%d) super=%v",
				i, h.Name, h.ValidatorStart, h.ValidatorEnd, h.Supernode, w.name, w.start, w.end, w.super)
		}
	}
}
