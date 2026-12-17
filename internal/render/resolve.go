package render

import (
	"fmt"
	"io"
	"net/http"
	"regexp"
	"slices"
	"sort"
	"strings"
	"time"
)

// Paths on a node, where the applier unpacks its bundle and decrypts secrets.
// The copied group_vars read genesis files with file lookups from
// eth_testnet_config_local_dir_src; with --connection=local those lookups run
// on the node itself, against the bundle.
const (
	NodeNetworkConfigDir = "/var/lib/devnet/bundle/network-config/"
	// Validator keys go to disk, root-only: clients read them from their
	// data directories anyway, and 50,000 small files would hold about
	// 400 MB of a tmpfs.
	NodeValidatorKeysDir = "/var/lib/devnet/validator_keys"
	// A post-quantum network's cache records: sparse files that clients
	// mount read-only. They aren't secret.
	NodePQKeysDir = "/var/lib/devnet/pq_keys"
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

// LoadGroupVars reads the shared ansible/group_vars, then a network's
// override directories, and fails on any controller lookup render can't
// resolve. Genesis variables are skipped, because only CI runs the genesis
// role. Only the shared group_vars may hold coredevs roster queries; an
// override sets the extra handles instead, which replace the shared list.
func LoadGroupVars(dir string, overrides ...string) (*GroupVars, error) {
	gv := &GroupVars{Rosters: map[string][]Roster{}, Extras: map[string][]string{}}
	var problems []string
	for i, d := range append([]string{dir}, overrides...) {
		files, err := ReadVarsDir(d)
		if err != nil {
			return nil, err
		}
		extras := map[string][]string{}
		for _, f := range files {
			for name, v := range f.Vars {
				if list, ok := v.([]any); ok && (strings.HasSuffix(name, "extra_github_users") || name == "github_all_extra_users") {
					extras[name] = []string{}
					for _, x := range list {
						extras[name] = append(extras[name], fmt.Sprint(x))
					}
				}
				s := flatten(v)
				if !lookupRe.MatchString(s) {
					continue
				}
				if m := rosterQuery.FindStringSubmatch(strings.TrimSpace(s)); m != nil && i == 0 {
					gv.Rosters[f.Scope] = append(gv.Rosters[f.Scope], Roster{Var: name, Team: m[1], Extra: m[2]})
					continue
				}
				if len(lookupRe.FindAllString(s, -1)) == len(bundleFile.FindAllString(s, -1)) {
					continue
				}
				problems = append(problems, fmt.Sprintf("%s: %s uses a controller lookup render can't resolve", f.Path, name))
			}
		}
		for name, list := range extras {
			if i == 0 {
				gv.Extras[name] = append(gv.Extras[name], list...)
			} else {
				gv.Extras[name] = list
			}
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

// Sources fetch what the controller's lookups fetched, once per render.
type Sources struct {
	// Roster returns a coredevs team's GitHub handles.
	Roster func(team string) ([]string, error)
	// Keys returns a GitHub user's public SSH keys, one per line.
	Keys func(user string) (string, error)
	// URL returns a document's body.
	URL func(url string) (string, error)
}

// rosterSources are the coredevs sources whose members get SSH on nodes.
var rosterSources = []string{"protocol-guild", "manual"}

// HTTPSources fetches from coredevs and GitHub, caching each answer.
func HTTPSources(coredevsURL string) Sources {
	cache := map[string]string{}
	get := func(url string) (string, error) {
		if b, ok := cache[url]; ok {
			return b, nil
		}
		b, err := httpGet(url)
		if err != nil {
			return "", err
		}
		cache[url] = b
		return b, nil
	}
	return Sources{
		// Only the Protocol Guild and manual sources: coredevs also folds in
		// whole GitHub orgs, such as sigp for Lighthouse, which reach well
		// past the client devs who need SSH on devnet nodes.
		Roster: func(team string) ([]string, error) {
			seen := map[string]bool{}
			var handles []string
			for _, source := range rosterSources {
				body, err := get(coredevsURL + "/api/v1/users/" + team + "?format=txt&source=" + source)
				if err != nil {
					return nil, err
				}
				for _, l := range strings.Split(body, "\n") {
					if l = strings.TrimSpace(l); l != "" && !seen[strings.ToLower(l)] {
						seen[strings.ToLower(l)] = true
						handles = append(handles, l)
					}
				}
			}
			slices.SortFunc(handles, func(a, b string) int { return strings.Compare(strings.ToLower(a), strings.ToLower(b)) })
			return handles, nil
		},
		Keys: func(user string) (string, error) {
			body, err := get("https://github.com/" + user + ".keys")
			return strings.TrimSpace(body), err
		},
		URL: get,
	}
}

// httpGet retries, since one failed request would fail the whole render.
func httpGet(url string) (string, error) {
	client := &http.Client{Timeout: 30 * time.Second}
	var last error
	for attempt := 0; attempt < 5; attempt++ {
		if attempt > 0 {
			time.Sleep(time.Duration(attempt) * 2 * time.Second)
		}
		resp, err := client.Get(url)
		if err != nil {
			last = err
			continue
		}
		body, err := io.ReadAll(resp.Body)
		resp.Body.Close()
		switch {
		case err != nil:
			last = err
		case resp.StatusCode == http.StatusOK:
			return string(body), nil
		case resp.StatusCode == http.StatusNotFound:
			return "", fmt.Errorf("%s: %s", url, resp.Status)
		default:
			last = fmt.Errorf("%s: %s", url, resp.Status)
		}
	}
	return "", last
}

// AuthorizedKeysTemplate replaces the bootstrap role's default for
// bootstrap_default_user_authorized_keys, which fetches github.com/<user>.keys
// on the node. It renders the same file from devnet_github_keys, which
// render fills once per network.
const AuthorizedKeysTemplate = `{% for key in bootstrap_default_user_authorized_keys_plain %}{{ key }}
{% endfor %}{% for user in bootstrap_default_user_authorized_keys_github %}# github:{{ user }}
{{ devnet_github_keys[user] }}
{% endfor %}`

var githubHandle = regexp.MustCompile(`^[A-Za-z0-9](-?[A-Za-z0-9]){0,38}$`)

// GitHubKeys fetches the keys of every handle the given host vars name.
func GitHubKeys(hostVars []map[string]any, src Sources) (map[string]string, error) {
	out := map[string]string{}
	for _, v := range hostVars {
		for k, x := range v {
			if !strings.HasPrefix(k, "bootstrap_default_user_authorized_keys_github_") {
				continue
			}
			list, _ := x.([]string)
			for _, user := range list {
				if _, ok := out[user]; ok {
					continue
				}
				if !githubHandle.MatchString(user) {
					return nil, fmt.Errorf("%s: %q is not a GitHub handle", k, user)
				}
				keys, err := src.Keys(user)
				if err != nil {
					return nil, err
				}
				out[user] = keys
			}
		}
	}
	return out, nil
}
