package bundle

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"testing"
)

func TestTarIsReproducibleAndRoundTrips(t *testing.T) {
	files := map[string][]byte{"b/vars.yaml": []byte("x: 1\n"), "a.sh": []byte("#!/bin/sh\n")}
	one, err := Tar(files)
	if err != nil {
		t.Fatal(err)
	}
	two, _ := Tar(map[string][]byte{"a.sh": []byte("#!/bin/sh\n"), "b/vars.yaml": []byte("x: 1\n")})
	if Hash(one) != Hash(two) {
		t.Error("same files, different tarballs")
	}
	got, err := Untar(one)
	if err != nil || string(got["b/vars.yaml"]) != "x: 1\n" || len(got) != 2 {
		t.Fatalf("round trip: %v %v", err, got)
	}
	if _, err := Tar(map[string][]byte{"../etc/passwd": nil}); err == nil {
		t.Error("packed a path outside the tree")
	}
}

func TestUntarRefusesEscapes(t *testing.T) {
	for _, h := range []*tar.Header{
		{Name: "../../etc/cron.d/x", Typeflag: tar.TypeReg},
		{Name: "/etc/passwd", Typeflag: tar.TypeReg},
		{Name: "link", Typeflag: tar.TypeSymlink, Linkname: "/etc"},
	} {
		var buf bytes.Buffer
		gz := gzip.NewWriter(&buf)
		tw := tar.NewWriter(gz)
		tw.WriteHeader(h)
		tw.Close()
		gz.Close()
		if _, err := Untar(buf.Bytes()); err == nil {
			t.Errorf("unpacked %s", h.Name)
		}
	}
}

func TestPointerFor(t *testing.T) {
	p := Pointer{Revision: "new", Nodes: map[string]string{"teku-besu-2": "old"}}
	if p.For("teku-besu-1") != "new" || p.For("teku-besu-2") != "old" {
		t.Error("held node got the new revision, or the rest didn't")
	}
}
