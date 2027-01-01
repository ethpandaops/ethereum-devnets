package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ethpandaops/ethereum-devnets/internal/spec"
)

// An unset or passed target gives a negative -delay, and genesis can't change
// after launch, so runGenesis must refuse it before it generates anything.
func TestGenesisTooSoon(t *testing.T) {
	const refused = "in the past or too soon"
	for _, tc := range []struct {
		name    string
		delay   time.Duration
		exists  bool
		refused bool
	}{
		{"past", -time.Hour, false, true},
		{"just under the minimum", 30*time.Minute - time.Second, false, true},
		{"minimum", 30 * time.Minute, false, false},
		{"genesis exists, so its time is set", -time.Hour, true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			netDir := t.TempDir()
			dir := filepath.Join(netDir, "config")
			if tc.exists {
				if err := os.MkdirAll(filepath.Join(dir, "network-config"), 0o755); err != nil {
					t.Fatal(err)
				}
			}
			// Without secrets.sops.yaml, an accepted delay fails later.
			err := runGenesis(&spec.Network{}, &spec.Defaults{}, filepath.Join(netDir, "network.yaml"), dir, tc.delay)
			if err == nil {
				t.Fatal("no error")
			}
			if got := strings.Contains(err.Error(), refused); got != tc.refused {
				t.Errorf("refused = %v, want %v: %v", got, tc.refused, err)
			}
		})
	}
}
