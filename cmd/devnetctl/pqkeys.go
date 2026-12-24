package main

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"filippo.io/age"

	"github.com/ethpandaops/ethereum-devnets/internal/keys"
	"github.com/ethpandaops/ethereum-devnets/internal/pqkeys"
	"github.com/ethpandaops/ethereum-devnets/internal/s3"
	"github.com/ethpandaops/ethereum-devnets/internal/secrets"
	"github.com/ethpandaops/ethereum-devnets/internal/spec"
)

// openPQKeys opens the network's key set in the networks bucket. It reads
// with the nodes' read token, which an admin has in admin.env or the
// environment, or else, as in CI, with the deploy token sync uses. It also
// checks that the network's mnemonic is the one the set was built from:
// genesis takes the set's public keys, so validators whose keystores came
// from another mnemonic's set would never sign.
func openPQKeys(ctx context.Context, n *spec.Network, mnemonic string) (*pqkeys.Set, error) {
	if err := checkPQMnemonic(n, mnemonic); err != nil {
		return nil, err
	}
	c, err := pqBucket()
	if err != nil {
		return nil, err
	}
	set, err := pqkeys.Open(ctx, c, n.Genesis.PQKeys, leanVM(n, ""))
	if err != nil {
		return nil, err
	}
	// Keys over other ranges are other keys, and the generator and every
	// client build theirs from genesis.pq.
	if pq := n.Genesis.PQ; pq == nil || pq.XMSSLeaves != set.XMSSLeaves || pq.VRFSlots != set.VRFSlots {
		return nil, fmt.Errorf("genesis.pq must be {xmss_leaves: %q, vrf_slots: %q}, the ranges of %s", set.XMSSLeaves, set.VRFSlots, n.Genesis.PQKeys)
	}
	return set, nil
}

// leanVM is the leanVM release whose keys the client cl loads on n, or with
// no client the genesis generator. Izar's clients load 0.25 or 0.26 keys,
// which are the same, but ethlambda takes only sets named 0.26 and
// Lighthouse and the generator only 0.25.
func leanVM(n *spec.Network, cl string) string {
	switch fork, _, _ := n.Genesis.PQFork(); {
	case fork != "izar":
		return pqkeys.LeanVM024
	case cl == "ethlambda":
		return pqkeys.LeanVM026
	}
	return pqkeys.LeanVM025
}

func pqBucket() (*s3.Client, error) {
	const idEnv, secretEnv = "TF_VAR_nodes_r2_access_key_id", "TF_VAR_nodes_r2_secret_access_key"
	id, secret := strings.TrimSpace(os.Getenv(idEnv)), strings.TrimSpace(os.Getenv(secretEnv))
	if id == "" || secret == "" {
		var names []string
		for _, c := range credentials {
			names = append(names, c.Env)
		}
		file, err := readEnvFile(defaultEnvFile(), names)
		if err != nil {
			return nil, err
		}
		id, secret = file[idEnv], file[secretEnv]
	}
	if id != "" && secret != "" {
		return &s3.Client{Endpoint: r2Endpoint, Bucket: "ethereum-devnets-networks", Region: "auto", AccessKey: id, SecretKey: secret}, nil
	}
	c, err := bucketFromEnv()
	if err != nil {
		return nil, fmt.Errorf("genesis.pq_keys: reading the key set needs %s and %s (devnetctl init asks for them) or CI's bucket token: %w", idEnv, secretEnv, err)
	}
	return c, nil
}

// pqGenesisCache is what the genesis generator reads of the network's key
// set: its .json, and the .bin records of the genesis validators only, so
// genesis can't take more validators than network.yaml has.
func pqGenesisCache(n *spec.Network, mnemonic string) (map[string][]byte, error) {
	ctx := context.Background()
	set, err := openPQKeys(ctx, n, mnemonic)
	if err != nil {
		return nil, err
	}
	bin, err := set.Records(ctx, spec.Range{Start: 0, End: n.Genesis.Validators})
	if err != nil {
		return nil, err
	}
	name := filepath.Base(n.Genesis.PQKeys)
	return map[string][]byte{name + ".json": set.Params, name + ".bin": bin}, nil
}

// checkPQMnemonic checks that mnemonic is the one the network's key set was
// built from, by the fingerprint in the set's name.
func checkPQMnemonic(n *spec.Network, mnemonic string) error {
	seed, err := keys.Seed(mnemonic)
	if err != nil {
		return err
	}
	fp, _, _ := spec.PQKeySet(n.Genesis.PQKeys)
	if got := pqkeys.Fingerprint(seed); got != fp {
		return fmt.Errorf("secret_genesis_mnemonic has leanXMSS fingerprint %s, but genesis.pq_keys was built from %s; set the key set's mnemonic", got, fp)
	}
	return nil
}

// importPQKeys stores the network's keystores from its key set as batches
// under dir, encrypted to the team and CI like generated ones, so bundle
// lays them out the same way and the key set's whole archive is decrypted
// only once.
// Batches already stored are kept and must match the key set.
func importPQKeys(n *spec.Network, mnemonic, dir string, recipients []age.Recipient) error {
	if err := checkPQMnemonic(n, mnemonic); err != nil {
		return err
	}
	ids, err := secrets.Identities()
	if err != nil {
		return err
	}
	var have []keys.Key
	if exists(dir) {
		if have, err = keys.Load(dir, ids); err != nil {
			return err
		}
	}
	if len(have) >= n.Genesis.Validators {
		fmt.Printf("%s: %d keys, nothing to add\n", dir, len(have))
		return nil
	}
	start := time.Now()
	ctx := context.Background()
	set, err := openPQKeys(ctx, n, mnemonic)
	if err != nil {
		return err
	}
	all, err := set.Keystores(ctx, n.Genesis.Validators, n.Genesis.ChainID, ids)
	if err != nil {
		return err
	}
	for i := range have {
		if have[i].Pubkey != all[i].Pubkey {
			return fmt.Errorf("%s: validator %d isn't the key set's; were the batches imported from another set?", dir, i)
		}
	}
	if err := keys.Save(dir, all, len(have), keys.BatchSize, recipients); err != nil {
		return err
	}
	fmt.Printf("%s: %d keys (%d imported from %s) in %s\n", dir, len(all), len(all)-len(have), n.Genesis.PQKeys, time.Since(start).Round(time.Millisecond))
	return nil
}
