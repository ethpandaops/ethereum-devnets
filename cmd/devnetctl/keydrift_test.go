package main

import (
	"slices"
	"strings"
	"testing"
)

// Upstream SSH changes don't count as stale renders; anything else does,
// including the shared authorized_keys template that sits next to them.
func TestKeyDrift(t *testing.T) {
	const base = `all:
    children:
        lighthouse:
            hosts:
                lighthouse-geth-1:
                    ansible_host: 192.0.2.1
                    bootstrap_default_user_authorized_keys_github_team_cl:
                        - alice
                        - bob
    vars:
        bootstrap_default_user_authorized_keys_github: TEMPLATE
        devnet_github_keys:
            alice: !unsafe ssh-ed25519 AAAA1
            bob: !unsafe ssh-ed25519 AAAA2
`
	for _, tc := range []struct {
		name                    string
		from, to                string
		only                    bool
		added, removed, changed []string
	}{
		{"one handle joins, one leaves", "- bob\n    vars", "- carol\n    vars", true, []string{"carol"}, []string{"bob"}, nil},
		{"rotated key", "AAAA1", "AAAA9", true, nil, nil, []string{"alice"}},
		{"host moved", "192.0.2.1", "192.0.2.7", false, nil, nil, nil},
		{"shared template changed", "github: TEMPLATE", "github: OTHER", false, nil, nil, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cur := strings.Replace(base, tc.from, tc.to, 1)
			if tc.name == "one handle joins, one leaves" {
				cur = strings.Replace(cur, "bob: !unsafe ssh-ed25519 AAAA2", "carol: !unsafe ssh-ed25519 AAAA3", 1)
			}
			if cur == base {
				t.Fatal("replacement didn't apply")
			}
			only, added, removed, changed, err := keyDrift([]byte(base), []byte(cur))
			if err != nil {
				t.Fatal(err)
			}
			if only != tc.only || !slices.Equal(added, tc.added) || !slices.Equal(removed, tc.removed) || !slices.Equal(changed, tc.changed) {
				t.Errorf("got only=%v added=%v removed=%v changed=%v, want %v %v %v %v", only, added, removed, changed, tc.only, tc.added, tc.removed, tc.changed)
			}
		})
	}
}

// A handle that gains or loses a host while keeping its keys is named, and
// keys nobody rendered are hand edits.
func TestKeyDriftHosts(t *testing.T) {
	const inv = `all:
    children:
        lighthouse:
            hosts:
                lighthouse-geth-1:
                    ansible_host: 192.0.2.1
                    bootstrap_default_user_authorized_keys_github_team_cl: [alice, bob]
                lighthouse-geth-2:
                    ansible_host: 192.0.2.2
                    bootstrap_default_user_authorized_keys_github_team_cl: [bob]
    vars:
        devnet_github_keys:
            alice: ssh-ed25519 AAAA1
            bob: ssh-ed25519 AAAA2
`
	moved := strings.Replace(inv, "team_cl: [bob]", "team_cl: [alice, bob]", 1)
	only, added, removed, changed, err := keyDrift([]byte(inv), []byte(moved))
	if err != nil || !only || added != nil || removed != nil || !slices.Equal(changed, []string{"alice"}) {
		t.Errorf("got only=%v added=%v removed=%v changed=%v err=%v, want alice changed", only, added, removed, changed, err)
	}

	// A host added on the branch, with rotated keys upstream since, is drift;
	// a key in neither master nor the fresh render is a hand edit.
	master := map[string][]any{"alice": {"ssh-ed25519 AAAA1"}, "bob": {"ssh-ed25519 AAAA2"}}
	rotated := strings.Replace(moved, "AAAA1", "AAAA7", 1)
	for _, tc := range []struct {
		name      string
		committed string
		want      []string
	}{
		{"branch moved hosts, keys as on master", moved, nil},
		{"key swapped by hand", strings.Replace(moved, "AAAA2", "EVIL", 1), []string{"bob"}},
		{"handle added by hand", strings.Replace(moved, "    vars:\n        devnet_github_keys:\n", "    vars:\n        devnet_github_keys:\n            mallory: ssh-ed25519 EVIL\n", 1), []string{"mallory"}},
	} {
		got, err := handEdited([]byte(tc.committed), []byte(rotated), master)
		if err != nil || !slices.Equal(got, tc.want) {
			t.Errorf("%s: got %v err=%v, want %v", tc.name, got, err, tc.want)
		}
	}
}
