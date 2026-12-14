package render

import (
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"time"

	"gopkg.in/yaml.v3"
)

// Paths on a node, where the applier unpacks its bundle and decrypts secrets.
// The copied group_vars read genesis files with file lookups from
// eth_testnet_config_local_dir_src; with --connection=local those lookups run
// on the node itself, against the bundle.
const (
	NodeNetworkConfigDir = "/var/lib/devnet/bundle/network-config/"
	NodeValidatorKeysDir = "/run/devnet/secrets/validator_keys"
)

var (
	lookupRe    = regexp.MustCompile(`\b(lookup|query)\(`)
	bundleFile  = regexp.MustCompile(`lookup\('(ansible\.builtin\.)?file',\s*eth_testnet_config_local_dir_src\b`)
	rosterQuery = regexp.MustCompile(`(?s)^\{\{\s*\(query\('ethpandaops\.general\.url_cached',\s*coredevs_api_url\s*~\s*'/api/v1/users/([a-z0-9_-]+)\?format=txt'\)\s*\|\s*select\s*\|\s*list\)\s*\+\s*([a-z0-9_]+)\s*\}\}$`)
)

// Roster is a coredevs SSH roster that render fetches in place of the
// controller: the variable it sets, the coredevs team, and the variable
// holding handles not yet in the registry.
type Roster struct {
	Var, Team, Extra string
}

// GroupVars is the node playbook's inventory group_vars, read for the
// lookups render must replace.
type GroupVars struct {
	// Rosters by group name, such as geth or all.
	Rosters map[string][]Roster
	// Extras are the literal lists of handles not yet in the registry.
	Extras map[string][]string
}

// LoadGroupVars reads host/inventory/group_vars and fails on any controller
// lookup render can't resolve. Genesis variables are skipped, because only CI
// runs the genesis role.
func LoadGroupVars(dir string) (*GroupVars, error) {
	gv := &GroupVars{Rosters: map[string][]Roster{}, Extras: map[string][]string{}}
	files, err := filepath.Glob(filepath.Join(dir, "*.yaml"))
	if err != nil {
		return nil, err
	}
	more, _ := filepath.Glob(filepath.Join(dir, "all", "*.yaml"))
	files = append(files, more...)
	var problems []string
	for _, f := range files {
		raw, err := os.ReadFile(f)
		if err != nil {
			return nil, err
		}
		var vars map[string]any
		if err := yaml.Unmarshal(raw, &vars); err != nil {
			return nil, fmt.Errorf("%s: %w", f, err)
		}
		group := strings.TrimSuffix(filepath.Base(f), ".yaml")
		if filepath.Base(filepath.Dir(f)) == "all" {
			group = "all"
		}
		for name, v := range vars {
			if list, ok := v.([]any); ok && (strings.HasSuffix(name, "extra_github_users") || name == "github_all_extra_users") {
				for _, x := range list {
					gv.Extras[name] = append(gv.Extras[name], fmt.Sprint(x))
				}
			}
			s := flatten(v)
			if !lookupRe.MatchString(s) || strings.HasPrefix(name, "ethereum_genesis_") {
				continue
			}
			if m := rosterQuery.FindStringSubmatch(strings.TrimSpace(s)); m != nil {
				gv.Rosters[group] = append(gv.Rosters[group], Roster{Var: name, Team: m[1], Extra: m[2]})
				continue
			}
			if len(lookupRe.FindAllString(s, -1)) == len(bundleFile.FindAllString(s, -1)) {
				continue
			}
			rel, _ := filepath.Rel(filepath.Dir(dir), f)
			problems = append(problems, fmt.Sprintf("%s: %s uses a controller lookup render can't resolve", rel, name))
		}
	}
	if len(problems) > 0 {
		sort.Strings(problems)
		return nil, fmt.Errorf("%s", strings.Join(problems, "\n"))
	}
	return gv, nil
}

// flatten joins every string inside v, so nested lookups are found too.
func flatten(v any) string {
	switch x := v.(type) {
	case string:
		return x
	case []any:
		var b strings.Builder
		for _, e := range x {
			b.WriteString(flatten(e) + "\n")
		}
		return b.String()
	case map[string]any:
		var b strings.Builder
		for _, e := range x {
			b.WriteString(flatten(e) + "\n")
		}
		return b.String()
	}
	return ""
}

// RosterVars are the roster variables for a host in the given groups, with
// the team handles fetched and the extra handles appended. Inventory host
// vars outrank group_vars, so these replace the lookups.
func (gv *GroupVars) RosterVars(groups []string, fetch func(team string) ([]string, error)) (map[string]any, error) {
	out := map[string]any{}
	for _, g := range groups {
		for _, r := range gv.Rosters[g] {
			handles, err := fetch(r.Team)
			if err != nil {
				return nil, err
			}
			out[r.Var] = append(slices.Clone(handles), gv.Extras[r.Extra]...)
		}
	}
	return out, nil
}

// CoredevsFetcher fetches team rosters from the coredevs registry once each.
func CoredevsFetcher(baseURL string) func(string) ([]string, error) {
	cache := map[string][]string{}
	client := &http.Client{Timeout: 30 * time.Second}
	return func(team string) ([]string, error) {
		if h, ok := cache[team]; ok {
			return h, nil
		}
		url := baseURL + "/api/v1/users/" + team + "?format=txt"
		resp, err := client.Get(url)
		if err != nil {
			return nil, err
		}
		defer resp.Body.Close()
		body, err := io.ReadAll(resp.Body)
		if err != nil {
			return nil, err
		}
		if resp.StatusCode != http.StatusOK {
			return nil, fmt.Errorf("%s: %s", url, resp.Status)
		}
		var handles []string
		for _, l := range strings.Split(string(body), "\n") {
			if l = strings.TrimSpace(l); l != "" {
				handles = append(handles, l)
			}
		}
		cache[team] = handles
		return handles, nil
	}
}
