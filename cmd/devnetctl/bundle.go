package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"filippo.io/age"
	"gopkg.in/yaml.v3"

	"github.com/ethpandaops/ethereum-devnets/internal/bundle"
	"github.com/ethpandaops/ethereum-devnets/internal/genesis"
	"github.com/ethpandaops/ethereum-devnets/internal/keys"
	"github.com/ethpandaops/ethereum-devnets/internal/pqkeys"
	"github.com/ethpandaops/ethereum-devnets/internal/render"
	"github.com/ethpandaops/ethereum-devnets/internal/secrets"
	"github.com/ethpandaops/ethereum-devnets/internal/sign"
	"github.com/ethpandaops/ethereum-devnets/internal/spec"
	"github.com/ethpandaops/ethereum-devnets/internal/upgradoor"
)

type bundleOpts struct {
	out, signingKey, revision, applierDir string
}

// runBundle builds one signed revision of the network under out, laid out as
// in the networks bucket, and a pointer that moves every node to it. CI
// uploads the revision first and the pointer last.
func runBundle(n *spec.Network, d *spec.Defaults, path, dir string, o bundleOpts) error {
	if o.signingKey == "" {
		return errors.New("bundle needs -signing-key or DEVNET_SIGNING_KEY_FILE")
	}
	key, err := sign.LoadKey(o.signingKey)
	if err != nil {
		return err
	}
	inv, in, missing, err := buildInventory(n, d, path, dir)
	if err != nil {
		return err
	}
	if missing != "" {
		return fmt.Errorf("%s: %s", path, missing)
	}
	secretsPath := filepath.Join(filepath.Dir(path), "secrets.sops.yaml")
	all, err := secrets.LoadNetwork(filepath.Dir(path))
	if err != nil {
		return err
	}
	vals, err := secrets.Require(all, secretsPath, "secret_bootnodoor_seed", "secret_upgradoor_seed")
	if err != nil {
		return err
	}
	bootSeed, upSeed := vals[0], []byte(vals[1])

	root := repoRoot(path)
	ansibleDir := filepath.Join(root, "ansible")
	playbook, err := playbookFiles(ansibleDir)
	if err != nil {
		return err
	}
	invYAML, err := yaml.Marshal(inv)
	if err != nil {
		return err
	}
	config := map[string][]byte{"inventory.yaml": append([]byte(fmt.Sprintf(header, "bundle")), invYAML...)}
	if err := addTree(config, filepath.Join(dir, "network-config"), "network-config"); err != nil {
		return fmt.Errorf("%w; run devnetctl genesis", err)
	}
	// The network's ansible/ overrides, which the applier passes to Ansible
	// as a second inventory source. The leak guard below covers them.
	for _, d := range render.OverrideDirs(filepath.Dir(path)) {
		if _, err := os.Stat(d); err == nil {
			if err := addTree(config, d, "ansible/"+filepath.Base(d)); err != nil {
				return err
			}
		}
	}

	// Inputs check the leak guard: every secret, and what CI derives from them.
	leaks := secrets.Values(all)
	hosts := render.Hosts(n, d)
	groups := render.Groups(hosts)
	names := make([]string, 0, len(all))
	for k := range all {
		names = append(names, k)
	}
	varsDirs := append([]string{filepath.Join(ansibleDir, "group_vars")}, render.OverrideDirs(filepath.Dir(path))...)
	refs, err := render.SecretRefs(varsDirs, filepath.Join(ansibleDir, "playbook.yaml"), names)
	if err != nil {
		return err
	}
	chainID := genesis.Derive(n).ChainID
	var validatorKeys []keys.Key
	if n.Genesis.Validators > 0 {
		ids, err := secrets.Identities()
		if err != nil {
			return err
		}
		dir := filepath.Join(o.out, n.Name, "keys")
		if validatorKeys, err = keys.Load(dir, ids); err != nil {
			return fmt.Errorf("%w; run devnetctl keygen", err)
		}
	}
	var pq *pqCaches
	if n.Genesis.PQKeys != "" {
		m, err := secrets.Require(all, secretsPath, "secret_genesis_mnemonic")
		if err != nil {
			return err
		}
		pq = &pqCaches{base: n.Genesis.PQKeys, open: func() (*pqkeys.Set, error) {
			return openPQKeys(context.Background(), n, m[0])
		}}
	}
	published := publishedValidators(o.out, n.Name, sign.PublicKey(key))
	nodeSecrets := map[string][]byte{}
	validatorFiles := map[string]bundle.File{}
	for _, h := range hosts {
		s := render.NodeSecrets(all, refs, append(render.NodeGroups(groups, h.Name), h.Name))
		hk, hc, err := upgradoor.Host(upSeed, n.Name, h.Name)
		if err != nil {
			return fmt.Errorf("%s: secret_upgradoor_seed: %w", secretsPath, err)
		}
		s["upgradoor_agent_host_key"], s["upgradoor_agent_host_cert"] = hk, hc
		leaks = append(leaks, hk)
		s["devnet_leak_canary"] = leakCanary(n.Name)
		s["devnet_secret_values"] = redactValues(s)
		vars, err := yaml.Marshal(unsafeNode(s))
		if err != nil {
			return err
		}
		files := map[string][]byte{"vars.yaml": vars}
		if len(h.Validators) > 0 {
			f, err := validatorsFile(o.out, n.Name, h, in.Hosts[h.Name].AgePublicKey, validatorKeys, published, pq)
			if err != nil {
				return fmt.Errorf("%s: %w", h.Name, err)
			}
			validatorFiles[h.Name] = f
		}
		if h.Bootnode {
			k := genesis.BootnodeKey(bootSeed, chainID, h.Name)
			files["files/bootnodoor.key"] = []byte(k)
			leaks = append(leaks, k)
		}
		enc, err := encryptTar(files, in.Hosts[h.Name].AgePublicKey)
		if err != nil {
			return fmt.Errorf("%s: %w", h.Name, err)
		}
		nodeSecrets[h.Name] = enc
	}
	// Everything outside secrets.age is readable by every node, so none of it
	// may hold a secret. Short values, such as a registry username, would
	// match by chance, so only values of 16 characters or more count.
	for name, b := range config {
		for _, v := range leaks {
			if len(v) >= 16 && bytes.Contains(b, []byte(v)) {
				return fmt.Errorf("refusing to publish: %s in config.tar.gz contains a secret value", name)
			}
		}
	}

	rev := o.revision
	if rev == "" {
		rev = time.Now().UTC().Format("20060102T150405Z")
	}
	prefix := bundle.Prefix(n.Name, rev)
	if _, err := os.Stat(filepath.Join(o.out, prefix)); err == nil {
		return fmt.Errorf("%s: revision exists", filepath.Join(o.out, prefix))
	}
	m := bundle.Manifest{Network: n.Name, Revision: rev, Nodes: map[string]bundle.File{}, Validators: validatorFiles}
	put := func(key string, b []byte) (bundle.File, error) {
		p := filepath.Join(o.out, key)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			return bundle.File{}, err
		}
		return bundle.File{Key: key, SHA256: bundle.Hash(b)}, os.WriteFile(p, b, 0o644)
	}
	pb, err := bundle.Tar(playbook)
	if err != nil {
		return err
	}
	if m.Playbook, err = put(prefix+"playbook.tar.gz", pb); err != nil {
		return err
	}
	cfg, err := bundle.Tar(config)
	if err != nil {
		return err
	}
	if m.Config, err = put(prefix+"config.tar.gz", cfg); err != nil {
		return err
	}
	for name, b := range nodeSecrets {
		if m.Nodes[name], err = put(prefix+"nodes/"+name+"/secrets.age", b); err != nil {
			return err
		}
	}
	// Nodes replace their applier with these builds. The keys are named by
	// hash, so an unchanged build is not uploaded or downloaded again.
	if o.applierDir != "" {
		m.Applier = map[string]bundle.File{}
		for _, arch := range []string{"amd64", "arm64"} {
			b, err := os.ReadFile(filepath.Join(o.applierDir, "devnet-applier-linux-"+arch))
			if err != nil {
				return err
			}
			if m.Applier[arch], err = put(bundle.ApplierKey(n.Name, bundle.Hash(b), arch), b); err != nil {
				return err
			}
		}
	}
	sealed, err := sign.Seal(key, "manifest", m)
	if err != nil {
		return err
	}
	if _, err := put(bundle.ManifestKey(n.Name, rev), sealed); err != nil {
		return err
	}
	ptr, err := sign.Seal(key, "pointer", bundle.Pointer{Network: n.Name, Serial: time.Now().Unix(), Revision: rev})
	if err != nil {
		return err
	}
	if _, err := put(bundle.PointerKey(n.Name), ptr); err != nil {
		return err
	}
	fmt.Printf("%s: revision %s, %d nodes, playbook %s, config %s\n", filepath.Join(o.out, n.Name), rev, len(nodeSecrets), m.Playbook.SHA256[:12], m.Config.SHA256[:12])
	return nil
}

// publishedValidators maps each validators file the published revisions
// list to its SHA-256, read from the pointer and manifests sync pull put in
// out, after checking their signatures against publicKey. Anyone with write
// access to the bucket could replace a validators file, and anyone can
// encrypt one to a node's public age key, so only files CI signed earlier
// are reused. Without a pointer that verifies, bundle rebuilds every file.
func publishedValidators(out, network, publicKey string) map[string]string {
	files := map[string]string{}
	raw, err := os.ReadFile(filepath.Join(out, bundle.PointerKey(network)))
	if err != nil {
		return files
	}
	var p bundle.Pointer
	if err := sign.Open(publicKey, "pointer", raw, &p); err != nil || p.Network != network {
		fmt.Fprintf(os.Stderr, "%s: published pointer doesn't verify (%v); rebuilding every validators file\n", network, err)
		return files
	}
	revs := map[string]bool{p.Revision: true}
	for _, r := range p.Nodes {
		revs[r] = true
	}
	for rev := range revs {
		raw, err := os.ReadFile(filepath.Join(out, bundle.ManifestKey(network, rev)))
		if err != nil {
			continue
		}
		var m bundle.Manifest
		if err := sign.Open(publicKey, "manifest", raw, &m); err != nil || m.Network != network || m.Revision != rev {
			fmt.Fprintf(os.Stderr, "%s: manifest of revision %s doesn't verify (%v); rebuilding its validators files\n", network, rev, err)
			continue
		}
		for _, f := range m.Validators {
			files[f.Key] = f.SHA256
		}
	}
	return files
}

// pqCaches cuts nodes' cache records from a network's key set, opening it
// only when a validators file has to be built, so a deploy that reuses every
// node's file needs no PQ keys token.
type pqCaches struct {
	base string
	open func() (*pqkeys.Set, error)
	set  *pqkeys.Set
}

// add puts the cache records of validators in ranges into files, a client's
// key layout: beside each keystore, or for a key set from before ERC-8519
// had caches per key, for the applier's sparse files.
func (p *pqCaches) add(files map[string][]byte, ranges []spec.Range) error {
	if p.set == nil {
		set, err := p.open()
		if err != nil {
			return err
		}
		p.set = set
	}
	if spec.PQKeyCaches(p.base) {
		caches, err := p.set.KeyCaches(context.Background(), ranges)
		if err != nil {
			return err
		}
		addKeyCaches(files, caches)
		return nil
	}
	caches, err := p.set.Caches(context.Background(), ranges)
	if err != nil {
		return err
	}
	for name, b := range caches {
		files[bundle.PQCachePrefix+name] = b
	}
	return nil
}

// addKeyCaches names each key's caches after its keystore, as ERC-8519 does:
// keys/<pubkey>/voting-keystore.json or teku-keys/<pubkey>.json.
func addKeyCaches(files map[string][]byte, caches map[string]pqkeys.KeyCache) {
	add := map[string][]byte{}
	for name := range files {
		keystore, ok := strings.CutSuffix(name, ".json")
		if !ok {
			continue
		}
		if parts := strings.Split(keystore, "/"); len(parts) > 1 {
			if c, ok := caches[parts[1]]; ok {
				add[keystore+".xmsscache"], add[keystore+".vrfcache"] = c.XMSS, c.VRF
			}
		}
	}
	maps.Copy(files, add)
}

// validatorsFile writes the node's validator keys, laid out for its client
// and encrypted to it, to <out>/<network>/validators/<sha>.age, unless that
// file is already there with the hash a published manifest gives it: sha
// covers everything that decides the content, so an unchanged node keeps its
// file and doesn't download its keys again. CI syncs the bucket's
// validators/ prefix into out before bundling.
//
// On a network with a key set (pq set), the file also holds the node's
// validators' cache records: beside the keystores, or for a key set from
// before ERC-8519 had caches per key, under pq-cache/<file>@<offset>, which
// the applier writes into sparse files outside the keys. They aren't secret,
// but they are large, and this way they move with the keys.
func validatorsFile(out, network string, h render.Host, agePub string, all []keys.Key, published map[string]string, pq *pqCaches) (bundle.File, error) {
	sel, err := keys.Select(all, h.Validators)
	if err != nil {
		return bundle.File{}, err
	}
	id := sha256.New()
	fmt.Fprintf(id, "validators-v1\n%s\n%s\n%s\n", agePub, h.CL, h.Keyrange)
	if pq != nil {
		fmt.Fprintf(id, "pq %s\n", pq.base)
	}
	for _, k := range sel {
		fmt.Fprintln(id, k.Pubkey)
	}
	key := bundle.ValidatorsKey(network, hex.EncodeToString(id.Sum(nil)))
	p := filepath.Join(out, key)
	if b, err := os.ReadFile(p); err == nil && published[key] == bundle.Hash(b) {
		return bundle.File{Key: key, SHA256: published[key]}, nil
	}
	layout, err := keys.Layout(h.CL, all, h.Validators, pq != nil)
	if err != nil {
		return bundle.File{}, err
	}
	if pq != nil {
		if err := pq.add(layout, h.Validators); err != nil {
			return bundle.File{}, err
		}
	}
	enc, err := encryptTar(layout, agePub)
	if err != nil {
		return bundle.File{}, err
	}
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		return bundle.File{}, err
	}
	if err := os.WriteFile(p, enc, 0o644); err != nil {
		return bundle.File{}, err
	}
	return bundle.File{Key: key, SHA256: bundle.Hash(enc)}, nil
}

// encryptTar packs files and encrypts them to one node's age public key.
func encryptTar(files map[string][]byte, agePub string) ([]byte, error) {
	plain, err := bundle.Tar(files)
	if err != nil {
		return nil, err
	}
	r, err := age.ParseHybridRecipient(agePub)
	if err != nil {
		return nil, fmt.Errorf("infra.json: age_public_key: %w", err)
	}
	var enc bytes.Buffer
	w, err := age.Encrypt(&enc, r)
	if err != nil {
		return nil, err
	}
	w.Write(plain)
	if err := w.Close(); err != nil {
		return nil, err
	}
	return enc.Bytes(), nil
}

// sharedVarsDir is where the playbook tarball holds the shared group_vars.
// Next to playbook.yaml, as "group_vars", Ansible would also load them as
// playbook group_vars, which outrank every inventory's group_vars and so a
// network's ansible/ overrides; the applier links them next to the
// inventory instead.
const sharedVarsDir = "inventory_group_vars"

// playbookFiles are the node playbook, the shared group_vars, an ansible.cfg, and
// the roles and collections requirements.lock.yaml pins, installed here so
// nodes never reach Galaxy or GitHub. The playbook must pass check-roles
// against exactly the collection it ships with.
func playbookFiles(ansibleDir string) (map[string][]byte, error) {
	work, err := os.MkdirTemp("", "devnetctl-bundle-")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(work)
	lock := filepath.Join(ansibleDir, "requirements.lock.yaml")
	// The lock lists every dependency. Without --no-deps, one missing from it
	// would come from Galaxy, unpinned.
	for _, args := range [][]string{
		{"collection", "install", "--no-deps", "-r", lock, "-p", filepath.Join(work, "collections")},
		{"role", "install", "--no-deps", "-r", lock, "-p", filepath.Join(work, "roles")},
	} {
		cmd := exec.Command("ansible-galaxy", args...)
		cmd.Stdout, cmd.Stderr = os.Stderr, os.Stderr
		if err := cmd.Run(); err != nil {
			return nil, fmt.Errorf("ansible-galaxy %s: %w", strings.Join(args[:2], " "), err)
		}
	}
	coll := filepath.Join(work, "collections", "ansible_collections", "ethpandaops", "general")
	if err := render.CheckRoles(filepath.Join(ansibleDir, "playbook.yaml"), coll); err != nil {
		return nil, err
	}
	files := map[string][]byte{"ansible.cfg": []byte(ansibleCfg)}
	raw, err := os.ReadFile(filepath.Join(ansibleDir, "playbook.yaml"))
	if err != nil {
		return nil, err
	}
	files["playbook.yaml"] = raw
	for src, dst := range map[string]string{
		filepath.Join(ansibleDir, "group_vars"): sharedVarsDir,
		filepath.Join(work, "collections"):      "collections",
		filepath.Join(work, "roles"):            "roles",
	} {
		if err := addTree(files, src, dst); err != nil {
			return nil, err
		}
	}
	return files, nil
}

// ansibleCfg is read by the applier's local run, which sets ANSIBLE_CONFIG.
// Relative paths in it resolve against its own directory.
// no_target_syslog stops every module from logging its arguments to the
// node's journal, which would put secrets there in plain text, such as a
// container's environment.
const ansibleCfg = `[defaults]
collections_path = ./collections
roles_path = ./roles
interpreter_python = /usr/bin/python3
retry_files_enabled = False
host_key_checking = False
no_target_syslog = True
`

// addTree adds every regular file under src to files, at dst plus its path
// relative to src. Symlinks to files are followed; caches, VCS dirs, the
// collections' test suites, and Galaxy's install stamps are left out.
func addTree(files map[string][]byte, src, dst string) error {
	return filepath.WalkDir(src, func(p string, e fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if e.IsDir() {
			if e.Name() == "__pycache__" || e.Name() == ".git" || e.Name() == "tests" {
				return filepath.SkipDir
			}
			return nil
		}
		st, err := os.Stat(p)
		// Galaxy stamps each role with its install time, which would change
		// the tarball's hash on every build.
		if err != nil || !st.Mode().IsRegular() || e.Name() == ".galaxy_install_info" {
			return nil
		}
		rel, _ := filepath.Rel(src, p)
		b, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		files[filepath.ToSlash(filepath.Join(dst, rel))] = b
		return nil
	})
}

// unsafeNode encodes v as YAML with every string tagged !unsafe, so a
// password that happens to contain {{ is never templated.
func unsafeNode(v any) *yaml.Node {
	switch x := v.(type) {
	case string:
		return &yaml.Node{Kind: yaml.ScalarNode, Tag: "!unsafe", Value: x}
	case map[string]any:
		n := &yaml.Node{Kind: yaml.MappingNode}
		keys := make([]string, 0, len(x))
		for k := range x {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			n.Content = append(n.Content, &yaml.Node{Kind: yaml.ScalarNode, Value: k}, unsafeNode(x[k]))
		}
		return n
	case []any:
		n := &yaml.Node{Kind: yaml.SequenceNode}
		for _, e := range x {
			n.Content = append(n.Content, unsafeNode(e))
		}
		return n
	}
	var n yaml.Node
	n.Encode(v)
	return &n
}

// runSigningKey creates a signing key at path unless one is there, and prints
// its public key, which nodes pin through signing_public_key.
func runSigningKey(path string) error {
	if _, err := os.Stat(path); os.IsNotExist(err) {
		seed := make([]byte, 32)
		rand.Read(seed)
		f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
		if err != nil {
			return err
		}
		fmt.Fprintln(f, hex.EncodeToString(seed))
		if err := f.Close(); err != nil {
			return err
		}
	}
	k, err := sign.LoadKey(path)
	if err != nil {
		return err
	}
	fmt.Println(sign.PublicKey(k))
	return nil
}

// leakCanary is the network's fake secret. It reaches each node like a real
// one, a container prints it, and Vector must redact it, so any shipped log
// line holding "leakcanary-" means redaction broke. It isn't secret: the
// value only has to be unique.
func leakCanary(network string) string {
	h := sha256.Sum256([]byte("leak-canary:" + network))
	return "leakcanary-" + hex.EncodeToString(h[:12])
}

// redactValues are the lines of every secret value a node holds, canary
// included, for Vector to mask in its logs before shipping them. Like the
// leak guard, only lines of 16 characters or more count; shorter ones, such
// as a registry username, would mask ordinary text. The values go into
// Vector's config as a VRL array inside a TOML literal string, so only
// printable ASCII without three single quotes in a row qualifies.
func redactValues(s map[string]any) []any {
	seen := map[string]bool{}
	for _, v := range secrets.Values(s) {
		for _, line := range strings.Split(v, "\n") {
			line = strings.TrimSpace(line)
			if len(line) < 16 || strings.Contains(line, "'''") || strings.IndexFunc(line, func(r rune) bool { return r < 0x20 || r > 0x7e }) >= 0 {
				continue
			}
			seen[line] = true
		}
	}
	keys := make([]string, 0, len(seen))
	for k := range seen {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	out := make([]any, len(keys))
	for i, k := range keys {
		out[i] = k
	}
	return out
}
