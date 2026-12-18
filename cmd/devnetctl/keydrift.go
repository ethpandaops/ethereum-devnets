package main

import (
	"bytes"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"reflect"
	"slices"
	"strings"

	"gopkg.in/yaml.v3"
)

// sshKeyVar reports whether an inventory variable holds SSH access that
// render fetches from coredevs and GitHub: a team's handles, or their keys.
func sshKeyVar(name string) bool {
	return name == "devnet_github_keys" || strings.HasPrefix(name, "bootstrap_default_user_authorized_keys_github_")
}

// stripSSHKeys drops the SSH roster and key variables at any depth.
func stripSSHKeys(v any) any {
	switch x := v.(type) {
	case map[string]any:
		out := map[string]any{}
		for k, val := range x {
			if !sshKeyVar(k) {
				out[k] = stripSSHKeys(val)
			}
		}
		return out
	case []any:
		out := make([]any, len(x))
		for i, val := range x {
			out[i] = stripSSHKeys(val)
		}
		return out
	}
	return v
}

// handEdited lists the handles whose keys in committed match neither a fresh
// render nor any network's inventory on master: keys nobody's render wrote.
// Rosters and hosts may differ, since a change adds and removes hosts.
func handEdited(committed, fresh []byte, master map[string][]any) ([]string, error) {
	var c, f any
	if err := yaml.Unmarshal(committed, &c); err != nil {
		return nil, err
	}
	if err := yaml.Unmarshal(fresh, &f); err != nil {
		return nil, err
	}
	now := githubKeys(f)
	var bad []string
	for h, k := range githubKeys(c) {
		if reflect.DeepEqual(now[h], k) {
			continue
		}
		if !slices.ContainsFunc(master[h], func(m any) bool { return reflect.DeepEqual(m, k) }) {
			bad = append(bad, h)
		}
	}
	slices.Sort(bad)
	return bad, nil
}

// masterKeys collects every handle's keys from each network's inventory at
// rev.
func masterKeys(rev string) (map[string][]any, error) {
	out, err := exec.Command("git", "ls-tree", "-r", "--name-only", rev, "--", "networks").Output()
	if err != nil {
		return nil, err
	}
	keys := map[string][]any{}
	for _, path := range strings.Split(strings.TrimSpace(string(out)), "\n") {
		if !strings.HasSuffix(path, "/config/inventory.yaml") {
			continue
		}
		b, err := exec.Command("git", "show", rev+":"+path).Output()
		if err != nil {
			return nil, err
		}
		var inv any
		if err := yaml.Unmarshal(b, &inv); err != nil {
			return nil, fmt.Errorf("%s at %s: %w", path, rev, err)
		}
		for h, k := range githubKeys(inv) {
			keys[h] = append(keys[h], k)
		}
	}
	return keys, nil
}

// keyDrift compares two renders of an inventory. onlyKeys is true when they
// differ in SSH rosters and keys alone; the lists say whose access changed.
// A handle counts as changed when its keys or the hosts it reaches do.
func keyDrift(old, cur []byte) (onlyKeys bool, added, removed, changed []string, err error) {
	var a, b any
	if err := yaml.Unmarshal(old, &a); err != nil {
		return false, nil, nil, nil, err
	}
	if err := yaml.Unmarshal(cur, &b); err != nil {
		return false, nil, nil, nil, err
	}
	if !reflect.DeepEqual(stripSSHKeys(a), stripSSHKeys(b)) {
		return false, nil, nil, nil, nil
	}
	ka, kb := githubKeys(a), githubKeys(b)
	ha, hb := map[string][]string{}, map[string][]string{}
	rosterHosts(a, "", ha)
	rosterHosts(b, "", hb)
	for h, k := range kb {
		if prev, ok := ka[h]; !ok {
			added = append(added, h)
		} else if !reflect.DeepEqual(prev, k) || !slices.Equal(ha[h], hb[h]) {
			changed = append(changed, h)
		}
	}
	for h := range ka {
		if _, ok := kb[h]; !ok {
			removed = append(removed, h)
		}
	}
	slices.Sort(added)
	slices.Sort(removed)
	slices.Sort(changed)
	return true, added, removed, changed, nil
}

// rosterHosts records, for each handle in a roster variable, the sorted
// places in the inventory that list it, such as a host or a group.
func rosterHosts(v any, at string, out map[string][]string) {
	m, ok := v.(map[string]any)
	if !ok {
		return
	}
	for k, val := range m {
		if !sshKeyVar(k) || k == "devnet_github_keys" {
			rosterHosts(val, at+"/"+k, out)
			continue
		}
		list, _ := val.([]any)
		for _, h := range list {
			if s, ok := h.(string); ok && !slices.Contains(out[s], at) {
				out[s] = append(out[s], at)
				slices.Sort(out[s])
			}
		}
	}
}

// githubKeys is the inventory's devnet_github_keys: every handle with SSH
// access on the network, and its keys.
func githubKeys(inv any) map[string]any {
	all, _ := inv.(map[string]any)["all"].(map[string]any)
	vars, _ := all["vars"].(map[string]any)
	keys, _ := vars["devnet_github_keys"].(map[string]any)
	return keys
}

// checkRendered runs after render -check. It fails when a rendered file
// under networks/ differs from HEAD in anything but SSH rosters and keys,
// and lists whose access changed when only those did. Key drift comes from
// coredevs and GitHub, not from the change being checked, so it doesn't
// fail: the ssh-keys workflow keeps a pull request open for it. A key that
// matches neither a fresh render nor master's inventories for that handle
// was edited by hand, and fails.
func checkRendered() error {
	out, err := exec.Command("git", "status", "--porcelain", "--", "networks").Output()
	if err != nil {
		return err
	}
	var master map[string][]any
	var stale []string
	drift := map[string][3][]string{}
	for _, l := range strings.Split(strings.TrimRight(string(out), "\n"), "\n") {
		if l == "" {
			continue
		}
		status, path := l[:2], l[3:]
		if status != " M" || !strings.HasSuffix(path, "/config/inventory.yaml") {
			stale = append(stale, path)
			continue
		}
		old, err := exec.Command("git", "show", "HEAD:"+path).Output()
		if err != nil {
			return err
		}
		cur, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		only, added, removed, changed, err := keyDrift(old, cur)
		if err != nil {
			return fmt.Errorf("%s: %w", path, err)
		}
		if !only {
			stale = append(stale, path)
			continue
		}
		if master == nil {
			if master, err = masterKeys("origin/master"); err != nil {
				return fmt.Errorf("reading origin/master's SSH keys, to tell key drift from key edits: %w", err)
			}
		}
		bad, err := handEdited(old, cur, master)
		if err != nil {
			return fmt.Errorf("%s: %w", path, err)
		}
		if len(bad) > 0 {
			stale = append(stale, fmt.Sprintf("%s (SSH keys edited by hand for %s: they match neither master nor a fresh render)", path, strings.Join(bad, ", ")))
			continue
		}
		drift[path] = [3][]string{added, removed, changed}
	}
	for _, path := range slices.Sorted(maps.Keys(drift)) {
		d := drift[path]
		var b bytes.Buffer
		for i, label := range []string{"added", "removed", "keys or hosts changed"} {
			if len(d[i]) > 0 {
				fmt.Fprintf(&b, "; %s: %s", label, strings.Join(d[i], ", "))
			}
		}
		fmt.Printf("%s: SSH keys drifted upstream%s\n", path, b.String())
	}
	if len(stale) > 0 {
		return fmt.Errorf("rendered files are out of date; run devnetctl render and commit the result:\n  %s", strings.Join(stale, "\n  "))
	}
	return nil
}
