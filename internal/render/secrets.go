package render

import (
	"fmt"
	"os"
	"regexp"
	"slices"
	"sort"
	"strings"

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

// SecretRefs maps each group or host to the secret names its files in the
// group_vars and host_vars dirs use, and "playbook" to those playbook uses.
// Only YAML values count, so a comment naming a secret ships nothing.
func SecretRefs(dirs []string, playbook string, names []string) (map[string][]string, error) {
	refs := map[string][]string{}
	scan := func(group string, v any) {
		text := flatten(v)
		for _, n := range names {
			if regexp.MustCompile(`\b`+regexp.QuoteMeta(n)+`\b`).MatchString(text) && !slices.Contains(refs[group], n) {
				refs[group] = append(refs[group], n)
			}
		}
	}
	for _, dir := range dirs {
		files, err := ReadVarsDir(dir)
		if err != nil {
			return nil, err
		}
		for _, f := range files {
			scan(f.Scope, f.Vars)
		}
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

// NodeSecrets picks the secrets a node needs from all, the network's
// decrypted secrets.sops.yaml. scopes are the node's groups and its own name,
// for its host_vars. Secrets the file doesn't hold are left out, so a role
// that needs one fails on the node rather than in CI.
func NodeSecrets(all map[string]any, refs map[string][]string, scopes []string) map[string]any {
	out := map[string]any{}
	for _, g := range append([]string{"playbook"}, scopes...) {
		for _, n := range refs[g] {
			if v, ok := all[n]; ok && !slices.Contains(CIOnlySecrets, n) {
				out[n] = v
			}
		}
	}
	return out
}

// commandVar matches the variables roles turn into a container's command
// line: commands, entrypoints and argument lists.
var commandVar = regexp.MustCompile(`command|entrypoint|_args$`)

// CheckCommandSecrets fails when a command, entrypoint or argument list in
// the vars dirs templates a secret, directly or through another variable,
// because command lines show in ps, docker inspect and upgradoor. names are
// the network's secret names; every secret_ variable counts too. A secret
// reaches a container as a file instead, through a devnet_secret_file_ var.
func CheckCommandSecrets(dirs []string, names []string) error {
	texts := map[string][]string{}
	for _, dir := range dirs {
		files, err := ReadVarsDir(dir)
		if err != nil {
			return err
		}
		for _, f := range files {
			for k, v := range f.Vars {
				texts[k] = append(texts[k], flatten(v))
			}
		}
	}
	refers := func(text, name string) bool {
		return regexp.MustCompile(`\b` + regexp.QuoteMeta(name) + `\b`).MatchString(text)
	}
	// source[v] is the secret v carries, found by following variables that
	// reference variables that reference a secret.
	source := map[string]string{}
	for _, n := range names {
		source[n] = n
	}
	secretRef := regexp.MustCompile(`\bsecret_\w+`)
	for k, ts := range texts {
		for _, t := range ts {
			if m := secretRef.FindString(t); m != "" {
				source[k] = m
				break
			}
		}
	}
	for changed := true; changed; {
		changed = false
		for k, ts := range texts {
			if _, ok := source[k]; ok {
				continue
			}
			for tainted, secret := range source {
				if slices.ContainsFunc(ts, func(t string) bool { return refers(t, tainted) }) {
					source[k], changed = secret, true
					break
				}
			}
		}
	}
	var problems []string
	for k := range texts {
		if secret, ok := source[k]; ok && commandVar.MatchString(k) {
			problems = append(problems, fmt.Sprintf("%s puts %s on a command line; mount it as a file with a devnet_secret_file_ var", k, secret))
		}
	}
	if len(problems) > 0 {
		sort.Strings(problems)
		return fmt.Errorf("%s", strings.Join(problems, "\n"))
	}
	return nil
}
