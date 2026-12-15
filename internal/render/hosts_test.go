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

// A client pair split over two fleet entries keeps numbering, each node gets
// its ranges from the map sorted, and the supernode default follows the
// number of validators the map gives a node.
func TestHostsNumberingAndRanges(t *testing.T) {
	d, _ := spec.LoadDefaults()
	tr := true
	n := &spec.Network{
		Bootnodes: spec.Bootnodes{Count: 1, Cloud: "digitalocean", Regions: []string{"ams3"}},
		Fleet: []spec.FleetEntry{
			{Clients: "lighthouse-geth", Count: 1, Cloud: "digitalocean", Arch: "amd64", Builder: true},
			{Clients: "lighthouse-geth", Count: 2, Cloud: "digitalocean", Arch: "amd64"},
			{Clients: "prysm-reth", Count: 1, Cloud: "hetzner", Arch: "amd64"},
			{Clients: "prysm-reth", Count: 1, Cloud: "hetzner", Arch: "amd64", Builder: true},
			{Clients: "lighthouse-geth", Count: 1, Cloud: "hetzner", Arch: "amd64", Supernode: &tr},
		},
		Validators: map[string][]string{
			"lighthouse-geth-1": {"300-400", "0-100"},
			"lighthouse-geth-2": {"100-130"},
			"lighthouse-geth-3": {"130-140"},
		},
	}
	type want struct {
		name, ranges string
		super        bool
	}
	wants := []want{
		{"bootnode-1", "", true},
		{"buildoor-lighthouse-geth-1", "", false},
		{"lighthouse-geth-1", "0-100,300-400", true},
		{"lighthouse-geth-2", "100-130", false},
		{"prysm-reth-1", "", false},
		{"buildoor-prysm-reth-1", "", false},
		{"lighthouse-geth-3", "130-140", true},
	}
	hosts := Hosts(n, d)
	if len(hosts) != len(wants) {
		t.Fatalf("got %d hosts, want %d", len(hosts), len(wants))
	}
	for i, w := range wants {
		h := hosts[i]
		if h.Name != w.name || h.Keyrange != w.ranges || h.Supernode != w.super {
			t.Errorf("host %d = %s %q super=%v, want %s %q super=%v",
				i, h.Name, h.Keyrange, h.Supernode, w.name, w.ranges, w.super)
		}
	}
	// Builders number their own names and take builder indexes in order.
	for i, b := range []int{1, 5} {
		if h := hosts[b]; !h.Builder || h.BuilderIndex == nil || *h.BuilderIndex != i || HostVars(h, InfraHost{})["builder_index"] != i {
			t.Errorf("%s: builder=%v index=%v, want builder index %d", h.Name, h.Builder, h.BuilderIndex, i)
		}
	}
}
