package render

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"

	"gopkg.in/yaml.v3"
)

// CIOnlySecrets never reach a node, even where group_vars reference them:
// the genesis role and the Kubernetes config run in CI, and nodes get what CI
// derives from the seeds instead (bootnode keys, upgradoor certificates).
var CIOnlySecrets = []string{
	"secret_genesis_mnemonic",
	"secret_bootnodoor_seed",
	"secret_upgradoor_seed",
	"secret_r2",
	"secret_dora_api_key",
}

// NodeGroups are the inventory groups host belongs to, directly or through
// child groups, plus all.
func NodeGroups(groups map[string]*Group, host string) []string {
	in := map[string]bool{"all": true}
	for name, g := range groups {
		if slices.Contains(g.Hosts, host) {
			in[name] = true
		}
	}
	for changed := true; changed; {
		changed = false
		for name, g := range groups {
			if in[name] {
				continue
			}
			for _, c := range g.Children {
				if in[c] {
					in[name], changed = true, true
					break
				}
			}
		}
	}
	out := make([]string, 0, len(in))
	for g := range in {
		out = append(out, g)
	}
	sort.Strings(out)
	return out
}

// SecretRefs maps each group to the secret names its group_vars in dir use,
// and "playbook" to those playbook uses. Only YAML values count, so a
// comment naming a secret ships nothing.
func SecretRefs(dir, playbook string, names []string) (map[string][]string, error) {
	files, _ := filepath.Glob(filepath.Join(dir, "*.yaml"))
	more, _ := filepath.Glob(filepath.Join(dir, "all", "*.yaml"))
	refs := map[string][]string{}
	scan := func(group string, v any) {
		text := flatten(v)
		for _, n := range names {
			if regexp.MustCompile(`\b`+regexp.QuoteMeta(n)+`\b`).MatchString(text) && !slices.Contains(refs[group], n) {
				refs[group] = append(refs[group], n)
			}
		}
	}
	for _, f := range append(files, more...) {
		raw, err := os.ReadFile(f)
		if err != nil {
			return nil, err
		}
		var vars map[string]any
		if err := yaml.Unmarshal(raw, &vars); err != nil {
			return nil, fmt.Errorf("%s: %w", f, err)
		}
		group := filepath.Base(f[:len(f)-len(filepath.Ext(f))])
		if filepath.Base(filepath.Dir(f)) == "all" {
			group = "all"
		}
		scan(group, vars)
	}
	raw, err := os.ReadFile(playbook)
	if err != nil {
		return nil, err
	}
	var plays []any
	if err := yaml.Unmarshal(raw, &plays); err != nil {
		return nil, fmt.Errorf("%s: %w", playbook, err)
	}
	scan("playbook", plays)
	return refs, nil
}

// NodeSecrets picks the secrets a node in groups needs from all, the
// network's decrypted secrets.sops.yaml. Secrets the file doesn't hold are
// left out, so a role that needs one fails on the node rather than in CI.
func NodeSecrets(all map[string]any, refs map[string][]string, groups []string) map[string]any {
	out := map[string]any{}
	for _, g := range append([]string{"playbook"}, groups...) {
		for _, n := range refs[g] {
			if v, ok := all[n]; ok && !slices.Contains(CIOnlySecrets, n) {
				out[n] = v
			}
		}
	}
	return out
}
