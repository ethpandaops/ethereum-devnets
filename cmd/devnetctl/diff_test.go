package main

import (
	"os"
	"os/exec"
	"path/filepath"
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

func TestSavedGenesis(t *testing.T) {
	t.Chdir(t.TempDir())
	const path = "networks/pilot/devnet-9/network.yaml"
	const dir = "networks/pilot/devnet-9/config/network-config"
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	const network = `name: pilot-devnet-9
genesis: { validators: 64, forks: { gloas: 0, heze: 10 } }
bootnodes: { count: 1, regions: [ams3] }
nodes:
  lighthouse-geth-1: { cloud: digitalocean, validators: [0-64] }
`
	const config = `ALTAIR_FORK_EPOCH: 0
BELLATRIX_FORK_EPOCH: 0
CAPELLA_FORK_EPOCH: 0
DENEB_FORK_EPOCH: 0
ELECTRA_FORK_EPOCH: 0
FULU_FORK_EPOCH: 0
GLOAS_FORK_EPOCH: 0
HEZE_FORK_EPOCH: 20
MIN_EPOCHS_FOR_BLOB_SIDECARS_REQUESTS: 256
MIN_EPOCHS_FOR_DATA_COLUMN_SIDECARS_REQUESTS: 256
`
	if err := os.WriteFile(path, []byte(network), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(dir+"/config.yaml", []byte(config), 0o644); err != nil {
		t.Fatal(err)
	}
	d, err := spec.LoadDefaults()
	if err != nil {
		t.Fatal(err)
	}
	for _, cmd := range []string{"validate", "up", "genesis"} {
		err := run(cmd, path, d, 0, "", bundleOpts{})
		if err == nil || !strings.Contains(err.Error(), "HEZE_FORK_EPOCH: 20, but network.yaml needs 10") {
			t.Errorf("%s: expected stale genesis error, got %v", cmd, err)
		}
	}
	if got, err := os.ReadFile(dir + "/config.yaml"); err != nil || string(got) != config {
		t.Fatal("saved genesis was not preserved")
	}
}

// A launched network may change only its blob retention in config.yaml;
// anything else in network-config still counts as regenerating genesis.
func TestRetentionOnly(t *testing.T) {
	t.Chdir(t.TempDir())
	git := func(args ...string) {
		if out, err := exec.Command("git", append([]string{"-c", "user.name=t", "-c", "user.email=t@t", "-c", "commit.gpgsign=false"}, args...)...).CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	const dir, cfg = "networks/x/devnet-0", "networks/x/devnet-0/config/network-config/config.yaml"
	base := "FULU_FORK_EPOCH: 0\nMIN_EPOCHS_FOR_BLOB_SIDECARS_REQUESTS: 4096\nMIN_EPOCHS_FOR_DATA_COLUMN_SIDECARS_REQUESTS: 4096\n"
	if err := os.MkdirAll(filepath.Dir(cfg), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(cfg, []byte(base), 0o644); err != nil {
		t.Fatal(err)
	}
	git("init", "-q")
	git("add", ".")
	git("commit", "-qm", "base")
	files := []string{"config/network-config/config.yaml"}
	for _, tc := range []struct {
		name, cfg string
		files     []string
		ok        bool
	}{
		{"retention only", strings.ReplaceAll(base, "4096", "256"), files, true},
		{"fork epoch too", strings.ReplaceAll(strings.Replace(base, "EPOCH: 0", "EPOCH: 1", 1), "4096", "256"), files, false},
		{"another file", strings.ReplaceAll(base, "4096", "256"), append(files, "config/network-config/genesis.ssz"), false},
		{"nothing changed", base, files, false},
	} {
		if err := os.WriteFile(cfg, []byte(tc.cfg), 0o644); err != nil {
			t.Fatal(err)
		}
		if changes, ok := retentionOnly(dir, "HEAD", tc.files); ok != tc.ok {
			t.Errorf("%s: ok=%v changes=%v, want ok=%v", tc.name, ok, changes, tc.ok)
		}
	}
}
