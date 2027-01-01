package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/ethpandaops/ethereum-devnets/internal/render"
	"github.com/ethpandaops/ethereum-devnets/internal/secrets"
	"github.com/ethpandaops/ethereum-devnets/internal/spec"
)

// prompter asks on the terminal, so piped input can't answer for the admin.
type prompter struct {
	tty *os.File
	r   *bufio.Reader
}

func newPrompter() (*prompter, error) {
	tty, err := os.OpenFile("/dev/tty", os.O_RDWR, 0)
	if err != nil {
		return nil, errors.New("devnetctl new and up ask questions; run them in a terminal")
	}
	return &prompter{tty, bufio.NewReader(tty)}, nil
}

// ask returns the answer, or def when the admin just presses enter.
func (p *prompter) ask(q, def string) (string, error) {
	if def != "" {
		fmt.Fprintf(p.tty, "%s [%s]: ", q, def)
	} else {
		fmt.Fprintf(p.tty, "%s: ", q)
	}
	line, err := p.r.ReadString('\n')
	if err != nil {
		return "", err
	}
	if line = strings.TrimSpace(line); line == "" {
		return def, nil
	}
	return line, nil
}

func (p *prompter) confirm(q string) (bool, error) {
	a, err := p.ask(q+" (y/N)", "")
	return strings.EqualFold(a, "y") || strings.EqualFold(a, "yes"), err
}

// runUp brings a network up to date from its network.yaml: missing secrets,
// published validator keys, infrastructure, genesis the first time, rendered
// files, and a commit. Keys come before infrastructure, so a keygen or upload
// failure never leaves new machines billed and waiting. Each step skips what
// is already done, so it is safe to rerun after a failure. It never pushes;
// the push is what deploys.
func runUp(path, envFile string, d *spec.Defaults, delay time.Duration) error {
	p, err := newPrompter()
	if err != nil {
		return err
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	n, err := spec.Load(path, raw, d)
	if err != nil {
		return err
	}
	if err := checkOverrides(n, d, path); err != nil {
		return err
	}
	netDir := filepath.Dir(path)
	dir := filepath.Join(netDir, "config")

	// Check everything a later step needs before changing anything, so a
	// missing tool or key doesn't stop the run halfway.
	needGenesis := false
	for _, f := range []string{"network-config", "bootnodes.yaml", "upgradoor.yaml"} {
		needGenesis = needGenesis || !exists(filepath.Join(dir, f))
	}
	tools := []string{"tofu", "sops", "git"}
	if needGenesis {
		tools = append(tools, "docker")
	}
	for _, t := range tools {
		if _, err := exec.LookPath(t); err != nil {
			return fmt.Errorf("%s is not installed; see docs/admins.md", t)
		}
	}
	if needGenesis && exec.Command("docker", "info").Run() != nil {
		return errors.New("docker isn't running; genesis needs it")
	}
	if !exists(filepath.Join(netDir, "secrets.sops.yaml")) {
		return fmt.Errorf("%s: no secrets.sops.yaml; create networks with devnetctl new", path)
	}
	if _, err := secrets.LoadNetwork(netDir); err != nil {
		return fmt.Errorf("your age key (SOPS_AGE_KEY_FILE) can't open this network's secrets: %w", err)
	}
	if err := loadCredentials(envFile); err != nil {
		return err
	}
	bucket, err := adminBucket(envFile)
	if err != nil {
		return err
	}
	step := func(s string) { fmt.Printf("\n== %s\n", s) }

	step("Secrets")
	if err := runSecretsInit(path, nil, ""); err != nil {
		return err
	}

	step("Keys")
	if err := runKeysPublish(context.Background(), bucket, n, path, filepath.Join(repoRoot(path), "dist")); err != nil {
		return err
	}

	step("Infrastructure")
	if err := writeYAML(filepath.Join(dir, "hosts.yaml"), "render", map[string]any{"network": n.Name, "hosts": render.Hosts(n, d)}); err != nil {
		return err
	}
	t, err := newTofu(path, envFile)
	if err != nil {
		return err
	}
	planDir, err := os.MkdirTemp("", "devnetctl-plan-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(planDir)
	plan := filepath.Join(planDir, "plan")
	changed, err := t.plan(plan)
	if err != nil {
		return err
	}
	if changed {
		// The plan holds the nodes' secrets: read it in memory, print names only.
		out, err := t.output("show", "-json", plan)
		if err != nil {
			return err
		}
		create, update, destroy, err := planSummary(out)
		if err != nil {
			return err
		}
		for _, c := range []struct {
			what  string
			addrs []string
		}{{"Creates", create}, {"Changes", update}, {"DESTROYS or replaces", destroy}} {
			if len(c.addrs) > 0 {
				fmt.Printf("%s %d:\n  %s\n", c.what, len(c.addrs), strings.Join(c.addrs, "\n  "))
			}
		}
		if len(destroy) > 0 {
			a, err := p.ask("This destroys servers or records above. Type the network name to go on", "")
			if err != nil {
				return err
			}
			if a != n.Name {
				return errors.New("stopped before apply; nothing changed")
			}
		} else if ok, err := p.confirm("Apply these changes?"); err != nil || !ok {
			return errors.Join(err, errors.New("stopped before apply; nothing changed"))
		}
		if err := t.run("apply", "-input=false", plan); err != nil {
			return err
		}
	} else {
		fmt.Println("No changes.")
	}
	if err := t.writeInfraJSON(dir); err != nil {
		return err
	}

	step("Genesis")
	if needGenesis {
		if !exists(filepath.Join(dir, "network-config")) {
			ok, err := p.confirm(fmt.Sprintf("Generate genesis for %s, %s from now? It can't change after launch", n.Name, delay))
			if err != nil || !ok {
				return errors.Join(err, errors.New("stopped before genesis; rerun devnetctl up to continue"))
			}
		}
		if err := runGenesis(n, d, path, dir, delay); err != nil {
			return err
		}
	} else {
		fmt.Println("Exists, kept.")
	}

	step("Render")
	if err := runRender(n, d, path, dir); err != nil {
		return err
	}

	step("Commit")
	var status bytes.Buffer
	cmd := exec.Command("git", "status", "--short", "--", netDir)
	cmd.Stdout, cmd.Stderr = &status, os.Stderr
	if err := cmd.Run(); err != nil {
		return err
	}
	if status.Len() == 0 {
		fmt.Println("Nothing changed.")
		return nil
	}
	fmt.Print(status.String())
	if ok, err := p.confirm("Commit these files?"); err != nil || !ok {
		return errors.Join(err, errors.New("left uncommitted; commit them and open a pull request to deploy"))
	}
	for _, args := range [][]string{
		{"add", "--", netDir},
		{"commit", "-q", "-m", n.Name + ": update infrastructure and rendered files\n\nWritten by devnetctl up.", "--", netDir},
	} {
		cmd := exec.Command("git", args...)
		cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
		if err := cmd.Run(); err != nil {
			return err
		}
	}
	fmt.Println("Committed. " + pullRequestHint("merging it deploys."))
	return nil
}

// pullRequestHint tells the admin how to get a commit merged, since master
// only takes pull requests. On master it first moves the commit to a branch.
func pullRequestHint(merging string) string {
	out, _ := exec.Command("git", "branch", "--show-current").Output()
	open := "git push -u origin HEAD && gh pr create --fill"
	if b := strings.TrimSpace(string(out)); b == "master" || b == "" {
		open = "git switch -c <branch> && git branch -f master origin/master && " + open
	}
	return "Open a pull request; " + merging + "\n  " + open
}

// planSummary sorts `tofu show -json` resource changes into what the plan
// creates, changes in place, and destroys, which includes replacing.
func planSummary(raw []byte) (create, update, destroy []string, err error) {
	var p struct {
		ResourceChanges []struct {
			Address string `json:"address"`
			Change  struct {
				Actions []string `json:"actions"`
			} `json:"change"`
		} `json:"resource_changes"`
	}
	if err := json.Unmarshal(raw, &p); err != nil {
		return nil, nil, nil, fmt.Errorf("tofu show: %w", err)
	}
	for _, rc := range p.ResourceChanges {
		switch a := rc.Change.Actions; {
		case slices.Contains(a, "delete"):
			destroy = append(destroy, rc.Address)
		case slices.Contains(a, "create"):
			create = append(create, rc.Address)
		case slices.Contains(a, "update"):
			update = append(update, rc.Address)
		}
	}
	return create, update, destroy, nil
}
