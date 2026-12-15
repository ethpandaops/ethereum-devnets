package render

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// A network's ansible/ overrides may set any variable render leaves to
// group_vars, for a group or host the network has, but not a rendered
// variable or a secret. A secret an override references reaches only the
// hosts it applies to.
func TestOverrides(t *testing.T) {
	hosts := []Host{
		{Name: "lighthouse-geth-1", Group: "lighthouse-geth", CL: "lighthouse", EL: "geth"},
		{Name: "lighthouse-geth-2", Group: "lighthouse-geth", CL: "lighthouse", EL: "geth"},
	}
	inv := inventoryYAML(Groups(hosts), map[string]map[string]any{
		"lighthouse-geth-1": {"validator_keys_expected_range": "0-100"},
		"lighthouse-geth-2": {"validator_keys_expected_range": "100-200"},
	})
	inv["all"].(map[string]any)["vars"] = map[string]any{"ethereum_network_name": "pilot-devnet-0"}

	write := func(dir string, files map[string]string) {
		os.RemoveAll(dir)
		for name, body := range files {
			p := filepath.Join(dir, "ansible", name)
			os.MkdirAll(filepath.Dir(p), 0o755)
			if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
				t.Fatal(err)
			}
		}
	}
	dir := t.TempDir()
	write(dir, map[string]string{
		"group_vars/lighthouse.yaml":       "lighthouse_container_command_extra_args: [--foo]\n",
		"group_vars/all/logs.yaml":         "docker_log_max_size: 50m\n",
		"host_vars/lighthouse-geth-2.yaml": "nginx_password: \"{{ secret_nginx_shared_basic_auth.password }}\"\n",
	})
	if err := CheckOverrides(dir, inv); err != nil {
		t.Fatalf("valid overrides rejected: %v", err)
	}
	refs, err := SecretRefs(OverrideDirs(dir), "../../ansible/playbook.yaml", []string{"secret_nginx_shared_basic_auth"})
	if err != nil {
		t.Fatal(err)
	}
	all := map[string]any{"secret_nginx_shared_basic_auth": "p"}
	groups := Groups(hosts)
	if _, ok := NodeSecrets(all, refs, append(NodeGroups(groups, "lighthouse-geth-2"), "lighthouse-geth-2"))["secret_nginx_shared_basic_auth"]; !ok {
		t.Error("the host its host_vars names lacks the secret")
	}
	if _, ok := NodeSecrets(all, refs, append(NodeGroups(groups, "lighthouse-geth-1"), "lighthouse-geth-1"))["secret_nginx_shared_basic_auth"]; ok {
		t.Error("another host got the secret of lighthouse-geth-2's host_vars")
	}

	for name, files := range map[string]map[string]string{
		"unknown group":   {"group_vars/prysm.yaml": "a: 1\n"},
		"unknown host":    {"host_vars/lighthouse-geth-3.yaml": "a: 1\n"},
		"rendered host":   {"host_vars/lighthouse-geth-1.yaml": "validator_keys_expected_range: 0-200\n"},
		"rendered all":    {"group_vars/all.yaml": "ethereum_network_name: other\n"},
		"secret":          {"group_vars/geth.yaml": "secret_dockerhub: {token: x}\n"},
		"stray directory": {"group-vars/geth.yaml": "a: 1\n"},
		"not yaml":        {"group_vars/geth.yml": "a: 1\n"},
	} {
		write(dir, files)
		var err error
		if err = CheckOverrides(dir, inv); err == nil {
			t.Errorf("%s: accepted", name)
		} else if !strings.Contains(err.Error(), filepath.Join(dir, "ansible")) {
			t.Errorf("%s: error doesn't name the file: %v", name, err)
		}
	}
}
