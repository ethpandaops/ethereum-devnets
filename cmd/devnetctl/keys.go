package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"filippo.io/age"

	"github.com/ethpandaops/ethereum-devnets/internal/keys"
	"github.com/ethpandaops/ethereum-devnets/internal/pqkeys"
	"github.com/ethpandaops/ethereum-devnets/internal/s3"
	"github.com/ethpandaops/ethereum-devnets/internal/secrets"
	"github.com/ethpandaops/ethereum-devnets/internal/spec"
)

// runKeysPublish puts every genesis validator's key batch in the network's
// keys/batches/ in the networks bucket, from an admin's machine, so the
// deploy job's keygen finds them all and adds nothing. It keeps the batches
// already there, verifying each key against the mnemonic.
//
// A network on a BLS key set (genesis.bls_keys) takes the validators it
// needs from the set, by index, and generates only those the set lacks,
// which it also adds to the set. A network on a PQ key set imports its
// keystores as keygen does. Any other network generates its own keys. out
// caches the batches as laid out in the bucket, so a rerun downloads only
// what changed.
func runKeysPublish(ctx context.Context, c *s3.Client, n *spec.Network, path, out string) error {
	secretsPath := filepath.Join(filepath.Dir(path), "secrets.sops.yaml")
	all, err := secrets.Load(secretsPath)
	if err != nil {
		return err
	}
	vals, err := secrets.Require(all, secretsPath, "secret_genesis_mnemonic")
	if err != nil {
		return err
	}
	recipients, err := sopsRecipients(filepath.Join(repoRoot(path), ".sops.yaml"))
	if err != nil {
		return err
	}
	ids, err := secrets.Identities()
	if err != nil {
		return err
	}
	return publishKeys(ctx, c, n, vals[0], recipients, ids, out)
}

// publishKeys is runKeysPublish once the mnemonic, the recipients batches
// are encrypted to and the identities that open them are loaded.
func publishKeys(ctx context.Context, c *s3.Client, n *spec.Network, mnemonic string, recipients []age.Recipient, ids []age.Identity, out string) error {
	netPrefix := n.Name + "/keys"
	netRemote, err := pullBatches(ctx, c, netPrefix, out)
	if err != nil {
		return err
	}
	netDir := filepath.Join(out, filepath.FromSlash(netPrefix))
	if n.Genesis.PQKeys != "" {
		if err := importPQKeys(n, mnemonic, netDir, recipients); err != nil {
			return err
		}
		return pushBatches(ctx, c, netPrefix, netRemote, out)
	}
	seed, err := keys.Seed(mnemonic)
	if err != nil {
		return err
	}
	own, err := loadVerified(netDir, seed, ids)
	if err != nil {
		return err
	}
	if err := checkLegacy(ctx, c, n.Name, len(own)); err != nil {
		return err
	}
	want := n.Genesis.Validators
	have := own
	var set []keys.Key
	var setPrefix string
	var setRemote []s3.Object
	if n.Genesis.BLSKeys != "" {
		fp, _ := spec.BLSKeySet(n.Genesis.BLSKeys)
		if got := pqkeys.Fingerprint(seed); got != fp {
			return fmt.Errorf("secret_genesis_mnemonic has fingerprint %s, but genesis.bls_keys is for %s; name a key set of this mnemonic", got, fp)
		}
		setPrefix = keys.SetPrefix + n.Genesis.BLSKeys
		if setRemote, err = pullBatches(ctx, c, setPrefix, out); err != nil {
			return err
		}
		if set, err = loadVerified(filepath.Join(out, filepath.FromSlash(setPrefix)), seed, ids); err != nil {
			return err
		}
		if len(set) > len(have) && len(have) < want {
			have = append(have, set[len(have):min(len(set), want)]...)
		}
	}
	reused := len(have) - len(own)
	start := time.Now()
	if len(have) < want {
		added, err := keys.Generate(seed, len(have), want)
		if err != nil {
			return err
		}
		have = append(have, added...)
	}
	if setPrefix != "" && len(have) > len(set) {
		if err := keys.Save(filepath.Join(out, filepath.FromSlash(setPrefix)), have, len(set), keys.BatchSize, recipients); err != nil {
			return err
		}
		// The set first, so a publish that stops halfway leaves the new
		// keys where the rerun takes them from.
		if err := pushBatches(ctx, c, setPrefix, setRemote, out); err != nil {
			return err
		}
	}
	if len(have) == len(own) {
		fmt.Printf("%s: %d keys, nothing to add\n", netPrefix, len(have))
		return nil
	}
	if err := keys.Save(netDir, have, len(own), keys.BatchSize, recipients); err != nil {
		return err
	}
	if err := pushBatches(ctx, c, netPrefix, netRemote, out); err != nil {
		return err
	}
	from := ""
	if setPrefix != "" {
		from = " from " + setPrefix
	}
	fmt.Printf("%s: %d keys (%d reused%s, %d new) in %s\n", netPrefix, len(have), reused, from, len(have)-len(own)-reused, time.Since(start).Round(time.Millisecond))
	return nil
}

// loadVerified reads the batches under dir and checks every key against
// seed at its index, since anyone who can write to the bucket could have
// put them there.
func loadVerified(dir string, seed []byte, ids []age.Identity) ([]keys.Key, error) {
	ks, err := keys.Load(dir, ids)
	if err != nil {
		return nil, err
	}
	if err := keys.Verify(seed, 0, ks); err != nil {
		return nil, fmt.Errorf("%s: %w", dir, err)
	}
	return ks, nil
}

// checkLegacy refuses a network whose legacy per-keystore layout holds more
// keys than its batches: new batches there would replace keystores its
// nodes already run. The deploy job's keygen converts them instead.
func checkLegacy(ctx context.Context, c *s3.Client, network string, batched int) error {
	raw, err := c.Get(ctx, network+"/keys/pubkeys.json", 64<<20)
	if errors.Is(err, s3.ErrNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	var pubkeys []string
	if err := json.Unmarshal(raw, &pubkeys); err != nil {
		return fmt.Errorf("%s/keys/pubkeys.json: %w", network, err)
	}
	if len(pubkeys) > batched {
		return fmt.Errorf("%s/keys: %d keys in the legacy layout, %d in batches; let the deploy job's keygen convert them first", network, len(pubkeys), batched)
	}
	return nil
}

// pullBatches makes out/<prefix>/batches hold exactly the bucket's
// <prefix>/batches/, downloading only what differs, and returns what the
// bucket holds there.
func pullBatches(ctx context.Context, c *s3.Client, prefix, out string) ([]s3.Object, error) {
	objs, err := c.List(ctx, prefix+"/batches/")
	if err != nil {
		return nil, err
	}
	dir := filepath.Join(out, filepath.FromSlash(prefix), "batches")
	inBucket := map[string]bool{}
	for _, o := range objs {
		inBucket[filepath.Base(o.Key)] = true
	}
	local, _ := filepath.Glob(filepath.Join(dir, "*"))
	for _, p := range local {
		if !inBucket[filepath.Base(p)] {
			if err := os.Remove(p); err != nil {
				return nil, err
			}
		}
	}
	var todo []s3.Object
	for _, o := range objs {
		if localMD5(filepath.Join(out, filepath.FromSlash(o.Key))) != o.ETag {
			todo = append(todo, o)
		}
	}
	err = parallel(todo, func(o s3.Object) error {
		b, err := c.Get(ctx, o.Key, o.Size)
		if err != nil {
			return err
		}
		p := filepath.Join(out, filepath.FromSlash(o.Key))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			return err
		}
		return os.WriteFile(p, b, 0o644)
	})
	return objs, err
}

// pushBatches uploads the batches under out/<prefix>/batches the bucket
// lacks. It never replaces a batch in the bucket's chain from validator 0:
// one whose content differs means someone else wrote it meanwhile. It does
// replace a batch past a gap in that chain, which nothing reads: an upload
// that stopped halfway leaves one, since batches upload in parallel, and the
// rerun regenerates those validators.
func pushBatches(ctx context.Context, c *s3.Client, prefix string, remote []s3.Object, out string) error {
	etags := map[string]string{}
	var names []string
	for _, o := range remote {
		etags[o.Key] = o.ETag
		names = append(names, filepath.Base(o.Key))
	}
	chain, _ := keys.Chain(names)
	inChain := map[string]bool{}
	for _, b := range chain {
		inChain[prefix+"/batches/"+b.Name] = true
	}
	local, _ := filepath.Glob(filepath.Join(out, filepath.FromSlash(prefix), "batches", "*.age"))
	var todo []string
	for _, p := range local {
		key := prefix + "/batches/" + filepath.Base(p)
		switch etag, ok := etags[key]; {
		case !ok || etag != localMD5(p) && !inChain[key]:
			todo = append(todo, key)
		case etag != localMD5(p):
			return fmt.Errorf("%s changed in the bucket while publishing; rerun", key)
		}
	}
	err := parallel(todo, func(key string) error {
		b, err := os.ReadFile(filepath.Join(out, filepath.FromSlash(key)))
		if err != nil {
			return err
		}
		return c.Put(ctx, key, b)
	})
	if err == nil && len(todo) > 0 {
		fmt.Printf("%s: uploaded %d batches\n", prefix, len(todo))
	}
	return err
}

// adminBucket is the networks bucket with the admins' read-write token,
// from the environment or envFile. It also takes the nodes' read token from
// envFile, which a PQ key set is read with.
func adminBucket(envFile string) (*s3.Client, error) {
	const idEnv, secretEnv = "NETWORKS_R2_ACCESS_KEY_ID", "NETWORKS_R2_SECRET_ACCESS_KEY"
	var names []string
	for _, c := range credentials {
		names = append(names, c.Env)
	}
	file, err := readEnvFile(envFile, names)
	if err != nil {
		return nil, err
	}
	for _, k := range []string{idEnv, secretEnv, "TF_VAR_nodes_r2_access_key_id", "TF_VAR_nodes_r2_secret_access_key"} {
		if strings.TrimSpace(os.Getenv(k)) == "" && file[k] != "" {
			os.Setenv(k, file[k])
		}
	}
	id, secret := strings.TrimSpace(os.Getenv(idEnv)), strings.TrimSpace(os.Getenv(secretEnv))
	if id == "" || secret == "" {
		return nil, fmt.Errorf("publishing keys needs %s and %s; devnetctl init asks for them", idEnv, secretEnv)
	}
	return &s3.Client{Endpoint: r2Endpoint, Bucket: "ethereum-devnets-networks", Region: "auto", AccessKey: id, SecretKey: secret}, nil
}
