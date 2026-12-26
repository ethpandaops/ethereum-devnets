package main

import (
	"context"
	"crypto/md5"
	"crypto/mldsa"
	"encoding/hex"
	"encoding/xml"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ethpandaops/ethereum-devnets/internal/bundle"
	"github.com/ethpandaops/ethereum-devnets/internal/s3"
	"github.com/ethpandaops/ethereum-devnets/internal/sign"
	"github.com/ethpandaops/ethereum-devnets/internal/spec"
)

// fakeBucket is an S3 bucket in memory that lists, gets, puts and deletes,
// with a modification time per object.
type fakeBucket struct {
	mu   sync.Mutex
	objs map[string][]byte
	mod  map[string]time.Time
	// onPut, when set, runs before a put stores its object, with the lock
	// held, to stand in for another writer.
	onPut func(key string)
}

func newFakeBucket(t *testing.T) (*s3.Client, *fakeBucket) {
	b := &fakeBucket{objs: map[string][]byte{}, mod: map[string]time.Time{}}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b.mu.Lock()
		defer b.mu.Unlock()
		key := strings.TrimPrefix(r.URL.Path, "/b/")
		switch {
		case r.Method == http.MethodGet && r.URL.Query().Has("list-type"):
			fmt.Fprint(w, "<ListBucketResult>")
			for _, k := range slices.Sorted(func(yield func(string) bool) {
				for k := range b.objs {
					if strings.HasPrefix(k, r.URL.Query().Get("prefix")) && !yield(k) {
						return
					}
				}
			}) {
				sum := md5.Sum(b.objs[k])
				fmt.Fprintf(w, "<Contents><Key>%s</Key><Size>%d</Size><ETag>\"%s\"</ETag><LastModified>%s</LastModified></Contents>",
					k, len(b.objs[k]), hex.EncodeToString(sum[:]), b.mod[k].UTC().Format(time.RFC3339))
			}
			fmt.Fprint(w, "<IsTruncated>false</IsTruncated></ListBucketResult>")
		case r.Method == http.MethodGet:
			if body, ok := b.objs[key]; ok {
				w.Write(body)
			} else {
				w.WriteHeader(http.StatusNotFound)
			}
		case r.Method == http.MethodPut:
			if b.onPut != nil {
				b.onPut(key)
			}
			b.objs[key], _ = io.ReadAll(r.Body)
			b.mod[key] = time.Now()
		case r.Method == http.MethodPost && r.URL.Query().Has("delete"):
			var req struct{ Object []struct{ Key string } }
			raw, _ := io.ReadAll(r.Body)
			if err := xml.Unmarshal(raw, &req); err != nil || r.Header.Get("Content-Md5") == "" {
				w.WriteHeader(http.StatusBadRequest)
				return
			}
			for _, o := range req.Object {
				delete(b.objs, o.Key)
			}
			fmt.Fprint(w, "<DeleteResult></DeleteResult>")
		default:
			w.WriteHeader(http.StatusMethodNotAllowed)
		}
	}))
	t.Cleanup(srv.Close)
	return &s3.Client{Endpoint: srv.URL, Bucket: "b", Region: "auto", AccessKey: "a", SecretKey: "s"}, b
}

// put stores an object last modified age ago.
func (b *fakeBucket) put(key string, body []byte, age time.Duration) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.objs[key], b.mod[key] = body, time.Now().Add(-age)
}

func (b *fakeBucket) keys() []string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return slices.Sorted(func(yield func(string) bool) {
		for k := range b.objs {
			if !yield(k) {
				return
			}
		}
	})
}

// Prune keeps every revision a node may need: the newest complete ones, those
// the pointer names, one a node still runs, and one a deploy is uploading.
// It keeps every file a kept manifest lists, wherever it lives, and a
// validators file too new to tell, and removes what nothing lists.
func TestPruneKeepsWhatNodesNeed(t *testing.T) {
	c, b := newFakeBucket(t)
	key, _ := mldsa.GenerateKey(mldsa.MLDSA65())
	const net = "test-devnet-0"
	old := 2 * time.Hour
	rev := func(i int) string { return fmt.Sprintf("20260101T00000%dZ-abc1234", i) }
	file := func(k string) bundle.File { return bundle.File{Key: net + "/" + k} }
	for i := 1; i <= 8; i++ {
		r := rev(i)
		p := bundle.Prefix(net, r)
		m := bundle.Manifest{
			Network: net, Revision: r,
			Playbook:   bundle.File{Key: p + "playbook.tar.gz"},
			Config:     bundle.File{Key: p + "config.tar.gz"},
			Nodes:      map[string]bundle.File{"n1": {Key: p + "nodes/n1/secrets.age"}},
			Validators: map[string]bundle.File{"n1": file("validators/c.age")},
			Applier:    map[string]bundle.File{"amd64": file("applier/new/devnet-applier-linux-amd64")},
		}
		switch i {
		case 1:
			m.Validators["n1"], m.Applier["amd64"] = file("validators/a.age"), file("applier/old/devnet-applier-linux-amd64")
		case 2:
			m.Validators["n1"] = file("validators/b.age")
		case 5:
			m.Playbook.Key = bundle.Prefix(net, rev(4)) + "playbook.tar.gz"
		}
		for _, k := range []string{p + "playbook.tar.gz", p + "config.tar.gz", p + "nodes/n1/secrets.age"} {
			b.put(k, []byte(k), old)
		}
		if i != 6 { // a deploy that failed before its manifest
			sealed, _ := sign.Seal(key, "manifest", m)
			b.put(bundle.ManifestKey(net, r), sealed, old)
		}
	}
	ptr, _ := sign.Seal(key, "pointer", bundle.Pointer{Network: net, Serial: 1, Revision: rev(8), Nodes: map[string]string{"n2": rev(3)}})
	b.put(bundle.PointerKey(net), ptr, old)
	for _, k := range []string{"validators/a.age", "validators/b.age", "validators/c.age", "validators/unused.age",
		"applier/old/devnet-applier-linux-amd64", "applier/new/devnet-applier-linux-amd64", "keys/batches/0-1000.age"} {
		b.put(net+"/"+k, []byte(k), old)
	}
	b.put(net+"/validators/just-uploaded.age", nil, 5*time.Minute)
	b.put("other-devnet-0/validators/x.age", nil, old)

	o := pruneOpts{keep: 3, applied: map[string]bool{rev(2): true}}
	if err := runPrune(context.Background(), c, net, o, time.Now()); err != nil {
		t.Fatal(err)
	}
	var want []string
	for _, i := range []int{2, 3, 5, 7, 8} {
		p := bundle.Prefix(net, rev(i))
		want = append(want, p+"manifest.json", p+"playbook.tar.gz", p+"config.tar.gz", p+"nodes/n1/secrets.age")
	}
	want = append(want, bundle.Prefix(net, rev(4))+"playbook.tar.gz", bundle.PointerKey(net),
		net+"/validators/b.age", net+"/validators/c.age", net+"/validators/just-uploaded.age",
		net+"/applier/new/devnet-applier-linux-amd64", net+"/keys/batches/0-1000.age", "other-devnet-0/validators/x.age")
	slices.Sort(want)
	if got := b.keys(); !slices.Equal(got, want) {
		t.Fatalf("after prune:\n%s\nwant:\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}

	// A revision newer than the pointer without a manifest yet is a deploy
	// uploading; its validators files could be any, so none go.
	b.put(bundle.Prefix(net, rev(9))+"config.tar.gz", nil, old)
	b.put(net+"/validators/maybe-new.age", nil, old)
	if err := runPrune(context.Background(), c, net, o, time.Now()); err != nil {
		t.Fatal(err)
	}
	if got := b.keys(); !slices.Contains(got, net+"/validators/maybe-new.age") || !slices.Contains(got, bundle.Prefix(net, rev(9))+"config.tar.gz") {
		t.Fatalf("pruned what an in-flight deploy may use:\n%s", strings.Join(got, "\n"))
	}
}

// A push whose revision lost a file to a prune running beside it fails
// after publishing, instead of leaving nodes a pointer they can't follow.
func TestSyncPushFailsWhenAPruneDeletedItsFile(t *testing.T) {
	c, b := newFakeBucket(t)
	key, _ := mldsa.GenerateKey(mldsa.MLDSA65())
	const net, rev = "test-devnet-0", "20260101T000001Z-abc1234"
	out := t.TempDir()
	p := bundle.Prefix(net, rev)
	validators := net + "/validators/reused.age"
	m := bundle.Manifest{
		Network: net, Revision: rev,
		Playbook:   bundle.File{Key: p + "playbook.tar.gz"},
		Config:     bundle.File{Key: p + "config.tar.gz"},
		Validators: map[string]bundle.File{"n1": {Key: validators}},
	}
	sealedM, _ := sign.Seal(key, "manifest", m)
	sealedP, _ := sign.Seal(key, "pointer", bundle.Pointer{Network: net, Serial: 1, Revision: rev})
	files := map[string][]byte{
		m.Playbook.Key: []byte("pb"), m.Config.Key: []byte("cfg"), validators: []byte("v"),
		bundle.ManifestKey(net, rev): sealedM, bundle.PointerKey(net): sealedP,
	}
	for k, body := range files {
		f := filepath.Join(out, filepath.FromSlash(k))
		if err := os.MkdirAll(filepath.Dir(f), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(f, body, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	n := &spec.Network{Name: net}

	if err := runSyncPush(context.Background(), c, n, out); err != nil {
		t.Fatalf("a clean push failed: %v", err)
	}
	// The next push reuses the validators file, and a prune deletes it
	// before the pointer goes up.
	b.onPut = func(k string) {
		if k == bundle.PointerKey(net) {
			delete(b.objs, validators)
		}
	}
	err := runSyncPush(context.Background(), c, n, out)
	if err == nil || !strings.Contains(err.Error(), validators) {
		t.Fatalf("push after a concurrent delete: got %v, want an error naming %s", err, validators)
	}
}

// An archived network's prefix goes once the commit that archived it is
// older than the grace period, and never while a live network has its name.
func TestPruneArchivedWaitsOutGrace(t *testing.T) {
	c, b := newFakeBucket(t)
	t.Chdir(t.TempDir())
	git := func(date string, args ...string) {
		cmd := exec.Command("git", args...)
		cmd.Env = append(os.Environ(), "GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@t", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@t",
			"GIT_AUTHOR_DATE="+date, "GIT_COMMITTER_DATE="+date)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	add := func(dir, date string) {
		os.MkdirAll(dir, 0o755)
		os.WriteFile(filepath.Join(dir, "network.yaml"), []byte(dir), 0o644)
		git(date, "add", dir)
		git(date, "commit", "-qm", dir)
	}
	git("", "init", "-q")
	longAgo := time.Now().Add(-40 * 24 * time.Hour).Format(time.RFC3339)
	add("networks-archive/pilot/devnet-1", longAgo)
	add("networks-archive/pilot/devnet-2", longAgo)
	add("networks/pilot/devnet-2", longAgo)
	add("networks-archive/pilot/devnet-3", time.Now().Format(time.RFC3339))
	for _, k := range []string{"pilot-devnet-1/pointer.json", "pilot-devnet-1/keys/batches/0-1000.age",
		"pilot-devnet-10/pointer.json", "pilot-devnet-2/pointer.json", "pilot-devnet-3/pointer.json", "pq-keys/set/x", "bls-keys/g/a7e8b3b74ee07fec/batches/0-1000.age"} {
		b.put(k, nil, 0)
	}

	if err := runPruneArchived(context.Background(), c, pruneOpts{grace: 30 * 24 * time.Hour}, time.Now()); err != nil {
		t.Fatal(err)
	}
	want := []string{"bls-keys/g/a7e8b3b74ee07fec/batches/0-1000.age", "pilot-devnet-10/pointer.json", "pilot-devnet-2/pointer.json", "pilot-devnet-3/pointer.json", "pq-keys/set/x"}
	if got := b.keys(); !slices.Equal(got, want) {
		t.Fatalf("after prune: %v, want %v", got, want)
	}
}
