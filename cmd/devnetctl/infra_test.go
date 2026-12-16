package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// infra.json carries each node's public key, never its seed, and an output
// from a newer module is refused instead of half-read.
func TestInfraFromOutputs(t *testing.T) {
	seed := "000102030405060708090a0b0c0d0e0f101112131415161718191a1b1c1d1e1f"
	out := `{"schema":{"value":1},"hosts":{"value":{"bootnode-1":{"ipv4":"203.0.113.1","ipv6":"2001:db8::1"}}},"age_seeds":{"sensitive":true,"value":{"bootnode-1":"` + seed + `"}}}`
	in, err := infraFromOutputs([]byte(out))
	if err != nil {
		t.Fatal(err)
	}
	h := in.Hosts["bootnode-1"]
	if h.IPv4 != "203.0.113.1" || !strings.HasPrefix(h.AgePublicKey, "age1pq1") {
		t.Errorf("got %+v", h)
	}
	if _, err := infraFromOutputs([]byte(strings.Replace(out, `"value":1}`, `"value":2}`, 1))); err == nil {
		t.Error("schema 2: want an error")
	}
}

// Prompted values saved to the env file come back on the next run, the file
// stays owner-only, and a file others can read is refused.
func TestEnvFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "conf", "admin.env")
	names := []string{"HCLOUD_TOKEN", "DIGITALOCEAN_TOKEN", "CLOUDFLARE_API_TOKEN"}
	if err := saveEnvFile(path, map[string]string{"HCLOUD_TOKEN": "h=1", "DIGITALOCEAN_TOKEN": "d"}); err != nil {
		t.Fatal(err)
	}
	if err := saveEnvFile(path, map[string]string{"CLOUDFLARE_API_TOKEN": "c"}); err != nil {
		t.Fatal(err)
	}
	got, err := readEnvFile(path, names)
	if err != nil {
		t.Fatal(err)
	}
	if got["HCLOUD_TOKEN"] != "h=1" || got["DIGITALOCEAN_TOKEN"] != "d" || got["CLOUDFLARE_API_TOKEN"] != "c" {
		t.Errorf("got %v", got)
	}
	if st, _ := os.Stat(path); st.Mode().Perm() != 0o600 {
		t.Errorf("mode %o, want 600", st.Mode().Perm())
	}
	os.Chmod(path, 0o644)
	if _, err := readEnvFile(path, names); err == nil {
		t.Error("mode 644: want an error")
	}
	os.WriteFile(path, []byte("HCLOUD_TOKN=x\n"), 0o600)
	if _, err := readEnvFile(path, names); err == nil {
		t.Error("misspelled name: want an error")
	}
}
