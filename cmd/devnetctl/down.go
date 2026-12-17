package main

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/ethpandaops/ethereum-devnets/internal/spec"
)

// runDown takes a network down for good: it destroys everything its infra/
// created, then removes its directory from the repository in a commit. The
// push of that commit removes its tooling from ArgoCD and stops deploys.
// Like up it never pushes, and it is safe to rerun after a failure.
func runDown(path, envFile string, d *spec.Defaults) error {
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
	for _, t := range []string{"tofu", "git"} {
		if _, err := exec.LookPath(t); err != nil {
			return fmt.Errorf("%s is not installed; see docs/admins.md", t)
		}
	}
	netDir := filepath.Dir(path)
	step := func(s string) { fmt.Printf("\n== %s\n", s) }

	step("Infrastructure")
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
	changed, err := t.plan(plan, "-destroy")
	if err != nil {
		return err
	}
	if changed {
		// The plan holds the nodes' secrets: read it in memory, print names only.
		out, err := t.output("show", "-json", plan)
		if err != nil {
			return err
		}
		_, _, destroy, err := planSummary(out)
		if err != nil {
			return err
		}
		fmt.Printf("DESTROYS %d:\n  %s\n", len(destroy), strings.Join(destroy, "\n  "))
		a, err := p.ask(fmt.Sprintf("This deletes %s's servers and DNS records; its chain is gone for good. Type the network name to go on", n.Name), "")
		if err != nil {
			return err
		}
		if a != n.Name {
			return errors.New("stopped before destroying; nothing changed")
		}
		if err := t.run("apply", "-input=false", plan); err != nil {
			return err
		}
	} else {
		fmt.Println("Nothing left to destroy.")
	}

	step("Remove from the repository")
	tracked, err := exec.Command("git", "ls-files", "--", netDir).Output()
	if err != nil {
		return err
	}
	if len(tracked) == 0 {
		// Never committed, as when up stopped before its commit.
		if err := os.RemoveAll(netDir); err != nil {
			return err
		}
		os.Remove(filepath.Dir(netDir)) // the family's directory, if now empty
		fmt.Printf("Removed %s/; it was never committed.\n", netDir)
		return nil
	}
	// Everything globs networks/*/*, so an archived network is never
	// validated, rendered, deployed or picked up by ArgoCD. Its secrets stay
	// behind in git history: nothing reads them, and key rotations would
	// otherwise have to re-encrypt them.
	archDir := filepath.Join(archiveDir, filepath.Base(filepath.Dir(netDir)), filepath.Base(netDir))
	if exists(archDir) {
		return fmt.Errorf("%s already exists; move or remove it, then rerun devnetctl down", archDir)
	}
	fmt.Printf("Moves %s/ to %s/ in a commit, without its *.sops.yaml secrets.\n", netDir, archDir)
	if ok, err := p.confirm("Archive and commit?"); err != nil || !ok {
		return errors.Join(err, errors.New("infrastructure destroyed, directory kept; rerun devnetctl down to archive it"))
	}
	if err := os.MkdirAll(filepath.Dir(archDir), 0o755); err != nil {
		return err
	}
	git := func(args ...string) error {
		cmd := exec.Command("git", args...)
		cmd.Stdout, cmd.Stderr = os.Stdout, os.Stderr
		return cmd.Run()
	}
	if err := git("mv", "--", netDir, archDir); err != nil {
		return err
	}
	if err := git("rm", "-q", "-f", "--ignore-unmatch", "--", filepath.Join(archDir, "*.sops.yaml")); err != nil {
		return err
	}
	if err := git("commit", "-q", "-m", n.Name+": take the network down\n\nArchived to "+archDir+" by devnetctl down.", "--", netDir, archDir); err != nil {
		return err
	}
	// What git didn't track, such as infra/.terraform.
	if err := git("clean", "-fdxq", "--", archDir); err != nil {
		return err
	}
	os.Remove(filepath.Dir(netDir)) // the family's directory, if now empty
	fmt.Println("Committed. " + pullRequestHint("merging it removes the network's tooling from ArgoCD."))
	return nil
}

// archiveDir keeps the directories of networks taken down, for reference.
const archiveDir = "networks-archive"
