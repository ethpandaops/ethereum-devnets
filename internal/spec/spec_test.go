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
  - { clients: lighthouse-geth, count: 2, cloud: hetzner, validators: 150 }
`
	for _, tc := range []struct {
		name, yaml, wantErr string
	}{
		{"valid", valid, ""},
		{"validator total", strings.Replace(valid, "validators: 300", "validators: 301", 1), "assigns 300 validators but genesis.validators is 301"},
		{"unknown client", strings.Replace(valid, "lighthouse-geth", "lighthouse-gethx", 1), `"gethx" is not an execution client`},
		{"directory name", strings.Replace(valid, "pilot-devnet-0", "pilot-devnet-1", 1), `want "pilot-devnet-0"`},
		{"unknown field", valid + "extra: 1\n", "does not match schema"},
		{"name pattern", strings.Replace(valid, "pilot-devnet-0", "pilot-0", 1), "does not match schema"},
		{"unknown image", valid + "images: { gethh: x }\n", "images.gethh"},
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
