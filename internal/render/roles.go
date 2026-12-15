package render

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"

	"gopkg.in/yaml.v3"
)

// ResolvedRoleDefaults are role defaults that fetch something on the host and
// that Inventory replaces with what render fetched once.
var ResolvedRoleDefaults = []string{
	"bootstrap_default_user_authorized_keys",
	"docker_nginx_proxy_conf_tmpl",
}

// allowedTaskLookups are network lookups in role tasks that never run on a
// node, keyed by role, with the reason.
var allowedTaskLookups = map[string]string{
	"bootstrap": "ifconfig.me runs only when Ansible can't connect, and a node connects to itself",
}

var (
	networkLookup = regexp.MustCompile(`(lookup|query)\(\s*'(ansible\.builtin\.)?(url|pipe)'|(lookup|query)\(\s*'ethpandaops\.general\.url_cached'`)
	roleRef       = regexp.MustCompile(`ethpandaops\.general\.([a-z0-9_]+)`)
	dynamicRole   = regexp.MustCompile(`ethpandaops\.general\.\{\{`)
)

// CheckRoles fails on any network or command lookup in the roles the node
// playbook reaches in the collection at dir, other than those render
// resolves. Such a lookup runs on every node, on every run: 1,000 nodes
// fetching from GitHub, or getting different answers.
func CheckRoles(playbook, dir string) error {
	raw, err := os.ReadFile(playbook)
	if err != nil {
		return err
	}
	var queue []string
	problems := follow(&queue, nil, string(raw), playbook)
	seen := map[string]bool{}
	for len(queue) > 0 {
		name := queue[0]
		queue = queue[1:]
		if seen[name] {
			continue
		}
		seen[name] = true
		// A reference may name a playbook, such as bootstrap_server.
		found := false
		for _, pb := range []string{"playbooks/" + name + ".yml", "playbooks/" + name + ".yaml"} {
			if b, err := os.ReadFile(filepath.Join(dir, pb)); err == nil {
				found = true
				problems = follow(&queue, problems, string(b), pb)
			}
		}
		roleDir := filepath.Join(dir, "roles", name)
		if _, err := os.Stat(roleDir); err != nil {
			if !found {
				problems = append(problems, fmt.Sprintf("ethpandaops.general.%s: no such role or playbook in %s", name, dir))
			}
			continue
		}
		files, _ := filepath.Glob(filepath.Join(roleDir, "tasks", "*.y*ml"))
		sub, _ := filepath.Glob(filepath.Join(roleDir, "tasks", "*", "*.y*ml"))
		for _, f := range append(files, sub...) {
			b, err := os.ReadFile(f)
			if err != nil {
				return err
			}
			rel, _ := filepath.Rel(dir, f)
			problems = follow(&queue, problems, string(b), rel)
			if networkLookup.Match(b) {
				if _, ok := allowedTaskLookups[name]; !ok {
					problems = append(problems, fmt.Sprintf("%s: a task fetches over the network or runs a command on the node", rel))
				}
			}
		}
		defaults, _ := filepath.Glob(filepath.Join(roleDir, "defaults", "main.y*ml"))
		for _, f := range defaults {
			b, err := os.ReadFile(f)
			if err != nil {
				return err
			}
			var vars map[string]any
			if err := yaml.Unmarshal(b, &vars); err != nil {
				return fmt.Errorf("%s: %w", f, err)
			}
			for k, v := range vars {
				if networkLookup.MatchString(flatten(v)) && !slices.Contains(ResolvedRoleDefaults, k) {
					rel, _ := filepath.Rel(dir, f)
					problems = append(problems, fmt.Sprintf("%s: %s fetches over the network or runs a command on the node; resolve it in render", rel, k))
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

// follow queues the roles and playbooks text names, and records file as a
// problem when one is chosen by a variable.
func follow(queue *[]string, problems []string, text, file string) []string {
	names, ok := refs(text)
	*queue = append(*queue, names...)
	if !ok {
		problems = append(problems, file+": a role is chosen by a variable, which this check can't follow")
	}
	return problems
}

// refs lists the collection roles and playbooks text names. It reports false
// when text also picks one by a variable.
func refs(text string) ([]string, bool) {
	var out []string
	for _, m := range roleRef.FindAllStringSubmatch(text, -1) {
		out = append(out, m[1])
	}
	return out, !dynamicRole.MatchString(text)
}
