package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ethpandaops/ethereum-devnets/internal/spec"
)

// add numbers past every name still in network.yaml or infra.json, keeps
// the group together and gives builders the next builder_index; remove
// keeps every other name and refuses a node with validators.
func TestNodesAddRemove(t *testing.T) {
	d, err := spec.LoadDefaults()
	if err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(t.TempDir(), "networks", "pilot", "devnet-9")
	os.MkdirAll(filepath.Join(dir, "config"), 0o755)
	path := filepath.Join(dir, "network.yaml")
	os.WriteFile(path, []byte(`name: pilot-devnet-9
genesis: { validators: 10 }
bootnodes: { count: 1, regions: [ams3] }
node_defaults: { cloud: hetzner }
nodes:
  lighthouse-geth-1: { validators: [0-10] }
  # Its comment goes with it.
  teku-besu-1: {}
  buildoor-teku-besu-1: { builder_index: 4 }
`), 0o644)
	os.WriteFile(filepath.Join(dir, "config", "infra.json"), []byte(`{"hosts": {"lighthouse-geth-3": {"ipv4": "1.2.3.4"}}}`), 0o644)

	if err := addNodes(path, "lighthouse-geth", 2, "digitalocean", false, d); err != nil {
		t.Fatal(err)
	}
	if err := addNodes(path, "teku-besu", 1, "", true, d); err != nil {
		t.Fatal(err)
	}
	if err := removeNodes(path, []string{"teku-besu-1"}, d); err != nil {
		t.Fatal(err)
	}
	if err := removeNodes(path, []string{"lighthouse-geth-1"}, d); err == nil || !strings.Contains(err.Error(), "holds validators 0-10") {
		t.Errorf("removing a node with validators: %v", err)
	}
	raw, _ := os.ReadFile(path)
	want := `nodes:
  lighthouse-geth-1: {validators: [0-10]}
  lighthouse-geth-4: {cloud: digitalocean}
  lighthouse-geth-5: {cloud: digitalocean}
  buildoor-teku-besu-1: {builder_index: 4}
  buildoor-teku-besu-2: {builder_index: 5}
`
	if !strings.HasSuffix(string(raw), want) {
		t.Errorf("network.yaml:\n%s\nwant it to end with:\n%s", raw, want)
	}
}
