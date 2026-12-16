package main

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"
)

// Clients read a node's cache records at their validators' offsets in the
// whole key set's file, so each run must land at its offset with zeros
// around it, and a node whose validators moved must lose its old records.
func TestWritePQCaches(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "pq_keys")
	os.MkdirAll(dir, 0o755)
	os.WriteFile(filepath.Join(dir, "set.xmss"), bytes.Repeat([]byte{9}, 1000), 0o644)
	os.WriteFile(filepath.Join(dir, "other.vrf"), []byte("stale"), 0o644)
	files := map[string][]byte{
		"pq-cache/set.xmss@100":          []byte("aaaa"),
		"pq-cache/set.xmss@300":          []byte("bb"),
		"pq-cache/set.vrf@7":             []byte("c"),
		"keys/0xaa/voting-keystore.json": []byte("{}"),
	}
	if err := writePQCaches(dir, files); err != nil {
		t.Fatal(err)
	}
	want := make([]byte, 302)
	copy(want[100:], "aaaa")
	copy(want[300:], "bb")
	if got, _ := os.ReadFile(filepath.Join(dir, "set.xmss")); !bytes.Equal(got, want) {
		t.Errorf("set.xmss is %d bytes, want 302 with runs at 100 and 300 and zeros elsewhere", len(got))
	}
	if got, _ := os.ReadFile(filepath.Join(dir, "set.vrf")); !bytes.Equal(got, append(make([]byte, 7), 'c')) {
		t.Errorf("set.vrf = %q", got)
	}
	entries, _ := os.ReadDir(dir)
	if len(entries) != 2 {
		t.Errorf("dir holds %d files, want set.xmss and set.vrf only", len(entries))
	}
	if st, _ := os.Stat(filepath.Join(dir, "set.xmss")); st.Mode().Perm() != 0o644 {
		t.Errorf("mode %o: clients run as their own users and must read it", st.Mode().Perm())
	}
	if err := writePQCaches(dir, map[string][]byte{"pq-cache/../x@0": nil}); err == nil {
		t.Error("wrote outside dir")
	}
	// A BLS node's validators file has no records.
	if err := writePQCaches(dir, map[string][]byte{"secrets/0xaa": []byte("pw")}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Errorf("records stayed without any in the validators file: %v", err)
	}
}
