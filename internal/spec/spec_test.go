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
fleet:
  - { clients: lighthouse-geth, count: 2, cloud: hetzner }
validators:
  lighthouse-geth-1: [0-100, 200-250]
  lighthouse-geth-2: [100-200]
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
		{"duplicate across nodes", strings.Replace(valid, "[100-200]", "[100-201]", 1), "validators 200-201 are in both validators.lighthouse-geth-2 and validators.lighthouse-geth-1"},
		{"duplicate on one node", strings.Replace(valid, "[0-100, 200-250]", "[0-100, 50-60, 200-250]", 1), "validators 50-60 are in both validators.lighthouse-geth-1 and validators.lighthouse-geth-1"},
		{"duplicates on purpose", strings.Replace(valid, "[100-200]", "[100-201]", 1) + "allow_duplicate_validators: true\n", ""},
		{"external on a node", strings.Replace(valid, "200-250]", "200-250, 290-295]", 1), "290-295 are external in unassigned[1] (external, Lodestar team) and also on validators.lighthouse-geth-1"},
		{"external on a node on purpose", strings.Replace(valid, "200-250]", "200-250, 290-295]", 1) + "allow_duplicate_validators: true\n", ""},
		{"external without holder", strings.Replace(valid, ", holder: Lodestar team", "", 1), "does not match schema"},
		{"past genesis", strings.Replace(valid, "280-300", "280-310", 1), "280-310 is past genesis.validators (300)"},
		{"node not in fleet", strings.Replace(valid, "lighthouse-geth-2: [100-200]", "lighthouse-geth-3: [100-200]", 1), "validators.lighthouse-geth-3: no such node"},
		{"bad range", strings.Replace(valid, "[100-200]", "[200-100]", 1), `"200-100" is not a range`},
		{"unknown client", strings.Replace(valid, "lighthouse-geth", "lighthouse-gethx", 1), `"gethx" is not an execution client`},
		{"directory name", strings.Replace(valid, "pilot-devnet-0", "pilot-devnet-1", 1), `want "pilot-devnet-0"`},
		{"unknown field", valid + "extra: 1\n", "does not match schema"},
		{"name pattern", strings.Replace(valid, "pilot-devnet-0", "pilot-0", 1), "does not match schema"},
		{"unknown image", valid + "images: { gethh: x }\n", "images.gethh"},
		{"builder", strings.Replace(valid, "fleet:\n", "fleet:\n  - { clients: lighthouse-geth, count: 1, cloud: hetzner, builder: true }\n", 1), ""},
		{"builder with validators", strings.Replace(strings.Replace(valid, "fleet:\n", "fleet:\n  - { clients: lighthouse-geth, count: 1, cloud: hetzner, builder: true }\n", 1), "validators:\n", "validators:\n  buildoor-lighthouse-geth-1: [0-1]\n", 1), "validators.buildoor-lighthouse-geth-1: builder nodes hold no validators"},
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

// services-<name>-<tool> is the tool's ArgoCD app and Helm release name, so it
// must fit Helm's 53 characters: 9 + 29 + 15 fits, one more doesn't.
func TestArgoAppName(t *testing.T) {
	d, err := LoadDefaults()
	if err != nil {
		t.Fatal(err)
	}
	const network = `
genesis: { validators: 1 }
bootnodes: { count: 1, regions: [ams3] }
fleet:
  - { clients: lighthouse-geth, count: 1, cloud: hetzner }
validators:
  lighthouse-geth-1: [0-1]
tooling: [authenticatoor]
`
	for name, wantErr := range map[string]bool{
		"abcdefghijklmnopqrs-devnet-01":  false,
		"abcdefghijklmnopqrst-devnet-01": true,
	} {
		_, err := Load("x/network.yaml", []byte("name: "+name+network), d)
		if got := err != nil && strings.Contains(err.Error(), "over Helm's 53"); got != wantErr {
			t.Errorf("%s: error %v, want app name error %v", name, err, wantErr)
		}
	}
}
