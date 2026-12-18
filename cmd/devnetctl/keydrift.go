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

// keepSSHKeys is the inverse of stripSSHKeys: only the SSH roster and key
// variables, where they sit.
func keepSSHKeys(v any) any {
	switch x := v.(type) {
	case map[string]any:
		out := map[string]any{}
		for k, val := range x {
			if sshKeyVar(k) {
				out[k] = val
			} else if kept := keepSSHKeys(val); kept != nil {
				out[k] = kept
			}
		}
		if len(out) == 0 {
			return nil
		}
		return out
	case []any:
		var out []any
		for _, val := range x {
			if kept := keepSSHKeys(val); kept != nil {
				out = append(out, kept)
			}
		}
		if len(out) == 0 {
			return nil
		}
		return out
	}
	return nil
}

// sameSSHKeys reports whether two inventories hold the same SSH rosters and
// keys, whatever else differs.
func sameSSHKeys(a, b []byte) (bool, error) {
	var x, y any
	if err := yaml.Unmarshal(a, &x); err != nil {
		return false, err
	}
	if err := yaml.Unmarshal(b, &y); err != nil {
		return false, err
	}
	return reflect.DeepEqual(keepSSHKeys(x), keepSSHKeys(y)), nil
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
// fail: the ssh-keys workflow keeps a pull request open for it. It is only
// drift when the change leaves the SSH rosters and keys as master has them:
// an inventory whose keys differ from both master and a fresh render was
// edited by hand.
func checkRendered() error {
	out, err := exec.Command("git", "status", "--porcelain", "--", "networks").Output()
	if err != nil {
		return err
	}
	mb, err := exec.Command("git", "merge-base", "HEAD", "origin/master").Output()
	if err != nil {
		return fmt.Errorf("finding where HEAD left origin/master, to tell key drift from key edits: %w", err)
	}
	base := strings.TrimSpace(string(mb))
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
		// A network new since master has no keys there to keep: its keys must
		// match a fresh render.
		was, err := exec.Command("git", "show", base+":"+path).Output()
		if err != nil {
			stale = append(stale, path)
			continue
		}
		if same, err := sameSSHKeys(was, old); err != nil {
			return fmt.Errorf("%s: %w", path, err)
		} else if !same {
			stale = append(stale, path+" (SSH keys edited by hand: they match neither master nor a fresh render)")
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
