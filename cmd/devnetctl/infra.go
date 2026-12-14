package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"

	"golang.org/x/term"

	"github.com/ethpandaops/ethereum-devnets/internal/nodekey"
	"github.com/ethpandaops/ethereum-devnets/internal/render"
)

// infraSchema is the module's "schema" output this devnetctl understands.
const infraSchema = 1

// credentials are what OpenTofu needs, by environment variable. Any that
// aren't set are asked for at a hidden prompt; infra/admin.env sets them all
// from 1Password for admins who use op run.
var credentials = []struct{ Env, What string }{
	{"TF_VAR_state_passphrase", "state passphrase (1Password: ethereum-devnets/state-passphrase)"},
	{"AWS_ACCESS_KEY_ID", "R2 state-admin access key ID (ethereum-devnets/r2-state-admin)"},
	{"AWS_SECRET_ACCESS_KEY", "R2 state-admin secret access key (ethereum-devnets/r2-state-admin)"},
	{"TF_VAR_nodes_r2_access_key_id", "R2 networks-nodes access key ID (ethereum-devnets/r2-networks-nodes)"},
	{"TF_VAR_nodes_r2_secret_access_key", "R2 networks-nodes secret access key (ethereum-devnets/r2-networks-nodes)"},
	{"DIGITALOCEAN_TOKEN", "your DigitalOcean token"},
	{"HCLOUD_TOKEN", "your Hetzner token for the ethereum-devnets project"},
	{"CLOUDFLARE_API_TOKEN", "your Cloudflare token (DNS Edit, SSL Edit on ethpandaops.io)"},
}

// askCredentials sets every missing credential in this process's
// environment, which only the tofu commands it starts inherit. Input is not
// echoed and never written anywhere.
func askCredentials() error {
	var missing []string
	for _, c := range credentials {
		if os.Getenv(c.Env) == "" {
			missing = append(missing, c.Env)
		}
	}
	if len(missing) == 0 {
		return nil
	}
	tty, err := os.Open("/dev/tty")
	if err != nil || !term.IsTerminal(int(tty.Fd())) {
		return fmt.Errorf("missing %s; run in a terminal to be asked, or see docs/admins.md", strings.Join(missing, ", "))
	}
	defer tty.Close()
	fmt.Fprintln(os.Stderr, "Paste each credential; input is hidden.")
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
		if val == "" {
			return fmt.Errorf("%s: empty", c.Env)
		}
		os.Setenv(c.Env, val)
	}
	return nil
}

// runInfra runs OpenTofu in the network's infra/ directory with the admin's
// own credentials from the environment, then writes config/infra.json. plan
// changes nothing; apply asks for confirmation as tofu does.
func runInfra(action, path, dir string) error {
	infraDir := filepath.Join(filepath.Dir(path), "infra")
	if _, err := os.Stat(filepath.Join(infraDir, "main.tf")); err != nil {
		return fmt.Errorf("%s: no infra/main.tf", path)
	}
	if err := askCredentials(); err != nil {
		return err
	}
	tofu := func(args ...string) error {
		cmd := exec.Command("tofu", append([]string{"-chdir=" + infraDir}, args...)...)
		cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
		return cmd.Run()
	}
	if err := tofu("init", "-input=false"); err != nil {
		return err
	}
	if action == "plan" {
		return tofu("plan")
	}
	if err := tofu("apply"); err != nil {
		return err
	}

	// The outputs include every node's age seed: keep them in memory only.
	var out, stderr bytes.Buffer
	cmd := exec.Command("tofu", "-chdir="+infraDir, "output", "-json")
	cmd.Stdout, cmd.Stderr = &out, &stderr
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("tofu output: %v\n%s", err, stderr.String())
	}
	in, err := infraFromOutputs(out.Bytes())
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
	fmt.Printf("%s: %d hosts; commit it in a PR\n", dest, len(in.Hosts))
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
