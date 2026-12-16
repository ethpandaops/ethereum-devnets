package main

import (
	"context"
	"crypto/mldsa"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/ethpandaops/ethereum-devnets/internal/bundle"
	"github.com/ethpandaops/ethereum-devnets/internal/s3"
	"github.com/ethpandaops/ethereum-devnets/internal/sign"
)

// A failed node waiting out its backoff retries as soon as the pointer names
// a new revision for it, and only then.
func TestNewRevisionEndsBackoff(t *testing.T) {
	pollInterval = 20 * time.Millisecond
	key, err := mldsa.GenerateKey(mldsa.MLDSA65())
	if err != nil {
		t.Fatal(err)
	}
	other, _ := mldsa.GenerateKey(mldsa.MLDSA65())
	seal := func(k *mldsa.PrivateKey, p bundle.Pointer) []byte {
		b, err := sign.Seal(k, "pointer", p)
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	const node = "lighthouse-geth-1"
	held := bundle.Pointer{Network: "n", Serial: 2, Revision: "r2", Nodes: map[string]string{node: "r1"}}
	cases := []struct {
		name  string
		after []byte // served from the third poll on
		want  bool
	}{
		{"same revision", seal(key, bundle.Pointer{Network: "n", Serial: 2, Revision: "r1"}), false},
		{"new revision held back for this node", seal(key, held), false},
		{"new revision signed by another key", seal(other, bundle.Pointer{Network: "n", Serial: 2, Revision: "r2"}), false},
		{"pointer for another network", seal(key, bundle.Pointer{Network: "m", Serial: 2, Revision: "r2"}), false},
		{"new revision", seal(key, bundle.Pointer{Network: "n", Serial: 2, Revision: "r2"}), true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			before := seal(key, bundle.Pointer{Network: "n", Serial: 1, Revision: "r1"})
			var polls atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if polls.Add(1) <= 2 {
					w.Write(before)
				} else {
					w.Write(tc.after)
				}
			}))
			defer srv.Close()
			c := &config{network: "n", node: node, signingKey: sign.PublicKey(key),
				bucket: &s3.Client{Endpoint: srv.URL, Bucket: "b", Region: "auto", AccessKey: "a", SecretKey: "s"}}
			start := time.Now()
			got := newRevision(context.Background(), c, "r1", 500*time.Millisecond)
			if got != tc.want {
				t.Fatalf("newRevision = %v, want %v", got, tc.want)
			}
			if took := time.Since(start); tc.want && took > 250*time.Millisecond {
				t.Errorf("took %s to see the new revision; the backoff is 500ms", took)
			} else if !tc.want && took < 500*time.Millisecond {
				t.Errorf("returned after %s, before the backoff ended", took)
			}
		})
	}
}
