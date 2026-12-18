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
// key edits show against an inventory whose other settings differ.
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

	hostMoved := strings.Replace(inv, "192.0.2.2", "192.0.2.9", 1)
	if same, err := sameSSHKeys([]byte(inv), []byte(hostMoved)); err != nil || !same {
		t.Errorf("a moved host changed the SSH keys: same=%v err=%v", same, err)
	}
	for _, edit := range []string{moved, strings.Replace(hostMoved, "AAAA2", "EVIL", 1)} {
		if same, err := sameSSHKeys([]byte(inv), []byte(edit)); err != nil || same {
			t.Errorf("missed an SSH key edit: same=%v err=%v", same, err)
		}
	}
}
