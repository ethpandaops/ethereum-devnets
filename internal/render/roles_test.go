package render

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestCheckRoles(t *testing.T) {
	dir := t.TempDir()
	write := func(rel, body string) {
		t.Helper()
		p := filepath.Join(dir, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	// base reaches proxy through a playbook import; proxy's lookup is one
	// render resolves, fetcher's is not and sits two roles deep.
	write("playbooks/base.yml", "- hosts: all\n  roles:\n    - ethpandaops.general.proxy\n")
	write("roles/proxy/defaults/main.yaml", "docker_nginx_proxy_conf_tmpl: \"{{ lookup('url', 'https://x') }}\"\n")
	write("roles/proxy/tasks/main.yaml", "- ansible.builtin.include_role:\n    name: ethpandaops.general.node\n")
	write("roles/node/tasks/main.yaml", "- ansible.builtin.include_role:\n    name: ethpandaops.general.fetcher\n")
	write("roles/fetcher/defaults/main.yaml", "fetcher_list: \"{{ query('ansible.builtin.url', 'https://x') }}\"\n")
	write("roles/unused/defaults/main.yaml", "unused_x: \"{{ lookup('pipe', 'date') }}\"\n")

	write("playbook.yaml", "- ansible.builtin.import_playbook: ethpandaops.general.base\n")
	err := CheckRoles(filepath.Join(dir, "playbook.yaml"), dir)
	if err == nil || !strings.Contains(err.Error(), "fetcher_list") {
		t.Fatalf("want fetcher_list reported, got %v", err)
	}
	if strings.Contains(err.Error(), "docker_nginx_proxy_conf_tmpl") || strings.Contains(err.Error(), "unused") {
		t.Errorf("reported a resolved or unreached lookup: %v", err)
	}

	write("roles/fetcher/defaults/main.yaml", "fetcher_list: []\n")
	if err := CheckRoles(filepath.Join(dir, "playbook.yaml"), dir); err != nil {
		t.Errorf("clean collection: %v", err)
	}
}
