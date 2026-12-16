// Package bundle defines what CI publishes to the networks bucket for each
// node and how a node finds and checks it:
//
//	<network>/pointer.json                         signed Pointer
//	<network>/revisions/<rev>/manifest.json        signed Manifest
//	<network>/revisions/<rev>/playbook.tar.gz      playbook, group_vars, vendored collections
//	<network>/revisions/<rev>/config.tar.gz        inventory and genesis files, the same for every node
//	<network>/revisions/<rev>/nodes/<node>/secrets.age
//	<network>/validators/<sha>.age                 one node's validator keys, shared by revisions
//
// Only the pointer and the manifest are signed; every other file is checked
// against the SHA-256 the manifest lists for it. Nothing outside secrets.age
// is secret: the inventory lists every host, as each node's playbook run
// reads other hosts' variables, such as bootnode ENRs.
package bundle

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"path"
	"sort"
	"strconv"
	"strings"
)

// PQCachePrefix marks a run of post-quantum cache records in a validators
// file: pq-cache/<file>@<offset> holds bytes that belong at <offset> in
// <file>, which the applier writes as a sparse file. Clients index those
// files by validator, so a node gets only its own validators' records, at
// the offsets of the whole file.
const PQCachePrefix = "pq-cache/"

// ParsePQCache splits a validators file entry under PQCachePrefix into the
// file it belongs to, a plain file name, and its offset in it.
func ParsePQCache(name string) (file string, off int64, ok bool) {
	rest, ok := strings.CutPrefix(name, PQCachePrefix)
	if !ok {
		return "", 0, false
	}
	file, o, ok := strings.Cut(rest, "@")
	n, err := strconv.ParseInt(o, 10, 64)
	if !ok || err != nil || n < 0 || file == "" || file == "." || file == ".." || strings.ContainsAny(file, `/\`) {
		return "", 0, false
	}
	return file, n, true
}

// Pointer says which revision each node should run. Serial only grows, so a
// node never goes back to an older pointer someone replays.
type Pointer struct {
	Network string `json:"network"`
	Serial  int64  `json:"serial"`
	// Revision is what every node runs unless Nodes names another, which is
	// how a rollout holds the nodes it hasn't reached on the previous one.
	Revision string            `json:"revision"`
	Nodes    map[string]string `json:"nodes,omitempty"`
}

// For is the revision node should run.
func (p *Pointer) For(node string) string {
	if r, ok := p.Nodes[node]; ok {
		return r
	}
	return p.Revision
}

// File is one published file, by bucket key and content hash.
type File struct {
	Key    string `json:"key"`
	SHA256 string `json:"sha256"`
}

// Manifest lists every file of one revision. Nodes maps each node to its
// secrets.age, Validators each validator node to its keys. A node's keys
// file stays the same across revisions until its validators change, so the
// node downloads it only then. Applier maps each GOARCH to the applier build
// nodes replace themselves with.
type Manifest struct {
	Network    string          `json:"network"`
	Revision   string          `json:"revision"`
	Playbook   File            `json:"playbook"`
	Config     File            `json:"config"`
	Nodes      map[string]File `json:"nodes"`
	Validators map[string]File `json:"validators,omitempty"`
	Applier    map[string]File `json:"applier,omitempty"`
}

// ApplierKey is the bucket key of an applier build, named by its hash.
func ApplierKey(network, sha, arch string) string {
	return network + "/applier/" + sha + "/devnet-applier-linux-" + arch
}

// ValidatorsKey is the bucket key of a node's validator keys file, named by
// the hash of everything that decides its content.
func ValidatorsKey(network, sha string) string {
	return network + "/validators/" + sha + ".age"
}

// Prefix is a revision's key prefix in the bucket.
func Prefix(network, revision string) string {
	return network + "/revisions/" + revision + "/"
}

// PointerKey is the network's pointer in the bucket.
func PointerKey(network string) string { return network + "/pointer.json" }

// ManifestKey is a revision's manifest in the bucket.
func ManifestKey(network, revision string) string {
	return Prefix(network, revision) + "manifest.json"
}

// Hash is the hex SHA-256 of b.
func Hash(b []byte) string {
	s := sha256.Sum256(b)
	return hex.EncodeToString(s[:])
}

// Check fails unless b is the file f names.
func Check(f File, b []byte) error {
	if got := Hash(b); got != f.SHA256 {
		return fmt.Errorf("%s: sha256 %s, manifest says %s", f.Key, got, f.SHA256)
	}
	return nil
}

// Tar packs files, keyed by relative path, into a gzipped tarball. The same
// files always give the same bytes, so the same commit gives the same hash.
func Tar(files map[string][]byte) ([]byte, error) {
	names := make([]string, 0, len(files))
	for n := range files {
		names = append(names, n)
	}
	sort.Strings(names)
	var buf bytes.Buffer
	gz, _ := gzip.NewWriterLevel(&buf, gzip.BestCompression)
	tw := tar.NewWriter(gz)
	for _, n := range names {
		if !local(n) {
			return nil, fmt.Errorf("%q: not a relative path", n)
		}
		mode := int64(0o644)
		if strings.HasSuffix(n, ".sh") {
			mode = 0o755
		}
		if err := tw.WriteHeader(&tar.Header{Name: n, Mode: mode, Size: int64(len(files[n])), Typeflag: tar.TypeReg, Format: tar.FormatPAX}); err != nil {
			return nil, err
		}
		if _, err := tw.Write(files[n]); err != nil {
			return nil, err
		}
	}
	if err := tw.Close(); err != nil {
		return nil, err
	}
	if err := gz.Close(); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// Untar unpacks a tarball from Tar, refusing anything but regular files at
// relative paths.
func Untar(b []byte) (map[string][]byte, error) {
	gz, err := gzip.NewReader(bytes.NewReader(b))
	if err != nil {
		return nil, err
	}
	tr := tar.NewReader(gz)
	out := map[string][]byte{}
	for {
		h, err := tr.Next()
		if err == io.EOF {
			return out, nil
		}
		if err != nil {
			return nil, err
		}
		if h.Typeflag != tar.TypeReg || !local(h.Name) {
			return nil, fmt.Errorf("%q: only regular files at relative paths", h.Name)
		}
		data, err := io.ReadAll(io.LimitReader(tr, 1<<30))
		if err != nil {
			return nil, err
		}
		out[h.Name] = data
	}
}

func local(n string) bool {
	c := path.Clean(n)
	return c == n && !path.IsAbs(n) && c != "." && !strings.HasPrefix(c, "../") && c != ".."
}
