package render

import (
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"

	"github.com/ethpandaops/ethereum-devnets/internal/spec"
)

// The node playbook's group_vars load, every coredevs roster is found, and a
// new controller lookup fails render instead of running on 1,000 nodes.
func TestLoadGroupVars(t *testing.T) {
	gv, err := LoadGroupVars("../../ansible/group_vars")
	if err != nil {
		t.Fatal(err)
	}
	if got := gv.Rosters["nimbusel"]; len(got) != 1 || got[0].Team != "nimbus" || got[0].Var != "bootstrap_default_user_authorized_keys_github_team_el" {
		t.Errorf("nimbusel roster = %+v, want the nimbus team as team_el", got)
	}
	if got := gv.Rosters["all"]; len(got) != 1 || got[0].Team != "ethpandaops" {
		t.Errorf("all roster = %+v, want the ethpandaops team", got)
	}

	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, "geth.yaml"), []byte(
		"ok: \"{{ lookup('file', eth_testnet_config_local_dir_src + '/genesis.json') }}\"\n"+
			"bad:\n  - \"{{ lookup('ansible.builtin.url', 'http://ifconfig.me/ip') }}\"\n"), 0o644)
	_, err = LoadGroupVars(dir)
	if err == nil || !strings.Contains(err.Error(), "bad uses a controller lookup") || strings.Contains(err.Error(), "ok uses") {
		t.Errorf("err = %v, want only bad rejected", err)
	}
}

// Bootnodes serve DNS but are not ethereum nodes; a pair's clients nest
// under consensus_node and execution_node like the template's inventory.
func TestGroups(t *testing.T) {
	g := Groups([]Host{
		{Name: "bootnode-1", Group: "bootnode", Bootnode: true},
		{Name: "lodestar-reth-1", Group: "lodestar-reth", CL: "lodestar", EL: "reth", Arch: "arm64"},
		{Name: "buildoor-lodestar-reth-1", Group: "buildoor-lodestar-reth", CL: "lodestar", EL: "reth", Builder: true},
	})
	checks := map[string][]string{
		"dns_server": {"bootnode"},
		"lodestar":   {"buildoor_lodestar_reth", "lodestar_reth"},
		"reth":       {"buildoor_lodestar_reth", "lodestar_reth"},
		"buildoor":   {"buildoor_lodestar_reth"},
		// buildoor at the client groups' depth, so its priority decides.
		"consensus_node": {"buildoor", "lodestar"},
		"execution_node": {"reth"},
		"ethereum_node":  {"consensus_node", "execution_node"},
	}
	for name, want := range checks {
		if g[name] == nil || !slices.Equal(g[name].Children, want) {
			t.Errorf("%s children = %v, want %v", name, g[name], want)
		}
	}
	if !slices.Equal(g["arm"].Hosts, []string{"lodestar-reth-1"}) {
		t.Errorf("arm = %v", g["arm"].Hosts)
	}
	if g["buildoor"].Vars["ansible_group_priority"] != 100 {
		t.Errorf("buildoor vars = %v, want ansible_group_priority 100", g["buildoor"].Vars)
	}
}

// group_vars/all outranks the inventory's all:vars, so a network var also
// set there would silently lose to the shared default.
func TestNetworkVarsNotShadowed(t *testing.T) {
	d, err := spec.LoadDefaults()
	if err != nil {
		t.Fatal(err)
	}
	files, _ := filepath.Glob("../../ansible/group_vars/all/*.yaml")
	for _, f := range files {
		raw, _ := os.ReadFile(f)
		var vars map[string]any
		if err := yaml.Unmarshal(raw, &vars); err != nil {
			t.Fatal(err)
		}
		set := append(slices.Collect(maps.Keys(NetworkVars(&spec.Network{Name: "pilot-devnet-0"}, d))), ResolvedRoleDefaults...)
		for _, k := range append(set, "ansible_become") {
			if _, ok := vars[k]; ok {
				t.Errorf("%s sets %s, which devnetctl render sets per network", f, k)
			}
		}
	}
}

// SSH rosters take a team's Protocol Guild and manual members only, never
// the GitHub org members coredevs also lists, merged case-insensitively.
func TestHTTPSourcesRosterSkipsOrgMembers(t *testing.T) {
	bySource := map[string]string{
		"protocol-guild": "michaelsproul\nrealbigsean\n",
		"manual":         "AgeManning\nmichaelsproul\n",
		"github-org":     "kirk-baird\n",
		"":               "AgeManning\nkirk-baird\nmichaelsproul\nrealbigsean\n",
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v1/users/lighthouse" || r.URL.Query().Get("format") != "txt" {
			http.NotFound(w, r)
			return
		}
		_, _ = w.Write([]byte(bySource[r.URL.Query().Get("source")]))
	}))
	defer srv.Close()
	got, err := HTTPSources(srv.URL).Roster("lighthouse")
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"AgeManning", "michaelsproul", "realbigsean"}; !slices.Equal(got, want) {
		t.Errorf("roster = %v, want %v", got, want)
	}
}
