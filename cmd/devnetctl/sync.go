package main

import (
	"context"
	"crypto/md5"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"

	"github.com/ethpandaops/ethereum-devnets/internal/bundle"
	"github.com/ethpandaops/ethereum-devnets/internal/keys"
	"github.com/ethpandaops/ethereum-devnets/internal/s3"
	"github.com/ethpandaops/ethereum-devnets/internal/sign"
	"github.com/ethpandaops/ethereum-devnets/internal/spec"
)

const syncWorkers = 32

// bucketFromEnv is the networks bucket, named by the same variables a node
// uses, with CI's read-write token.
func bucketFromEnv() (*s3.Client, error) {
	get := func(k string) string { return strings.TrimSpace(os.Getenv(k)) }
	c := &s3.Client{
		Endpoint: get("DEVNET_R2_ENDPOINT"), Bucket: get("DEVNET_BUCKET"), Region: "auto",
		AccessKey: get("AWS_ACCESS_KEY_ID"), SecretKey: get("AWS_SECRET_ACCESS_KEY"),
	}
	if c.Bucket == "" {
		c.Bucket = "ethereum-devnets-networks"
	}
	var missing []string
	for _, kv := range [][2]string{
		{"DEVNET_R2_ENDPOINT", c.Endpoint}, {"AWS_ACCESS_KEY_ID", c.AccessKey}, {"AWS_SECRET_ACCESS_KEY", c.SecretKey},
	} {
		if kv[1] == "" {
			missing = append(missing, kv[0])
		}
	}
	if len(missing) > 0 {
		return nil, fmt.Errorf("bucket access needs %s", strings.Join(missing, ", "))
	}
	return c, nil
}

// runSyncPull downloads into out the state keygen and bundle build on: the
// network's key batches, its validators files, and the signed pointer and
// the manifests it names, which bundle checks validators files against.
// Only objects missing locally or different from the bucket are fetched, so
// a runner that keeps out between jobs downloads only what changed.
//
// The legacy per-keystore objects are fetched only while the batches don't
// cover them, so keygen can convert them. Once they do, the local copies go
// too, which frees the runner's disk. So do local validators files the
// bucket no longer has.
func runSyncPull(ctx context.Context, c *s3.Client, n *spec.Network, out string) error {
	keysPrefix := n.Name + "/keys/"
	objs, err := c.List(ctx, keysPrefix)
	if err != nil {
		return err
	}
	var batches []string
	legacy := 0
	for _, o := range objs {
		rel := strings.TrimPrefix(o.Key, keysPrefix)
		if name, ok := strings.CutPrefix(rel, "batches/"); ok {
			batches = append(batches, name)
		} else if strings.HasPrefix(rel, "keystores/") {
			legacy++
		}
	}
	_, covered := keys.Chain(batches)
	skipLegacy := len(batches) > 0 && covered >= legacy
	if skipLegacy {
		dir := filepath.Join(out, n.Name, "keys")
		for _, p := range []string{"keystores", "pubkeys.json", "passwords.age"} {
			if err := os.RemoveAll(filepath.Join(dir, p)); err != nil {
				return err
			}
		}
	}
	vals, err := c.List(ctx, n.Name+"/validators/")
	if err != nil {
		return err
	}
	// A validators file prune removed goes here too, or push would upload
	// it again.
	inBucket := map[string]bool{}
	for _, o := range vals {
		inBucket[o.Key] = true
	}
	local, _ := filepath.Glob(filepath.Join(out, n.Name, "validators", "*"))
	for _, p := range local {
		if !inBucket[n.Name+"/validators/"+filepath.Base(p)] {
			if err := os.Remove(p); err != nil {
				return err
			}
		}
	}
	var todo []s3.Object
	for _, o := range append(objs, vals...) {
		if skipLegacy && keys.IsLegacy(strings.TrimPrefix(o.Key, keysPrefix)) {
			continue
		}
		if localMD5(filepath.Join(out, filepath.FromSlash(o.Key))) != o.ETag {
			todo = append(todo, o)
		}
	}
	// Streamed to disk: a network's validators files reach 72 MB, and 32 of
	// them held in memory at once ran CI's 4 GB runner out of memory.
	err = parallel(todo, func(o s3.Object) error {
		p := filepath.Join(out, filepath.FromSlash(o.Key))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			return err
		}
		return c.GetFile(ctx, o.Key, o.Size, p)
	})
	if err != nil {
		return err
	}
	published, err := pullPublished(ctx, c, n.Name, out)
	if err != nil {
		return err
	}
	fmt.Printf("%s: pulled %d objects\n", filepath.Join(out, n.Name), len(todo)+published)
	return nil
}

// pullPublished downloads the network's pointer and the manifest of every
// revision it names, as they are: bundle verifies their signatures before
// trusting them. It reads the pointer's revisions unverified only to know
// which manifests to fetch. A network that was never published has none.
func pullPublished(ctx context.Context, c *s3.Client, network, out string) (int, error) {
	write := func(key string, b []byte) error {
		p := filepath.Join(out, filepath.FromSlash(key))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			return err
		}
		return os.WriteFile(p, b, 0o644)
	}
	raw, err := c.Get(ctx, bundle.PointerKey(network), 1<<20)
	if errors.Is(err, s3.ErrNotFound) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	if err := write(bundle.PointerKey(network), raw); err != nil {
		return 0, err
	}
	var p bundle.Pointer
	if unsealUnverified(raw, &p) != nil {
		return 1, nil
	}
	revs := map[string]bool{p.Revision: true}
	for _, r := range p.Nodes {
		revs[r] = true
	}
	pulled := 1
	for rev := range revs {
		// The name becomes a local path, and nothing has checked it yet.
		if rev == "" || rev == "." || rev == ".." || strings.ContainsAny(rev, `/\`) {
			continue
		}
		key := bundle.ManifestKey(network, rev)
		b, err := c.Get(ctx, key, 64<<20)
		if errors.Is(err, s3.ErrNotFound) {
			continue
		}
		if err != nil {
			return pulled, err
		}
		if err := write(key, b); err != nil {
			return pulled, err
		}
		pulled++
	}
	return pulled, nil
}

// unsealUnverified decodes a signed document's payload into v without
// checking its signature, for reading which objects it names.
func unsealUnverified(raw []byte, v any) error {
	var e sign.Envelope
	if err := json.Unmarshal(raw, &e); err != nil {
		return err
	}
	payload, err := base64.StdEncoding.DecodeString(e.Payload)
	if err != nil {
		return err
	}
	return json.Unmarshal(payload, v)
}

// runSyncPush uploads everything under out/<network> the bucket doesn't
// already hold. Nodes read the pointer, then the manifest it names, then the
// files the manifest lists, so files go first, manifests next and the pointer
// last: a node never sees a pointer to a revision still uploading.
func runSyncPush(ctx context.Context, c *s3.Client, n *spec.Network, out string) error {
	remote := map[string]string{}
	objs, err := c.List(ctx, n.Name+"/")
	if err != nil {
		return err
	}
	for _, o := range objs {
		remote[o.Key] = o.ETag
	}
	var files, manifests []string
	pointer := ""
	root := filepath.Join(out, n.Name)
	err = filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		rel, err := filepath.Rel(out, p)
		if err != nil {
			return err
		}
		key := filepath.ToSlash(rel)
		switch {
		// A runner may still hold legacy keystores it converted; the bucket
		// keeps its own copy until an admin deletes it, which a push must
		// not undo.
		case strings.HasPrefix(key, n.Name+"/keys/") && keys.IsLegacy(strings.TrimPrefix(key, n.Name+"/keys/")):
		case key == bundle.PointerKey(n.Name):
			pointer = key
		case remote[key] == localMD5(p):
		case strings.HasSuffix(key, "/manifest.json"):
			manifests = append(manifests, key)
		default:
			files = append(files, key)
		}
		return nil
	})
	if errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("%s: nothing to push; run devnetctl bundle", root)
	}
	if err != nil {
		return err
	}
	put := func(key string) error {
		b, err := os.ReadFile(filepath.Join(out, filepath.FromSlash(key)))
		if err != nil {
			return err
		}
		return c.Put(ctx, key, b)
	}
	sort.Strings(files)
	if err := parallel(files, put); err != nil {
		return err
	}
	if err := parallel(manifests, put); err != nil {
		return err
	}
	pushed := len(files) + len(manifests)
	if pointer != "" {
		if err := put(pointer); err != nil {
			return err
		}
		pushed++
	}
	fmt.Printf("%s: pushed %d objects\n", root, pushed)
	if pointer == "" {
		return nil
	}
	// A prune running beside this push may have deleted a file it found
	// unused just before this push reused or rewrote it. Prune checks the
	// pointer after it deletes and this push checks after it publishes, so
	// whichever finishes last sees the gap.
	return checkPublished(ctx, c, n.Name)
}

// localMD5 is the hex MD5 of the file at p, or "" when there is none. R2
// reports the same as the ETag of an object written with a single PUT.
func localMD5(p string) string {
	f, err := os.Open(p)
	if err != nil {
		return ""
	}
	defer f.Close()
	h := md5.New()
	if _, err := io.Copy(h, f); err != nil {
		return ""
	}
	return hex.EncodeToString(h.Sum(nil))
}

// parallel runs f on every item with syncWorkers at a time and returns the
// first error.
func parallel[T any](items []T, f func(T) error) error {
	ch := make(chan T)
	var wg sync.WaitGroup
	var once sync.Once
	var first error
	for range min(syncWorkers, len(items)) {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for it := range ch {
				if err := f(it); err != nil {
					once.Do(func() { first = err })
				}
			}
		}()
	}
	for _, it := range items {
		ch <- it
	}
	close(ch)
	wg.Wait()
	return first
}

// runPut uploads one file to key in DEVNET_BUCKET, such as the applier to
// the public bucket.
func runPut(ctx context.Context, key, file string) error {
	c, err := bucketFromEnv()
	if err != nil {
		return err
	}
	b, err := os.ReadFile(file)
	if err != nil {
		return err
	}
	return c.Put(ctx, key, b)
}
