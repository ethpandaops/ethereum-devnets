package main

import (
	"strings"
	"testing"

	"github.com/ethpandaops/ethereum-devnets/internal/spec"
)

func parseSpec(t *testing.T, src string) *spec.Network {
	t.Helper()
	n, err := spec.Parse("network.yaml", []byte(src))
	if err != nil {
		t.Fatal(err)
	}
	return n
}

// A range that leaves one node for another in the same merge can be signed
// on both; going through unassigned can't. A changed region replaces the
// server, and genesis can't change once launched.
func TestDiffNetwork(t *testing.T) {
	d, err := spec.LoadDefaults()
	if err != nil {
		t.Fatal(err)
	}
	base := parseSpec(t, `name: pilot-devnet-9
genesis: { validators: 300, forks: { electra: 0, gloas: 1 } }
bootnodes: { count: 1, regions: [ams3] }
nodes:
  lighthouse-geth-1: { cloud: digitalocean, regions: [ams3], validators: [0-100] }
  teku-besu-1: { cloud: digitalocean, regions: [ams3], validators: [100-200] }
  prysm-geth-1: { cloud: digitalocean, regions: [ams3], validators: [200-300] }
unassigned: []
`)
	head := parseSpec(t, `name: pilot-devnet-9
genesis: { validators: 300, forks: { electra: 0, gloas: 2 } }
bootnodes: { count: 1, regions: [ams3] }
nodes:
  lighthouse-geth-1: { cloud: digitalocean, regions: [ams3], validators: [0-40] }
  teku-besu-1: { cloud: digitalocean, regions: [fra1], validators: [100-200, 60-100] }
  prysm-geth-1: { cloud: digitalocean, regions: [ams3], validators: [200-250] }
unassigned:
  - { range: 40-60, reason: offline }
  - { range: 250-300, reason: offline }
`)
	nd := diffNetwork(base, head, d, d, true)
	problems := strings.Join(nd.problems, "\n")
	lines := strings.Join(nd.lines, "\n")

	if !strings.Contains(problems, "Moves validators 60-100 from lighthouse-geth-1 to teku-besu-1") {
		t.Errorf("direct move not reported:\n%s", problems)
	}
	if strings.Contains(problems, "40-") || strings.Contains(problems, "250-") || strings.Count(problems, "Moves validators") != 1 {
		t.Errorf("ranges dropped into unassigned reported as moves:\n%s", problems)
	}
	if !strings.Contains(problems, "Changes `genesis:` after launch") {
		t.Errorf("genesis change not reported:\n%s", problems)
	}
	if !strings.Contains(lines, "**Replaces** 1, losing their disks: teku-besu-1 (digitalocean ams3") {
		t.Errorf("replaced server not reported:\n%s", lines)
	}

	// Before launch, genesis may still change.
	if nd := diffNetwork(base, head, d, d, false); strings.Contains(strings.Join(nd.problems, "\n"), "genesis") {
		t.Errorf("genesis change before launch reported: %v", nd.problems)
	}
}
