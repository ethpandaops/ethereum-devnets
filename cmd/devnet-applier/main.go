// Command devnet-applier runs on every node. It polls the network's signed
// pointer, fetches the revision the pointer names for this node, checks it
// against the signed manifest, decrypts the node's secrets into a tmpfs, and
// runs the node playbook on the node itself. A failed run retries with
// jittered exponential backoff, forever; a new revision resets the backoff.
//
//	devnet-applier                    run until stopped (devnet-applier.service)
//	devnet-applier -once              one attempt, for tests; exits non-zero on failure
//	devnet-applier decrypt-secrets    decrypt the last applied secrets (devnet-secrets.service, at boot)
//	devnet-applier busy               upgradoor busy check: exit 1 while applying or rebooting
//	devnet-applier check              upgradoor health check: exit 1 when failed or stalled
//
// It never prints a secret: Ansible's output goes to the local journal only,
// and its own messages name files and hashes, not contents. What it is doing
// goes to /var/lib/devnet/status.json and, as metrics for node_exporter's
// textfile collector, /var/lib/devnet/metrics/devnet_applier.prom.
package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"math/rand/v2"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"time"

	"filippo.io/age"

	"github.com/ethpandaops/ethereum-devnets/internal/bundle"
	"github.com/ethpandaops/ethereum-devnets/internal/nodekey"
	"github.com/ethpandaops/ethereum-devnets/internal/s3"
	"github.com/ethpandaops/ethereum-devnets/internal/sign"
)

// Paths on the node. The rendered inventory points at the same places
// (render.NodeNetworkConfigDir, render.NodeValidatorKeysDir,
// render.NodePQKeysDir).
const (
	stateDir      = "/var/lib/devnet"
	secretsDir    = "/run/devnet/secrets"
	ageSeedFile   = "/etc/devnet/age-seed"
	rebootMarker  = stateDir + "/reboot-requested"
	secretsCopy   = stateDir + "/secrets.age"
	playbookDir   = stateDir + "/playbook"
	configDir     = stateDir + "/bundle"
	inventoryDir  = stateDir + "/inventory"
	overridesDir  = stateDir + "/inventory-overrides"
	validatorsDir = stateDir + "/validator_keys"
	validatorsSHA = stateDir + "/validator_keys.sha256"
	pqKeysDir     = stateDir + "/pq_keys"
	stateFile     = stateDir + "/applier.json"
	maxBackoff    = 30 * time.Minute
	maxObjectSize = 512 << 20
)

// pollInterval is how often an idle node checks the pointer, on average.
var pollInterval = 30 * time.Second

type config struct {
	network, node, signingKey string
	bucket                    *s3.Client
}

// state is what the applier last did, kept across restarts and reboots.
type state struct {
	Serial  int64  `json:"serial"`
	Applied string `json:"applied"`
}

func main() {
	log.SetFlags(0)
	if len(os.Args) > 1 && (os.Args[1] == "busy" || os.Args[1] == "check") {
		b, err := os.ReadFile(statusFile)
		if msg, bad := judgeStatus(os.Args[1], b, err, time.Now()); bad {
			fmt.Println(msg)
			os.Exit(1)
		}
		return
	}
	if len(os.Args) > 1 && os.Args[1] == "decrypt-secrets" {
		if err := decryptSecrets(); err != nil {
			log.Fatal(err)
		}
		return
	}
	once := flag.Bool("once", false, "make one attempt and exit")
	flag.Parse()
	cfg, err := load()
	if err != nil {
		log.Fatal(err)
	}
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, syscall.SIGINT)
	defer stop()
	initStatus(cfg.network, cfg.node)

	failures := 0
	for {
		wait, rev, err := step(ctx, cfg)
		if ctx.Err() != nil {
			return
		}
		if err != nil {
			failures++
			wait = backoff(failures)
			log.Printf("attempt %d failed: %v; retrying in %s", failures, err, wait.Round(time.Second))
			next := time.Now().Add(wait).UTC().Truncate(time.Second)
			updateStatus(func(s *status) {
				s.Phase, s.Attempt, s.NextRetry, s.Error = phaseFailed, failures, next, truncate(err.Error(), 300)
				if errors.Is(err, errNotInRevision) {
					s.Phase, s.Task = phaseWaiting, ""
				}
			})
		} else {
			failures = 0
		}
		if *once {
			if err != nil {
				os.Exit(1)
			}
			return
		}
		if err != nil && rev != "" {
			// A fix shouldn't wait out the backoff: a new revision ends it.
			if newRevision(ctx, cfg, rev, wait) {
				failures = 0
			}
			continue
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(wait):
		}
	}
}

// newRevision waits up to wait, polling the pointer as an idle node does,
// and reports whether it named a revision for this node other than failed.
// A pointer it can't read just keeps it waiting.
func newRevision(ctx context.Context, c *config, failed string, wait time.Duration) bool {
	deadline := time.Now().Add(wait)
	for {
		left := time.Until(deadline)
		if left <= 0 {
			return false
		}
		select {
		case <-ctx.Done():
			return false
		case <-time.After(min(left, pollInterval/2+rand.N(pollInterval))):
		}
		// Waiting out a backoff is still a live applier, not a silent one.
		updateStatus(func(*status) {})
		p, err := readPointer(ctx, c)
		if err != nil || p == nil {
			continue
		}
		if rev := p.For(c.node); rev != failed {
			log.Printf("revision %s replaces failed revision %s; retrying now", rev, failed)
			return true
		}
	}
}

// readPointer fetches and verifies the network's pointer. It returns nil
// before CI has published one.
func readPointer(ctx context.Context, c *config) (*bundle.Pointer, error) {
	raw, err := c.bucket.Get(ctx, bundle.PointerKey(c.network), 1<<20)
	if errors.Is(err, s3.ErrNotFound) {
		return nil, nil
	} else if err != nil {
		return nil, err
	}
	var p bundle.Pointer
	if err := sign.Open(c.signingKey, "pointer", raw, &p); err != nil {
		return nil, err
	}
	if p.Network != c.network {
		return nil, fmt.Errorf("pointer is for %s, not %s", p.Network, c.network)
	}
	if st := readState(); p.Serial < st.Serial {
		return nil, fmt.Errorf("pointer serial %d is older than %d, which this node already saw", p.Serial, st.Serial)
	}
	return &p, nil
}

func load() (*config, error) {
	get := func(k string) string { return strings.TrimSpace(os.Getenv(k)) }
	c := &config{network: get("DEVNET_NETWORK"), node: get("DEVNET_NODE"), signingKey: get("DEVNET_SIGNING_PUBLIC_KEY")}
	c.bucket = &s3.Client{
		Endpoint: get("DEVNET_R2_ENDPOINT"), Bucket: get("DEVNET_BUCKET"), Region: "auto",
		AccessKey: get("AWS_ACCESS_KEY_ID"), SecretKey: get("AWS_SECRET_ACCESS_KEY"),
	}
	var missing []string
	for k, v := range map[string]string{
		"DEVNET_NETWORK": c.network, "DEVNET_NODE": c.node, "DEVNET_SIGNING_PUBLIC_KEY": c.signingKey,
		"DEVNET_R2_ENDPOINT": c.bucket.Endpoint, "DEVNET_BUCKET": c.bucket.Bucket,
		"AWS_ACCESS_KEY_ID": c.bucket.AccessKey, "AWS_SECRET_ACCESS_KEY": c.bucket.SecretKey,
	} {
		if v == "" {
			missing = append(missing, k)
		}
	}
	if len(missing) > 0 {
		return nil, fmt.Errorf("missing %s", strings.Join(missing, ", "))
	}
	return c, nil
}

// backoff is about 1, 2, 4, 8 minutes and so on up to 30, each spread by
// ±50% so a thousand nodes that failed together don't retry together.
func backoff(failures int) time.Duration {
	d := time.Minute << min(failures-1, 5)
	d = min(d, maxBackoff)
	return d/2 + rand.N(d)
}

// step makes one attempt and says how long to wait before the next. On a
// failure it also returns the revision it tried, if it got that far.
func step(ctx context.Context, c *config) (time.Duration, string, error) {
	idle := pollInterval/2 + rand.N(pollInterval)
	st := readState()
	p, err := readPointer(ctx, c)
	if err != nil {
		return 0, "", err
	}
	if p == nil {
		log.Printf("no pointer for %s yet", c.network)
		updateStatus(func(s *status) { s.Phase = phaseWaiting })
		return idle, "", nil
	}
	rev := p.For(c.node)
	if rev == st.Applied {
		if p.Serial != st.Serial {
			st.Serial = p.Serial
			writeState(st)
		}
		updateStatus(func(s *status) {
			if s.Phase != phaseIdle || s.Desired != rev {
				s.Phase, s.Desired, s.Applied, s.Attempt, s.Error, s.NextRetry = phaseIdle, rev, rev, 0, "", time.Time{}
			}
		})
		return idle, "", nil
	}
	log.Printf("applying revision %s (pointer %d, last applied %q)", rev, p.Serial, st.Applied)
	updateStatus(func(s *status) {
		if s.Desired != rev {
			// A new revision starts counting again.
			s.Attempt = 0
		}
		s.Phase, s.Desired, s.Task, s.Error, s.NextRetry = phaseApplying, rev, "", "", time.Time{}
		s.TaskNumber, s.TaskTotal = 0, s.LastRunTasks
		s.StartedAt = time.Now().UTC().Truncate(time.Second)
	})
	started := time.Now()
	stop := heartbeat()
	err = apply(ctx, c, rev, st.Applied == "")
	stop()
	took := int(time.Since(started).Round(time.Second).Seconds())
	if err != nil {
		// A run cut short by a stop or a reboot didn't end; the next one times itself.
		if ctx.Err() == nil {
			updateStatus(func(s *status) { s.LastRunSeconds = took })
		}
		return 0, rev, err
	}
	writeState(state{Serial: p.Serial, Applied: rev})
	log.Printf("applied revision %s", rev)
	updateStatus(func(s *status) {
		s.Phase, s.Applied, s.Task, s.Attempt, s.Error, s.LastRunSeconds = phaseIdle, rev, "", 0, "", took
		if s.TaskNumber > 0 {
			s.LastRunTasks = s.TaskNumber
		}
		s.TaskNumber, s.TaskTotal = 0, 0
		s.LastSuccess = time.Now().UTC().Truncate(time.Second)
	})
	return idle, "", nil
}

// heartbeat rewrites the status every minute until stop is called. One task
// can run for many minutes, such as apt retrying a broken mirror, and without
// it the node would look like its applier had died: silent to devnetctl
// status, stale to upgradoor's busy and health checks.
func heartbeat() (stop func()) {
	done := make(chan struct{})
	go func() {
		t := time.NewTicker(time.Minute)
		defer t.Stop()
		for {
			select {
			case <-done:
				return
			case <-t.C:
				updateStatus(func(*status) {})
			}
		}
	}()
	return func() { close(done) }
}

// apply runs revision rev. first is true until the node completes a run.
func apply(ctx context.Context, c *config, rev string, first bool) error {
	raw, err := c.bucket.Get(ctx, bundle.ManifestKey(c.network, rev), 16<<20)
	if err != nil {
		return err
	}
	var m bundle.Manifest
	if err := sign.Open(c.signingKey, "manifest", raw, &m); err != nil {
		return err
	}
	if m.Network != c.network || m.Revision != rev {
		return fmt.Errorf("manifest is for %s revision %s, not %s revision %s", m.Network, m.Revision, c.network, rev)
	}
	if err := selfUpdate(ctx, c, m.Applier[runtime.GOARCH]); err != nil {
		return err
	}
	sf, ok := m.Nodes[c.node]
	if !ok {
		return fmt.Errorf("revision %s has no secrets for %s: %w", rev, c.node, errNotInRevision)
	}
	pb, err := fetch(ctx, c, m.Playbook)
	if err != nil {
		return err
	}
	cfg, err := fetch(ctx, c, m.Config)
	if err != nil {
		return err
	}
	sec, err := fetch(ctx, c, sf)
	if err != nil {
		return err
	}
	if err := unpack(pb, playbookDir); err != nil {
		return err
	}
	if err := unpack(cfg, configDir); err != nil {
		return err
	}
	if err := writeAtomic(secretsCopy, sec, 0o600); err != nil {
		return err
	}
	if err := decryptSecrets(); err != nil {
		return err
	}
	if err := applyValidators(ctx, c, m.Validators[c.node]); err != nil {
		return err
	}
	if err := ensureAnsible(ctx); err != nil {
		return err
	}
	runErr := runPlaybook(ctx, c.node, first)
	// The first run's OS upgrade stops the playbook when it needs a reboot;
	// nothing runs on the node yet, so rebooting now disrupts nothing.
	if _, err := os.Stat(rebootMarker); err == nil {
		os.Remove(rebootMarker)
		log.Printf("the first upgrade needs a reboot; rebooting")
		updateStatus(func(s *status) { s.Phase, s.Task = phaseRebooting, "" })
		if os.Getenv("DEVNET_APPLIER_NO_REBOOT") != "" {
			return errors.New("reboot requested; DEVNET_APPLIER_NO_REBOOT is set")
		}
		exec.Command("systemctl", "reboot").Run()
		<-ctx.Done()
		return ctx.Err()
	}
	return runErr
}

// selfUpdate replaces this binary with the build f names, when it differs,
// and re-executes it, so the new applier applies the revision. With no f,
// the revision was bundled without an applier and this one stays.
func selfUpdate(ctx context.Context, c *config, f bundle.File) error {
	if f.Key == "" {
		return nil
	}
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	if cur, err := os.ReadFile(exe); err == nil && bundle.Hash(cur) == f.SHA256 {
		return nil
	}
	b, err := c.bucket.Get(ctx, f.Key, maxObjectSize)
	if err != nil {
		return err
	}
	if err := bundle.Check(f, b); err != nil {
		return err
	}
	if err := writeAtomic(exe, b, 0o755); err != nil {
		return err
	}
	log.Printf("updated applier to %s; restarting", f.SHA256[:12])
	return syscall.Exec(exe, os.Args, os.Environ())
}

// fetch returns a file the manifest lists, from the local cache when it has
// it, so an unchanged playbook isn't downloaded again.
func fetch(ctx context.Context, c *config, f bundle.File) ([]byte, error) {
	cache := filepath.Join(stateDir, "cache", f.SHA256)
	if b, err := os.ReadFile(cache); err == nil && bundle.Check(f, b) == nil {
		return b, nil
	}
	b, err := c.bucket.Get(ctx, f.Key, maxObjectSize)
	if err != nil {
		return nil, err
	}
	if err := bundle.Check(f, b); err != nil {
		return nil, err
	}
	// Keep only what this revision uses.
	old, _ := filepath.Glob(filepath.Join(stateDir, "cache", "*"))
	if len(old) > 8 {
		for _, o := range old {
			os.Remove(o)
		}
	}
	os.MkdirAll(filepath.Dir(cache), 0o700)
	writeAtomic(cache, b, 0o600)
	return b, nil
}

// applyValidators makes validatorsDir hold the keys f names, downloading and
// decrypting them only when they changed since the last revision; with no
// f, the node runs no validators and the directory goes. The keys bypass the
// cache: they are large and change only when validators move.
func applyValidators(ctx context.Context, c *config, f bundle.File) error {
	if f.Key == "" {
		os.Remove(validatorsSHA)
		os.RemoveAll(pqKeysDir)
		return os.RemoveAll(validatorsDir)
	}
	if b, err := os.ReadFile(validatorsSHA); err == nil && strings.TrimSpace(string(b)) == f.SHA256 {
		if _, err := os.Stat(validatorsDir); err == nil {
			return nil
		}
	}
	enc, err := c.bucket.Get(ctx, f.Key, maxObjectSize)
	if err != nil {
		return err
	}
	if err := bundle.Check(f, enc); err != nil {
		return err
	}
	files, err := decryptTar(enc)
	if err != nil {
		return fmt.Errorf("%s: %w", f.Key, err)
	}
	if err := writePQCaches(pqKeysDir, files); err != nil {
		return fmt.Errorf("%s: %w", f.Key, err)
	}
	tmp := validatorsDir + ".new"
	os.RemoveAll(tmp)
	if err := os.MkdirAll(tmp, 0o700); err != nil {
		return err
	}
	for name, b := range files {
		if strings.HasPrefix(name, bundle.PQCachePrefix) {
			continue
		}
		p := filepath.Join(tmp, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
			return err
		}
		if err := os.WriteFile(p, b, 0o600); err != nil {
			return err
		}
	}
	os.RemoveAll(validatorsDir)
	if err := os.Rename(tmp, validatorsDir); err != nil {
		return err
	}
	log.Printf("validator keys: %d files from %s", len(files), f.Key)
	return writeAtomic(validatorsSHA, []byte(f.SHA256+"\n"), 0o600)
}

// writePQCaches writes the post-quantum cache records among a validators
// file's entries into sparse files in dir, each at the offsets it names, so
// a node holding validators 1,000 to 1,400 stores only their records while
// clients read the file as the whole key set's. Each file is replaced in
// place by a rename, so a client's mount of dir sees the new one on its next
// start, and files the entries no longer name go. The records aren't
// secret: dir is readable by the clients' users. Without records, as on
// every BLS network, dir goes.
func writePQCaches(dir string, files map[string][]byte) error {
	runs := map[string]map[int64][]byte{}
	for name, b := range files {
		if !strings.HasPrefix(name, bundle.PQCachePrefix) {
			continue
		}
		file, off, ok := bundle.ParsePQCache(name)
		if !ok {
			return fmt.Errorf("unexpected %s", name)
		}
		if runs[file] == nil {
			runs[file] = map[int64][]byte{}
		}
		runs[file][off] = b
	}
	if len(runs) == 0 {
		return os.RemoveAll(dir)
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	os.Chmod(dir, 0o755)
	for file, parts := range runs {
		tmp := filepath.Join(dir, file+".tmp")
		w, err := os.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o644)
		if err != nil {
			return err
		}
		for off, b := range parts {
			if _, err := w.WriteAt(b, off); err != nil {
				w.Close()
				return err
			}
		}
		if err := errors.Join(w.Sync(), w.Close(), os.Chmod(tmp, 0o644)); err != nil {
			return err
		}
		if err := os.Rename(tmp, filepath.Join(dir, file)); err != nil {
			return err
		}
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return err
	}
	for _, e := range entries {
		if runs[e.Name()] == nil {
			os.RemoveAll(filepath.Join(dir, e.Name()))
		}
	}
	return nil
}

// decryptTar decrypts a tarball encrypted to this node's age key.
func decryptTar(enc []byte) (map[string][]byte, error) {
	seed, err := os.ReadFile(ageSeedFile)
	if err != nil {
		return nil, err
	}
	id, err := nodekey.Identity(string(seed))
	if err != nil {
		return nil, fmt.Errorf("%s: %w", ageSeedFile, err)
	}
	r, err := age.Decrypt(bytes.NewReader(enc), id)
	if err != nil {
		return nil, err
	}
	plain, err := io.ReadAll(r)
	if err != nil {
		return nil, err
	}
	return bundle.Untar(plain)
}

// unpack replaces dir with the tarball's contents.
func unpack(tarball []byte, dir string) error {
	files, err := bundle.Untar(tarball)
	if err != nil {
		return err
	}
	tmp := dir + ".new"
	os.RemoveAll(tmp)
	for name, b := range files {
		p := filepath.Join(tmp, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			return err
		}
		mode := os.FileMode(0o644)
		if strings.HasSuffix(name, ".sh") {
			mode = 0o755
		}
		if err := os.WriteFile(p, b, mode); err != nil {
			return err
		}
	}
	os.RemoveAll(dir + ".old")
	os.Rename(dir, dir+".old")
	if err := os.Rename(tmp, dir); err != nil {
		return err
	}
	return os.RemoveAll(dir + ".old")
}

// decryptSecrets decrypts the last fetched secrets.age into the secrets
// tmpfs: vars.yaml for the playbook, and files/<path> at <path>, where
// containers mount them. /run empties on reboot, so devnet-secrets.service
// runs this before Docker starts.
func decryptSecrets() error {
	enc, err := os.ReadFile(secretsCopy)
	if errors.Is(err, os.ErrNotExist) {
		log.Printf("no secrets applied yet")
		return nil
	} else if err != nil {
		return err
	}
	files, err := decryptTar(enc)
	if err != nil {
		return fmt.Errorf("%s: %w", secretsCopy, err)
	}
	if err := os.MkdirAll(secretsDir, 0o700); err != nil {
		return err
	}
	os.Chmod(secretsDir, 0o700)
	for name, b := range files {
		dest, mode := filepath.Join(secretsDir, "vars.yaml"), os.FileMode(0o400)
		if name != "vars.yaml" {
			rel, ok := strings.CutPrefix(name, "files/")
			if !ok {
				return fmt.Errorf("%s: unexpected %s", secretsCopy, name)
			}
			// Containers run as their own users and mount single files; the
			// directory's 0700 keeps other users on the host out.
			dest, mode = filepath.Join(secretsDir, filepath.FromSlash(rel)), 0o444
		}
		if err := os.MkdirAll(filepath.Dir(dest), 0o700); err != nil {
			return err
		}
		if err := writeAtomic(dest, b, mode); err != nil {
			return err
		}
	}
	return nil
}

// ensureAnsible installs Debian's ansible-core on first use. apt retries
// each request (cloud-init sets Acquire::Retries); a failure here backs off
// like any other.
func ensureAnsible(ctx context.Context) error {
	if _, err := exec.LookPath("ansible-playbook"); err == nil {
		return nil
	}
	for _, args := range [][]string{{"update"}, {"install", "-y", "--no-install-recommends", "ansible-core"}} {
		cmd := exec.CommandContext(ctx, "apt-get", args...)
		cmd.Env = append(os.Environ(), "DEBIAN_FRONTEND=noninteractive")
		cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
		if err := cmd.Run(); err != nil {
			return fmt.Errorf("apt-get %s: %w", args[0], err)
		}
	}
	return nil
}

func runPlaybook(ctx context.Context, node string, first bool) error {
	// group_vars next to a playbook apply only to that playbook's own plays,
	// not to bootstrap_server, which it imports from the collection, and
	// outrank every inventory's group_vars. Next to the inventory they apply
	// to every play, as in template-devnets. Two sources list the same
	// inventory: the shared group_vars sit next to the first, the network's
	// ansible/ overrides next to the second, and for the same group the later
	// source wins. The playbook tarball keeps the shared group_vars out of
	// playbookDir's group_vars, or they would outrank the overrides.
	inventory := filepath.Join(configDir, "inventory.yaml")
	for dir, links := range map[string]map[string]string{
		inventoryDir: {
			"inventory.yaml": inventory,
			"group_vars":     filepath.Join(playbookDir, "inventory_group_vars"),
		},
		overridesDir: {
			"inventory.yaml": inventory,
			"group_vars":     filepath.Join(configDir, "ansible", "group_vars"),
			"host_vars":      filepath.Join(configDir, "ansible", "host_vars"),
		},
	} {
		os.MkdirAll(dir, 0o755)
		for name, target := range links {
			link := filepath.Join(dir, name)
			if _, err := os.Stat(target); err != nil {
				// This revision has no such overrides.
				os.Remove(link)
				continue
			}
			if t, err := os.Readlink(link); err != nil || t != target {
				os.Remove(link)
				if err := os.Symlink(target, link); err != nil {
					return err
				}
			}
		}
	}
	args := []string{
		"-i", inventoryDir, "-i", overridesDir,
		"--limit", node, "--connection=local",
		"-e", "@" + filepath.Join(secretsDir, "vars.yaml"),
	}
	// The client roles leave a changed image or command to upgradoor's
	// gated roll. Until the node completes a run it has nothing healthy to
	// protect, and a container that crash-loops on a bad flag would wait for
	// a roll that never comes, so containers take their definition now.
	if first {
		args = append(args, "-e", "upgradoor_deploy=immediate")
	}
	cmd := exec.CommandContext(ctx, "ansible-playbook", append(args, filepath.Join(playbookDir, "playbook.yaml"))...)
	cmd.Dir = playbookDir
	cmd.Env = append(os.Environ(),
		"ANSIBLE_CONFIG="+filepath.Join(playbookDir, "ansible.cfg"),
		"ANSIBLE_COLLECTIONS_PATH="+filepath.Join(playbookDir, "collections"),
		"ANSIBLE_ROLES_PATH="+filepath.Join(playbookDir, "roles"),
		"ANSIBLE_FORCE_COLOR=0",
	)
	// Output stays in the local journal, never shipped: a task without
	// no_log could print a secret. Only task names reach the status.
	cmd.Stdout, cmd.Stderr = &taskWriter{out: os.Stdout}, os.Stderr
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("ansible-playbook: %w", err)
	}
	return nil
}

func readState() state {
	var st state
	if b, err := os.ReadFile(stateFile); err == nil {
		json.Unmarshal(b, &st)
	}
	return st
}

func writeState(st state) {
	b, _ := json.Marshal(st)
	if err := writeAtomic(stateFile, b, 0o644); err != nil {
		log.Printf("saving state: %v", err)
	}
}

func writeAtomic(path string, b []byte, mode os.FileMode) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, b, mode); err != nil {
		return err
	}
	os.Chmod(tmp, mode)
	return os.Rename(tmp, path)
}
