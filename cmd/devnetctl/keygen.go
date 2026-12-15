package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"filippo.io/age"
	"gopkg.in/yaml.v3"

	"github.com/ethpandaops/ethereum-devnets/internal/keys"
	"github.com/ethpandaops/ethereum-devnets/internal/secrets"
	"github.com/ethpandaops/ethereum-devnets/internal/spec"
)

// runKeygen generates the network's validator keystores under
// <out>/<network>/keys, laid out as in the networks bucket. Keys already
// there are kept, so a network that grows gets only its new validators, and
// a move between nodes never regenerates anything.
func runKeygen(n *spec.Network, path, out string) error {
	secretsPath := filepath.Join(filepath.Dir(path), "secrets.sops.yaml")
	all, err := secrets.Load(secretsPath)
	if err != nil {
		return err
	}
	vals, err := secrets.Require(all, secretsPath, "secret_genesis_mnemonic")
	if err != nil {
		return err
	}
	seed, err := keys.Seed(vals[0])
	if err != nil {
		return fmt.Errorf("%s: %w", secretsPath, err)
	}
	recipients, err := sopsRecipients(filepath.Join(repoRoot(path), ".sops.yaml"))
	if err != nil {
		return err
	}
	dir := filepath.Join(out, n.Name, "keys")
	var have []keys.Key
	if _, err := os.Stat(filepath.Join(dir, "pubkeys.json")); err == nil {
		ids, err := secrets.Identities()
		if err != nil {
			return err
		}
		if have, err = keys.Load(dir, ids); err != nil {
			return err
		}
		// Keys from another mnemonic would never match genesis.
		if p, err := keys.Pubkey(seed, 0); err != nil || len(have) == 0 || have[0].Pubkey != p {
			return fmt.Errorf("%s: validator 0 doesn't derive from this network's mnemonic", dir)
		}
	}
	if len(have) >= n.Genesis.Validators {
		fmt.Printf("%s: %d keys, nothing to add\n", dir, len(have))
		return nil
	}
	start := time.Now()
	added, err := keys.Generate(seed, len(have), n.Genesis.Validators)
	if err != nil {
		return err
	}
	if err := keys.Save(dir, append(have, added...), recipients); err != nil {
		return err
	}
	fmt.Printf("%s: %d keys (%d new) in %s\n", dir, len(have)+len(added), len(added), time.Since(start).Round(time.Millisecond))
	return nil
}

// sopsRecipients are the age1pq1 recipients .sops.yaml lists: the team and
// CI, who may read every network's secrets.
func sopsRecipients(path string) ([]age.Recipient, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var doc any
	if err := yaml.Unmarshal(raw, &doc); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	var out []age.Recipient
	for _, s := range secrets.Values(doc) {
		if !strings.HasPrefix(s, "age1pq1") {
			continue
		}
		r, err := age.ParseHybridRecipient(s)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", path, err)
		}
		out = append(out, r)
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("%s: no age1pq1 recipients", path)
	}
	return out, nil
}
