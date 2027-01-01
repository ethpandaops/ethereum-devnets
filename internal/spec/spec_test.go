package spec

import (
	"strings"
	"testing"
)

func TestLoad(t *testing.T) {
	d, err := LoadDefaults()
	if err != nil {
		t.Fatal(err)
	}
	const path = "networks/pilot/devnet-0/network.yaml"
	const valid = `
name: pilot-devnet-0
genesis: { validators: 300 }
bootnodes: { count: 1, regions: [ams3] }
node_defaults: { cloud: hetzner }
nodes:
  lighthouse-geth-1: { validators: [0-100, 200-250] }
  lighthouse-geth-2: { validators: [100-200] }
unassigned:
  - { range: 250-280, reason: offline }
  - { range: 280-300, reason: external, holder: Lodestar team }
`
	for _, tc := range []struct {
		name, yaml, wantErr string
	}{
		{"valid", valid, ""},
		{"gap at the end", strings.Replace(valid, "validators: 300", "validators: 301", 1), "validators 300-301 are on no node"},
		{"gap in the middle", strings.Replace(valid, "[100-200]", "[100-190]", 1), "validators 190-200 are on no node"},
		{"duplicate across nodes", strings.Replace(valid, "[100-200]", "[100-201]", 1), "validators 200-201 are in both nodes.lighthouse-geth-2 and nodes.lighthouse-geth-1"},
		{"duplicate on one node", strings.Replace(valid, "[0-100, 200-250]", "[0-100, 50-60, 200-250]", 1), "validators 50-60 are in both nodes.lighthouse-geth-1 and nodes.lighthouse-geth-1"},
		{"duplicates on purpose", strings.Replace(valid, "[100-200]", "[100-201]", 1) + "allow_duplicate_validators: true\n", ""},
		{"external on a node", strings.Replace(valid, "200-250]", "200-250, 290-295]", 1), "290-295 are external in unassigned[1] (external, Lodestar team) and also on nodes.lighthouse-geth-1"},
		{"external on a node on purpose", strings.Replace(valid, "200-250]", "200-250, 290-295]", 1) + "allow_duplicate_validators: true\n", ""},
		{"external without holder", strings.Replace(valid, ", holder: Lodestar team", "", 1), "does not match schema"},
		{"past genesis", strings.Replace(valid, "280-300", "280-310", 1), "280-310 is past genesis.validators (300)"},
		{"bad range", strings.Replace(valid, "[100-200]", "[200-100]", 1), `"200-100" is not a range`},
		{"credentials", withGenesis(valid, "credentials_0x00: [200-300], credentials_0x01: [100-200, 0-50]"), ""},
		{"credentials past genesis", withGenesis(valid, "credentials_0x01: [290-301]"), "credentials_0x01: 290-301 is past genesis.validators (300)"},
		{"credentials overlap", withGenesis(valid, "credentials_0x00: [49-60], credentials_0x01: [0-50]"), "credentials_0x00: 49-60 overlaps another range"},
		{"credentials bad range", withGenesis(valid, "credentials_0x00: [50-50]"), `"50-50" is not a range`},
		{"credentials with tiers", withGenesis(valid, `credentials_0x01: [0-50], balance_tiers: "32-64"`), "can't be combined with genesis.balance_tiers"},
		{"unknown client", strings.Replace(valid, "lighthouse-geth-2", "lighthouse-gethx-2", 1), `"gethx" is not an execution client`},
		{"unknown region", strings.Replace(valid, "{ validators: [100-200] }", "{ validators: [100-200], regions: [ams3] }", 1), "nodes.lighthouse-geth-2: hetzner has no region ams3"},
		{"unknown bootnode region", strings.Replace(valid, "regions: [ams3] }", "regions: [fsn1] }", 1), "bootnodes: digitalocean has no region fsn1"},
		// fsn1 is Hetzner's, so a DigitalOcean node must not inherit it.
		{"defaults stay on their cloud", strings.Replace(strings.Replace(valid, "{ cloud: hetzner }", "{ cloud: hetzner, regions: [fsn1], size: cpx42 }", 1), "{ validators: [100-200] }", "{ cloud: digitalocean, validators: [100-200] }", 1), ""},
		{"defaults without a cloud", strings.Replace(strings.Replace(valid, "{ cloud: hetzner }", "{ regions: [fsn1] }", 1), "nodes:\n", "nodes:\n  teku-besu-1: { cloud: hetzner }\n", 1), "set node_defaults.cloud"},
		{"no cloud", strings.Replace(valid, "node_defaults: { cloud: hetzner }\n", "", 1), "nodes.lighthouse-geth-1: no cloud"},
		{"directory name", strings.Replace(valid, "pilot-devnet-0", "pilot-devnet-1", 1), `want "pilot-devnet-0"`},
		{"unknown field", valid + "extra: 1\n", "does not match schema"},
		{"name pattern", strings.Replace(valid, "pilot-devnet-0", "pilot-0", 1), "does not match schema"},
		{"unknown image", valid + "images: { gethh: x }\n", "images.gethh"},
		{"builder", withBuilder(valid, "buildoor-lighthouse-geth-1: { builder_index: 0 }"), ""},
		{"builder without index", withBuilder(valid, "buildoor-lighthouse-geth-1: {}"), "builders need a builder_index"},
		{"builder index twice", withBuilder(valid, "buildoor-lighthouse-geth-1: { builder_index: 0 }\n  buildoor-prysm-reth-1: { builder_index: 0 }"), "builder_index 0 is also buildoor-lighthouse-geth-1's"},
		{"index on a non-builder", strings.Replace(valid, "{ validators: [100-200] }", "{ validators: [100-200], builder_index: 0 }", 1), "only buildoor-* nodes take a builder_index"},
		{"builder with validators", withBuilder(valid, "buildoor-lighthouse-geth-1: { builder_index: 0, validators: [0-1] }"), "nodes.buildoor-lighthouse-geth-1: builder nodes hold no validators"},
		{"bad node name", withBuilder(valid, "lighthouse: {}"), "does not match schema"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := Load(path, []byte(tc.yaml), d)
			switch {
			case tc.wantErr == "" && err != nil:
				t.Fatalf("unexpected error: %v", err)
			case tc.wantErr != "" && (err == nil || !strings.Contains(err.Error(), tc.wantErr)):
				t.Fatalf("error %v, want one containing %q", err, tc.wantErr)
			}
		})
	}
}

func withGenesis(valid, fields string) string {
	return strings.Replace(valid, "validators: 300", "validators: 300, "+fields, 1)
}

func withBuilder(valid, line string) string {
	return strings.Replace(valid, "nodes:\n", "nodes:\n  "+line+"\n", 1)
}

// general-<name>-<tool> is the tool's ArgoCD app and Helm release name, so it
// must fit Helm's 53 characters: 8 + 30 + 15 fits, one more doesn't.
func TestArgoAppName(t *testing.T) {
	d, err := LoadDefaults()
	if err != nil {
		t.Fatal(err)
	}
	const network = `
genesis: { validators: 1 }
bootnodes: { count: 1, regions: [ams3] }
nodes:
  lighthouse-geth-1: { cloud: hetzner, validators: [0-1] }
tooling: [authenticatoor]
`
	for name, wantErr := range map[string]bool{
		"abcdefghijklmnopqrst-devnet-01":  false,
		"abcdefghijklmnopqrstu-devnet-01": true,
	} {
		_, err := Load("x/network.yaml", []byte("name: "+name+network), d)
		if got := err != nil && strings.Contains(err.Error(), "over Helm's 53"); got != wantErr {
			t.Errorf("%s: error %v, want app name error %v", name, err, wantErr)
		}
	}
}

// A key set's keys match only its chain ID and only from genesis on, and
// only some clients load them.
func TestPQKeys(t *testing.T) {
	d, err := LoadDefaults()
	if err != nil {
		t.Fatal(err)
	}
	const valid = `
name: pilot-devnet-0
genesis:
  validators: 100
  forks: { electra: 0, pq: 0 }
  chain_id: 708091751
  pq_keys: orb-708091751/a7e8b3b74ee07fec-708091751-validator
  pq: { leanvm: "0.24", xmss_leaves: "0:1048575", vrf_slots: "0:1048575" }
bootnodes: { count: 1, regions: [ams3] }
node_defaults: { cloud: hetzner }
nodes:
  lighthouse-geth-1: { validators: [0-50] }
  prysm-geth-1: { validators: [50-100] }
`
	for _, tc := range []struct{ name, yaml, wantErr string }{
		{"valid", valid, ""},
		{"other chain", strings.Replace(valid, "chain_id: 708091751", "chain_id: 708091750", 1), "the key set is for chain 708091751"},
		{"no chain", strings.Replace(valid, "  chain_id: 708091751\n", "", 1), "set genesis.chain_id: 708091751"},
		{"pq later", strings.Replace(valid, "pq: 0", "pq: 1", 1), "forks.pq: 0"},
		{"no pq fork", strings.Replace(valid, ", pq: 0", "", 1), "fork must be at genesis"},
		{"izar", strings.Replace(valid, "pq: 0", "izar: 0", 1), ""},
		{"izar later", strings.Replace(valid, "pq: 0", "izar: 1", 1), "forks.izar: 0"},
		{"later izar without a key set", strings.Replace(strings.Replace(valid, "pq: 0", "izar: 1", 1), "  pq_keys: orb-708091751/a7e8b3b74ee07fec-708091751-validator\n", "", 1), "forks.izar: 0"},
		{"izar without a key set", strings.Replace(strings.Replace(valid, "pq: 0", "izar: 0", 1), "  pq_keys: orb-708091751/a7e8b3b74ee07fec-708091751-validator\n", "", 1), "needs a key set"},
		{"izar and pq", strings.Replace(valid, "pq: 0", "pq: 0, izar: 0", 1), "set only one of them"},
		{"no leanVM release", strings.Replace(valid, `leanvm: "0.24", `, "", 1), "does not match schema"},
		{"leanVM release as a number", strings.Replace(valid, `"0.24"`, "0.24", 1), "does not match schema"},
		{"blob retention", strings.Replace(valid, "  validators: 100\n", "  validators: 100\n  blob_retention_epochs: 4096\n", 1), ""},
		{"no blob retention", strings.Replace(valid, "  validators: 100\n", "  validators: 100\n  blob_retention_epochs: 0\n", 1), "does not match schema"},
		{"grandine", strings.Replace(valid, "prysm-geth-1", "grandine-geth-1", 1), ""},
		{"builder", withBuilder(valid, "buildoor-lighthouse-geth-1: { builder_index: 0 }"), "builders have no post-quantum keys"},
		{"bad name", strings.Replace(valid, "-708091751-validator", "-708091751-builder", 1), "does not match schema"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := Load("networks/pilot/devnet-0/network.yaml", []byte(tc.yaml), d)
			switch {
			case tc.wantErr == "" && err != nil:
				t.Fatalf("unexpected error: %v", err)
			case tc.wantErr != "" && (err == nil || !strings.Contains(err.Error(), tc.wantErr)):
				t.Fatalf("error %v, want one containing %q", err, tc.wantErr)
			}
		})
	}

	// Every consensus client loads them now, so drop one to check that a
	// client added later is refused until its group_vars wire them up.
	defer func(c []string) { PQClients = c }(PQClients)
	PQClients = []string{"lighthouse"}
	if _, err := Load("networks/pilot/devnet-0/network.yaml", []byte(valid), d); err == nil || !strings.Contains(err.Error(), "nodes.prysm-geth-1: prysm isn't set up") {
		t.Fatalf("error %v, want prysm refused", err)
	}
}

// A BLS key set is named by its mnemonic's fingerprint, and a network on PQ
// keys has no BLS keys to take from one.
func TestBLSKeys(t *testing.T) {
	d, err := LoadDefaults()
	if err != nil {
		t.Fatal(err)
	}
	const valid = `
name: pilot-devnet-0
genesis:
  validators: 100
  forks: { electra: 0 }
  bls_keys: glamsterdam/a7e8b3b74ee07fec
bootnodes: { count: 1, regions: [ams3] }
node_defaults: { cloud: hetzner }
nodes:
  lighthouse-geth-1: { validators: [0-100] }
`
	for _, tc := range []struct{ name, yaml, wantErr string }{
		{"valid", valid, ""},
		{"no fingerprint", strings.Replace(valid, "/a7e8b3b74ee07fec", "/main", 1), "does not match schema"},
		{"with pq_keys", strings.Replace(valid, "  bls_keys:", "  pq_keys: orb-708091751/a7e8b3b74ee07fec-708091751-validator\n  bls_keys:", 1), "a network on pq_keys has no BLS keys"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := Load("networks/pilot/devnet-0/network.yaml", []byte(tc.yaml), d)
			switch {
			case tc.wantErr == "" && err != nil:
				t.Fatalf("unexpected error: %v", err)
			case tc.wantErr != "" && (err == nil || !strings.Contains(err.Error(), tc.wantErr)):
				t.Fatalf("error %v, want one containing %q", err, tc.wantErr)
			}
		})
	}
}
