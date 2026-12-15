package render

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"gopkg.in/yaml.v3"
)

// VarsFile is one file in an Ansible group_vars or host_vars directory.
type VarsFile struct {
	// Scope is the group or host the file sets variables for.
	Scope string
	Path  string
	Vars  map[string]any
}

// ReadVarsDir reads a group_vars or host_vars directory as Ansible does:
// <scope>.yaml, or <scope>/*.yaml for a scope split over several files. A
// missing directory has no files. Anything else in it is an error, so a
// misnamed file can't be silently ignored.
func ReadVarsDir(dir string) ([]VarsFile, error) {
	entries, err := os.ReadDir(dir)
	if os.IsNotExist(err) {
		return nil, nil
	} else if err != nil {
		return nil, err
	}
	var out []VarsFile
	read := func(scope, path string) error {
		if filepath.Ext(path) != ".yaml" {
			return fmt.Errorf("%s: only .yaml files are read", path)
		}
		raw, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		var vars map[string]any
		if err := yaml.Unmarshal(raw, &vars); err != nil {
			return fmt.Errorf("%s: %w", path, err)
		}
		out = append(out, VarsFile{Scope: scope, Path: path, Vars: vars})
		return nil
	}
	for _, e := range entries {
		p := filepath.Join(dir, e.Name())
		if !e.IsDir() {
			if err := read(strings.TrimSuffix(e.Name(), ".yaml"), p); err != nil {
				return nil, err
			}
			continue
		}
		files, err := os.ReadDir(p)
		if err != nil {
			return nil, err
		}
		for _, f := range files {
			if f.IsDir() {
				return nil, fmt.Errorf("%s: unexpected directory", filepath.Join(p, f.Name()))
			}
			if err := read(e.Name(), filepath.Join(p, f.Name())); err != nil {
				return nil, err
			}
		}
	}
	return out, nil
}

// OverrideDirs are a network's ansible/group_vars and ansible/host_vars. The
// applier passes them to Ansible as a second inventory source, so for the
// same group they outrank the shared ansible/group_vars, on that network's
// nodes only.
func OverrideDirs(networkDir string) []string {
	return []string{
		filepath.Join(networkDir, "ansible", "group_vars"),
		filepath.Join(networkDir, "ansible", "host_vars"),
	}
}

// CheckOverrides checks a network's ansible/ overrides against its rendered
// inventory. Each file must name a group or host the inventory has. No
// override may set a variable devnetctl renders, such as validator ranges or
// bootnode ENRs, because a host_vars file would outrank it and break the
// network, nor a secret, because these files are plaintext in the repo.
func CheckOverrides(networkDir string, inv map[string]any) error {
	entries, err := os.ReadDir(filepath.Join(networkDir, "ansible"))
	if os.IsNotExist(err) {
		return nil
	} else if err != nil {
		return err
	}
	for _, e := range entries {
		if e.Name() != "group_vars" && e.Name() != "host_vars" {
			return fmt.Errorf("%s: only group_vars and host_vars belong in a network's ansible/", filepath.Join(networkDir, "ansible", e.Name()))
		}
	}
	all, _ := inv["all"].(map[string]any)
	children, _ := all["children"].(map[string]any)
	groups, hosts, rendered := map[string]bool{"all": true}, map[string]bool{}, map[string]bool{}
	allVars, _ := all["vars"].(map[string]any)
	for k := range allVars {
		rendered[k] = true
	}
	for name, c := range children {
		groups[name] = true
		entry, _ := c.(map[string]any)
		hs, _ := entry["hosts"].(map[string]any)
		for h, v := range hs {
			hosts[h] = true
			vars, _ := v.(map[string]any)
			for k := range vars {
				rendered[k] = true
			}
		}
	}
	var problems []string
	for i, dir := range OverrideDirs(networkDir) {
		files, err := ReadVarsDir(dir)
		if err != nil {
			return err
		}
		for _, f := range files {
			if i == 0 && !groups[f.Scope] {
				problems = append(problems, fmt.Sprintf("%s: the inventory has no group %s", f.Path, f.Scope))
			}
			if i == 1 && !hosts[f.Scope] {
				problems = append(problems, fmt.Sprintf("%s: network.yaml has no host %s", f.Path, f.Scope))
			}
			for k := range f.Vars {
				switch {
				case strings.HasPrefix(k, "secret_"):
					problems = append(problems, fmt.Sprintf("%s: %s is a secret; put it in secrets.sops.yaml", f.Path, k))
				case rendered[k]:
					problems = append(problems, fmt.Sprintf("%s: %s is set by devnetctl render; change network.yaml instead", f.Path, k))
				}
			}
		}
	}
	if len(problems) > 0 {
		sort.Strings(problems)
		return fmt.Errorf("%s", strings.Join(problems, "\n"))
	}
	return nil
}
