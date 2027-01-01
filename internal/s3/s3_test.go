package s3

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// R2 answers 500s, sometimes several in a row. A retried PUT must send its
// whole body again, and a 404 is an answer, not a failure to retry.
func TestRetriesTransientErrors(t *testing.T) {
	retryDelay = time.Millisecond
	calls := map[string]int{}
	var put []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls[r.Method+" "+r.URL.Path]++
		n := calls[r.Method+" "+r.URL.Path]
		switch {
		case r.URL.Path == "/b/missing":
			w.WriteHeader(http.StatusNotFound)
		case n <= 6:
			w.WriteHeader(http.StatusInternalServerError)
		case r.Method == http.MethodPut:
			b, _ := io.ReadAll(r.Body)
			put = append(put, string(b))
		default:
			io.WriteString(w, "content")
		}
	}))
	defer srv.Close()
	c := &Client{Endpoint: srv.URL, Bucket: "b", Region: "auto", AccessKey: "a", SecretKey: "s"}
	ctx := context.Background()

	if b, err := c.Get(ctx, "k", 100); err != nil || string(b) != "content" {
		t.Fatalf("Get = %q, %v; want content after six 500s", b, err)
	}
	if err := c.Put(ctx, "p", []byte("the body")); err != nil || len(put) != 1 || put[0] != "the body" {
		t.Fatalf("Put = %v, server got %q; want the whole body once after six 500s", err, put)
	}
	if _, err := c.Get(ctx, "missing", 100); !errors.Is(err, ErrNotFound) || calls["GET /b/missing"] != 1 {
		t.Fatalf("Get missing = %v after %d requests; want ErrNotFound after 1", err, calls["GET /b/missing"])
	}
}

// GetFile streams to disk for sync pull. An object over its limit must leave
// the file that was there, and no temporary file, so a failed pull never
// leaves a partial key batch for keygen or bundle to read.
func TestGetFile(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, strings.Repeat("x", 1000))
	}))
	defer srv.Close()
	c := &Client{Endpoint: srv.URL, Bucket: "b", Region: "auto", AccessKey: "a", SecretKey: "s"}
	ctx := context.Background()
	dir := t.TempDir()
	p := filepath.Join(dir, "obj")

	if err := c.GetFile(ctx, "k", 1000, p); err != nil {
		t.Fatalf("GetFile at the limit = %v", err)
	}
	if b, _ := os.ReadFile(p); len(b) != 1000 {
		t.Fatalf("wrote %d bytes; want 1000", len(b))
	}
	os.WriteFile(p, []byte("old"), 0o644)
	if err := c.GetFile(ctx, "k", 999, p); err == nil {
		t.Fatal("GetFile over the limit succeeded")
	}
	if b, _ := os.ReadFile(p); string(b) != "old" {
		t.Fatalf("file after a failed GetFile = %q; want the old content", b)
	}
	if ents, _ := os.ReadDir(dir); len(ents) != 1 {
		t.Fatalf("dir holds %d entries after a failed GetFile; want only obj", len(ents))
	}
}
