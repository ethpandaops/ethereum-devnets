package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"syscall"

	"golang.org/x/term"

	"github.com/ethpandaops/ethereum-devnets/internal/nodekey"
	"github.com/ethpandaops/ethereum-devnets/internal/render"
)

// infraSchema is the module's "schema" output this devnetctl understands.
const infraSchema = 1

// credentials are what OpenTofu needs, by environment variable. Values set in
// the environment win, as when op run sets them from infra/admin.env; then
// the admin's env file; anything still missing is asked for.
var credentials = []struct{ Env, What string }{
	{"TF_VAR_state_passphrase", "state passphrase (1Password: ethereum-devnets/state-passphrase)"},
	{"AWS_ACCESS_KEY_ID", "R2 state-admin access key ID (ethereum-devnets/r2-state-admin)"},
	{"AWS_SECRET_ACCESS_KEY", "R2 state-admin secret access key (ethereum-devnets/r2-state-admin)"},
	{"TF_VAR_nodes_r2_access_key_id", "R2 networks-nodes access key ID (ethereum-devnets/r2-networks-nodes)"},
	{"TF_VAR_nodes_r2_secret_access_key", "R2 networks-nodes secret access key (ethereum-devnets/r2-networks-nodes)"},
	// Not OpenTofu's: keys publish uploads key batches with it, which up
	// does before it applies.
	{"NETWORKS_R2_ACCESS_KEY_ID", "R2 networks-admin access key ID (ethereum-devnets/r2-networks-admin)"},
	{"NETWORKS_R2_SECRET_ACCESS_KEY", "R2 networks-admin secret access key (ethereum-devnets/r2-networks-admin)"},
	{"DIGITALOCEAN_TOKEN", "your DigitalOcean token"},
	{"HCLOUD_TOKEN", "your Hetzner token for the ethereum-devnets project"},
	{"CLOUDFLARE_API_TOKEN", "your Cloudflare token (DNS Edit, SSL Edit on ethpandaops.io)"},
}

// defaultEnvFile is where devnetctl infra keeps an admin's credentials,
// outside any checkout so it can't be committed.
func defaultEnvFile() string {
	home, _ := os.UserHomeDir()
	return filepath.Join(home, ".config", "ethereum-devnets", "admin.env")
}

// loadCredentials fills in every credential not already in the environment:
// first from envFile, then by asking at a hidden prompt. Prompted values are
// saved to envFile. They reach only the tofu commands devnetctl starts.
func loadCredentials(envFile string) error {
	var names []string
	for _, c := range credentials {
		names = append(names, c.Env)
	}
	file, err := readEnvFile(envFile, names)
	if err != nil {
		return err
	}
	var missing []string
	for _, c := range credentials {
		if os.Getenv(c.Env) != "" {
			continue
		}
		if v := file[c.Env]; v != "" {
			os.Setenv(c.Env, v)
			continue
		}
		missing = append(missing, c.Env)
	}
	if len(missing) == 0 {
		return nil
	}
	tty, err := os.Open("/dev/tty")
	if err != nil || !term.IsTerminal(int(tty.Fd())) {
		return fmt.Errorf("missing %s; run in a terminal to be asked, or see docs/admins.md", strings.Join(missing, ", "))
	}
	defer tty.Close()
	fmt.Fprintf(os.Stderr, "Paste each credential; input is hidden and saved to %s.\n", envFile)
	asked := map[string]string{}
	for _, c := range credentials {
		if os.Getenv(c.Env) != "" {
			continue
		}
		fmt.Fprintf(os.Stderr, "%s, %s: ", c.Env, c.What)
		v, err := term.ReadPassword(int(tty.Fd()))
		fmt.Fprintln(os.Stderr)
		if err != nil {
			return err
		}
		val := strings.TrimSpace(string(v))
		if val == "" || strings.ContainsAny(val, "\r\n") {
			return fmt.Errorf("%s: empty or more than one line", c.Env)
		}
		os.Setenv(c.Env, val)
		asked[c.Env] = val
	}
	return saveEnvFile(envFile, asked)
}

// readEnvFile reads KEY=value lines. It refuses a file anyone but its owner,
// the current user, can read or write, and names other than names, so a
// typo doesn't silently fall back to a prompt.
func readEnvFile(path string, names []string) (map[string]string, error) {
	st, err := os.Stat(path)
	if os.IsNotExist(err) {
		return map[string]string{}, nil
	} else if err != nil {
		return nil, err
	}
	if st.Mode().Perm()&0o077 != 0 {
		return nil, fmt.Errorf("%s is mode %o; others can read it. Run: chmod 600 %s", path, st.Mode().Perm(), path)
	}
	if sys, ok := st.Sys().(*syscall.Stat_t); ok && int(sys.Uid) != os.Getuid() {
		return nil, fmt.Errorf("%s is owned by another user", path)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	known := map[string]bool{}
	for _, n := range names {
		known[n] = true
	}
	out := map[string]string{}
	for i, line := range strings.Split(string(raw), "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		k, v, ok := strings.Cut(line, "=")
		if !ok || !known[strings.TrimSpace(k)] {
			return nil, fmt.Errorf("%s:%d: not one of the credentials devnetctl infra uses", path, i+1)
		}
		out[strings.TrimSpace(k)] = strings.TrimSpace(v)
	}
	return out, nil
}

// saveEnvFile appends values to path, creating it and its directory
// readable by the owner only.
func saveEnvFile(path string, values map[string]string) error {
	if len(values) == 0 {
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	defer f.Close()
	var b strings.Builder
	for _, c := range credentials {
		if v, ok := values[c.Env]; ok {
			fmt.Fprintf(&b, "# %s\n%s=%s\n", c.What, c.Env, v)
		}
	}
	_, err = f.WriteString(b.String())
	return err
}

// runInfra runs OpenTofu in the network's infra/ directory with the admin's
// own credentials from the environment, then writes config/infra.json. plan
// changes nothing; apply asks for confirmation as tofu does.
func runInfra(action, path, dir, envFile string) error {
	t, err := newTofu(path, envFile)
	if err != nil {
		return err
	}
	if action == "plan" {
		return t.run("plan")
	}
	if err := t.run("apply"); err != nil {
		return err
	}
	return t.writeInfraJSON(dir)
}

// tofu runs OpenTofu in a network's infra/ directory.
type tofu struct{ dir string }

// newTofu loads the admin's credentials and initializes infra/.
func newTofu(path, envFile string) (*tofu, error) {
	t := &tofu{dir: filepath.Join(filepath.Dir(path), "infra")}
	if _, err := os.Stat(filepath.Join(t.dir, "main.tf")); err != nil {
		return nil, fmt.Errorf("%s: no infra/main.tf", path)
	}
	if err := loadCredentials(envFile); err != nil {
		return nil, err
	}
	return t, t.run("init", "-input=false")
}

func (t *tofu) run(args ...string) error {
	cmd := exec.Command("tofu", append([]string{"-chdir=" + t.dir}, args...)...)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
	return cmd.Run()
}

// writeInfraJSON writes config/infra.json from the applied state's outputs.
func (t *tofu) writeInfraJSON(dir string) error {
	// The outputs include every node's age seed: keep them in memory only.
	out, err := t.output("output", "-json")
	if err != nil {
		return err
	}
	in, err := infraFromOutputs(out)
	if err != nil {
		return err
	}
	body, err := json.MarshalIndent(in, "", "  ")
	if err != nil {
		return err
	}
	dest := filepath.Join(dir, "infra.json")
	if err := os.WriteFile(dest, append(body, '\n'), 0o644); err != nil {
		return err
	}
	fmt.Printf("%s: %d hosts\n", dest, len(in.Hosts))
	return nil
}

// infraFromOutputs turns `tofu output -json` into infra.json, replacing each
// node's age seed with its public key.
func infraFromOutputs(raw []byte) (*render.Infra, error) {
	var outs struct {
		Schema struct{ Value int } `json:"schema"`
		Hosts  struct {
			Value map[string]struct{ IPv4, IPv6 string }
		} `json:"hosts"`
		Seeds struct{ Value map[string]string } `json:"age_seeds"`
	}
	if err := json.Unmarshal(raw, &outs); err != nil {
		return nil, fmt.Errorf("tofu output: %w", err)
	}
	if outs.Schema.Value != infraSchema {
		return nil, fmt.Errorf("infra module output schema %d, this devnetctl reads %d", outs.Schema.Value, infraSchema)
	}
	in := &render.Infra{Hosts: map[string]render.InfraHost{}}
	names := make([]string, 0, len(outs.Hosts.Value))
	for n := range outs.Hosts.Value {
		names = append(names, n)
	}
	sort.Strings(names)
	for _, n := range names {
		h := outs.Hosts.Value[n]
		id, err := nodekey.Identity(outs.Seeds.Value[n])
		if err != nil {
			return nil, fmt.Errorf("host %s: %w", n, err)
		}
		in.Hosts[n] = render.InfraHost{IPv4: h.IPv4, IPv6: h.IPv6, AgePublicKey: id.Recipient().String()}
	}
	return in, nil
}

// plan saves a plan to out and reports whether it changes anything. extra
// goes to tofu plan, such as -destroy.
func (t *tofu) plan(out string, extra ...string) (bool, error) {
	err := t.run(append([]string{"plan", "-input=false", "-detailed-exitcode", "-out=" + out}, extra...)...)
	var ee *exec.ExitError
	if errors.As(err, &ee) && ee.ExitCode() == 2 {
		return true, nil
	}
	return false, err
}

// output runs tofu and returns what it prints, without showing it.
func (t *tofu) output(args ...string) ([]byte, error) {
	var out, stderr bytes.Buffer
	cmd := exec.Command("tofu", append([]string{"-chdir=" + t.dir}, args...)...)
	cmd.Stdout, cmd.Stderr = &out, &stderr
	if err := cmd.Run(); err != nil {
		return nil, fmt.Errorf("tofu %s: %v\n%s", args[0], err, stderr.String())
	}
	return out.Bytes(), nil
}
