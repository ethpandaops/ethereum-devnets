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

// runKeygen generates the network's validator keys as batches under
// <out>/<network>/keys, laid out as in the networks bucket. Keys already
// there are kept, so a network that grows gets only its new validators, and
// a move between nodes never regenerates anything. Keys in the legacy
// per-keystore layout are converted into batches unchanged, so every node's
// validators file stays the same. A network on a precomputed key set
// (genesis.pq_keys) imports its keystores instead.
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
	recipients, err := sopsRecipients(filepath.Join(repoRoot(path), ".sops.yaml"))
	if err != nil {
		return err
	}
	dir := filepath.Join(out, n.Name, "keys")
	// A network on a precomputed key set has no BLS keys at all.
	if n.Genesis.PQKeys != "" {
		return importPQKeys(n, vals[0], dir, recipients)
	}
	seed, err := keys.Seed(vals[0])
	if err != nil {
		return fmt.Errorf("%s: %w", secretsPath, err)
	}
	var have []keys.Key
	stored, converted := 0, 0
	if exists(dir) {
		ids, err := secrets.Identities()
		if err != nil {
			return err
		}
		if have, err = keys.Load(dir, ids); err != nil {
			return err
		}
		stored = len(have)
		// sync pull fetches the legacy layout only while the batches don't
		// cover it yet, such as before the first conversion or after one
		// that stopped halfway.
		if exists(filepath.Join(dir, "pubkeys.json")) {
			legacy, err := keys.LoadLegacy(dir, ids)
			if err != nil {
				return err
			}
			for i := range min(len(have), len(legacy)) {
				if have[i].Pubkey != legacy[i].Pubkey {
					return fmt.Errorf("%s: validator %d differs between batches and the legacy keystores", dir, i)
				}
			}
			if len(legacy) > len(have) {
				converted = len(legacy) - len(have)
				have = append(have, legacy[len(have):]...)
			}
		}
		// Keys from another mnemonic would never match genesis.
		if len(have) > 0 {
			if p, err := keys.Pubkey(seed, 0); err != nil || have[0].Pubkey != p {
				return fmt.Errorf("%s: validator 0 doesn't derive from this network's mnemonic", dir)
			}
		}
	}
	// The set gets the keys too, which only keys publish does.
	if n.Genesis.BLSKeys != "" && len(have) < n.Genesis.Validators {
		return fmt.Errorf("%s: %d of %d keys published; run devnetctl keys publish -network %s", dir, len(have), n.Genesis.Validators, n.Name)
	}
	start := time.Now()
	if len(have) < n.Genesis.Validators {
		added, err := keys.Generate(seed, len(have), n.Genesis.Validators)
		if err != nil {
			return err
		}
		have = append(have, added...)
	}
	if len(have) == stored {
		fmt.Printf("%s: %d keys, nothing to add\n", dir, len(have))
		return nil
	}
	if err := keys.Save(dir, have, stored, keys.BatchSize, recipients); err != nil {
		return err
	}
	fmt.Printf("%s: %d keys (%d converted from keystores, %d new) in %s\n", dir, len(have), converted, len(have)-stored-converted, time.Since(start).Round(time.Millisecond))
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
