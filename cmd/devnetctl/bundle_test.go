package main

import (
	"slices"
	"testing"
)

// Vector masks exactly these values in a node's logs: each line of a nested
// or multi-line secret, and nothing short enough to mask ordinary text.
func TestRedactValues(t *testing.T) {
	got := redactValues(map[string]any{
		"secret_a":        map[string]any{"user": "devnet", "password": "0123456789abcdef0123"},                              // gitleaks:allow (fake fixture)
		"host_key":        "-----BEGIN PRIVATE KEY-----\nMC4CAQAwBQYDK2VwBCIEIAbcdefghijklmnop\n-----END PRIVATE KEY-----\n", // gitleaks:allow (fake fixture)
		"list":            []any{"listed-secret-value-1"},
		"control":         "has\ta-tab-in-it-somewhere",
		"same":            "0123456789abcdef0123",
		"devnet_canary":   leakCanary("pilot-devnet-0"),
		"short_but_whole": "15-chars-long!!",
	})
	want := []any{
		"-----BEGIN PRIVATE KEY-----", // gitleaks:allow
		"-----END PRIVATE KEY-----",   // gitleaks:allow
		"0123456789abcdef0123",
		"MC4CAQAwBQYDK2VwBCIEIAbcdefghijklmnop", // gitleaks:allow
		leakCanary("pilot-devnet-0"),
		"listed-secret-value-1",
	}
	if !slices.Equal(got, want) {
		t.Errorf("got %q\nwant %q", got, want)
	}
}
