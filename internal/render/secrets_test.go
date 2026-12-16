package render

import (
	"os"
	"path/filepath"
	"slices"
	"testing"
)

// Against the real group_vars: each node gets the secrets its groups use, a
// Nethermind node gets Nethermind's, and no node gets a CI-only seed even
// though group_vars/all references the mnemonic for the genesis role.
func TestNodeSecrets(t *testing.T) {
	hosts := []Host{
		{Name: "bootnode-1", Group: "bootnode", Bootnode: true},
		{Name: "lighthouse-geth-1", Group: "lighthouse-geth", CL: "lighthouse", EL: "geth"},
		{Name: "prysm-nethermind-1", Group: "prysm-nethermind", CL: "prysm", EL: "nethermind"},
		{Name: "buildoor-lighthouse-geth-1", Group: "buildoor-lighthouse-geth", CL: "lighthouse", EL: "geth", Builder: true},
	}
	groups := Groups(hosts)
	if g := NodeGroups(groups, "prysm-nethermind-1"); !slices.Contains(g, "nethermind") || !slices.Contains(g, "ethereum_node") || slices.Contains(g, "geth") {
		t.Fatalf("groups of prysm-nethermind-1: %v", g)
	}
	all := map[string]any{
		"secret_genesis_mnemonic":        "m",
		"secret_upgradoor_seed":          "u",
		"secret_dockerhub":               map[string]any{"username": "x", "token": "y"},
		"secret_nginx_shared_basic_auth": map[string]any{"name": "n", "password": "p"},
		"nethermind_seq_api_key":         "k",
		"secret_zerossl":                 "z",
		"secret_buildoor_wallet_privkey": "w",
	}
	names := make([]string, 0, len(all))
	for k := range all {
		names = append(names, k)
	}
	refs, err := SecretRefs([]string{"../../ansible/group_vars"}, "../../ansible/playbook.yaml", names)
	if err != nil {
		t.Fatal(err)
	}
	got := func(host string) map[string]any { return NodeSecrets(all, refs, NodeGroups(groups, host)) }
	for _, h := range []string{"bootnode-1", "lighthouse-geth-1", "prysm-nethermind-1"} {
		s := got(h)
		for _, n := range CIOnlySecrets {
			if _, ok := s[n]; ok {
				t.Errorf("%s got %s", h, n)
			}
		}
		if _, ok := s["secret_dockerhub"]; !ok {
			t.Errorf("%s lacks secret_dockerhub, which the playbook uses", h)
		}
	}
	if _, ok := got("prysm-nethermind-1")["nethermind_seq_api_key"]; !ok {
		t.Error("the Nethermind node lacks nethermind_seq_api_key")
	}
	if _, ok := got("lighthouse-geth-1")["nethermind_seq_api_key"]; ok {
		t.Error("a geth node got nethermind_seq_api_key")
	}
	if _, ok := got("buildoor-lighthouse-geth-1")["secret_buildoor_wallet_privkey"]; !ok {
		t.Error("the builder lacks its wallet key")
	}
	if _, ok := got("lighthouse-geth-1")["secret_buildoor_wallet_privkey"]; ok {
		t.Error("a node that isn't a builder got the builder wallet key")
	}
	if _, ok := got("bootnode-1")["secret_zerossl"]; !ok {
		t.Error("the DNS server lacks secret_zerossl")
	}
	if _, ok := got("lighthouse-geth-1")["secret_zerossl"]; ok {
		t.Error("an Ethereum node got the DNS server's secret_zerossl")
	}
}

// A secret may reach a container's environment or a file, never its command
// line, whether a command names it directly or through another variable. The
// real group_vars must pass.
func TestCheckCommandSecrets(t *testing.T) {
	names := []string{"tx_fuzz_txs_privkey", "nethermind_seq_api_key", "nethermind_seq_server", "nethermind_push_gateway"}
	if err := CheckCommandSecrets([]string{"../../ansible/group_vars"}, names); err != nil {
		t.Fatalf("real group_vars: %v", err)
	}
	for name, c := range map[string]struct {
		vars string
		ok   bool
	}{
		"direct":         {"x_container_command: ['--pw={{ secret_a.password }}']\n", false},
		"network secret": {"x_command_extra_args: ['--sk={{ tx_fuzz_txs_privkey }}']\n", false},
		"through a var":  {"x_entrypoint: ['run', '{{ url }}']\nurl: '{{ user }}@h'\nuser: 'u:{{ secret_a.password }}'\n", false},
		"environment":    {"x_container_env: {K: '{{ secret_a.password }}'}\nx_container_command: [run]\n", true},
		"file":           {"devnet_secret_file_x: {name: x, content: '{{ secret_a.password }}'}\nx_container_command: ['--pw-file=/x']\n", true},
	} {
		dir := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir, "x.yaml"), []byte(c.vars), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := CheckCommandSecrets([]string{dir}, names); (err == nil) != c.ok {
			t.Errorf("%s: got %v", name, err)
		}
	}
}
