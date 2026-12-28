package main

import (
	"bytes"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"sort"
	"strings"

	"github.com/decred/dcrd/dcrec/secp256k1/v4"
	"github.com/tyler-smith/go-bip39"
	"gopkg.in/yaml.v3"

	"github.com/ethpandaops/ethereum-devnets/internal/genesis"
	"github.com/ethpandaops/ethereum-devnets/internal/render"
	"github.com/ethpandaops/ethereum-devnets/internal/secrets"
)

// runSecretsInit writes whichever of a network's secrets files is missing
// and keeps the ones that exist, except that kubernetes.sops.yaml also gets
// any keys it lacks.
//
// secrets.sops.yaml gets values only this network should have, generated,
// and with -from the shared credentials the host playbook references, such as
// Docker Hub or xatu, copied from another SOPS file. Builder keys are never
// copied: the wallet is premined in genesis and the builder keys register on
// chain, so each network gets its own.
// ingress.sops.yaml gets the network's own Loki and remote-write passwords,
// which platform also reads to create the network's ingress users.
// kubernetes.sops.yaml gets the nodes' shared nginx login and the private
// keys of the premined accounts spamoor and assertoor spend, derived from the
// genesis mnemonic; mgmt ArgoCD's devnet plugin reads it for the tooling.
//
// shared holds the credentials to copy, such as another network's
// decrypted SOPS files, and from names where they came from; both are empty
// for a network started without.
//
// The plaintext goes to sops on stdin and never touches disk, and only key
// names are printed.
func runSecretsInit(path string, shared map[string]any, from string) error {
	dir := filepath.Dir(path)
	root := repoRoot(path)

	dest := filepath.Join(dir, "secrets.sops.yaml")
	if exists(dest) {
		fmt.Printf("%s: exists, kept\n", dest)
	} else {
		out, copied, err := networkSecrets(path, shared)
		if err != nil {
			return err
		}
		if err := writeSops(root, dest, out); err != nil {
			return err
		}
		var generated []string
		for _, k := range sortedKeys(out) {
			if !slices.Contains(copied, k) {
				generated = append(generated, k)
			}
		}
		fmt.Printf("%s: generated %s\n", dest, strings.Join(generated, ", "))
		if len(copied) > 0 {
			fmt.Printf("%s: copied from %s: %s\n", dest, from, strings.Join(copied, ", "))
		}
	}

	dest = filepath.Join(dir, "ingress.sops.yaml")
	if exists(dest) {
		fmt.Printf("%s: exists, kept\n", dest)
	} else {
		ingress := map[string]any{}
		for _, k := range secrets.IngressSecrets {
			ingress[k] = map[string]any{"password": randomHex(32)}
		}
		if err := writeSops(root, dest, ingress); err != nil {
			return err
		}
		fmt.Printf("%s: generated %s\n", dest, strings.Join(secrets.IngressSecrets, ", "))
	}

	// kubernetes.sops.yaml gets any of its keys it lacks, so an existing
	// network picks up keys added since it started.
	dest = filepath.Join(dir, "kubernetes.sops.yaml")
	kube := map[string]any{}
	if exists(dest) {
		var err error
		if kube, err = secrets.Load(dest); err != nil {
			return err
		}
	}
	var added []string
	if _, ok := kube["secret_nginx_shared_basic_auth"]; !ok {
		// Tooling in Kubernetes logs in to nodes with the team's shared login,
		// so take it from -from; a new one is only for networks started without.
		kube["secret_nginx_shared_basic_auth"] = map[string]any{"name": "devnet", "password": randomHex(16)}
		how := "generated"
		if v, ok := shared["secret_nginx_shared_basic_auth"]; ok {
			kube["secret_nginx_shared_basic_auth"], how = v, "copied from "+from
		}
		added = append(added, "secret_nginx_shared_basic_auth ("+how+")")
	}
	source := filepath.Join(dir, "secrets.sops.yaml")
	all, err := secrets.Load(source)
	if err != nil {
		return err
	}
	m, err := secrets.Require(all, source, "secret_genesis_mnemonic")
	if err != nil {
		return err
	}
	accounts, err := ensureToolingAccounts(kube, m[0])
	if err != nil {
		return fmt.Errorf("%s: %w", dest, err)
	}
	added = append(added, accounts...)
	if len(added) == 0 {
		fmt.Printf("%s: exists, kept\n", dest)
		return nil
	}
	if err := writeSops(root, dest, kube); err != nil {
		return err
	}
	fmt.Printf("%s: added %s\n", dest, strings.Join(added, ", "))
	return nil
}

// Changing the mnemonic after new leaves tooling spending from accounts
// genesis won't fund. Never replace an existing wallet automatically.
func ensureToolingAccounts(kube map[string]any, mnemonic string) ([]string, error) {
	var added, mismatched []string
	for name, index := range genesis.ToolingAccounts {
		key, err := genesis.MnemonicKey(mnemonic, index)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", name, err)
		}
		if existing, ok := kube[name]; ok {
			if existing != key {
				mismatched = append(mismatched, name)
			}
			continue
		}
		kube[name] = key
		added = append(added, fmt.Sprintf("%s (mnemonic account %d)", name, index))
	}
	if len(mismatched) > 0 {
		sort.Strings(mismatched)
		return nil, fmt.Errorf("%s do not match secret_genesis_mnemonic; verify the mnemonic, then before launch remove only the mismatched entries and rerun devnetctl secrets init", strings.Join(mismatched, ", "))
	}
	sort.Strings(added)
	return added, nil
}

func networkSecrets(path string, src map[string]any) (out map[string]any, copied []string, err error) {
	entropy, err := bip39.NewEntropy(256)
	if err != nil {
		return nil, nil, err
	}
	mnemonic, err := bip39.NewMnemonic(entropy)
	if err != nil {
		return nil, nil, err
	}
	builderEntropy, err := bip39.NewEntropy(256)
	if err != nil {
		return nil, nil, err
	}
	builderMnemonic, err := bip39.NewMnemonic(builderEntropy)
	if err != nil {
		return nil, nil, err
	}
	wallet, err := secp256k1.GeneratePrivateKey()
	if err != nil {
		return nil, nil, err
	}
	out = map[string]any{
		"secret_genesis_mnemonic":          mnemonic,
		"secret_bootnodoor_seed":           randomHex(32),
		"secret_upgradoor_seed":            randomHex(32),
		"secret_cert_encryption_psk":       randomHex(32),
		"secret_buildoor_builder_mnemonic": builderMnemonic,
		"secret_buildoor_wallet_privkey":   hex.EncodeToString(wallet.Serialize()),
	}
	if len(src) > 0 {
		ansibleDir := filepath.Join(repoRoot(path), "ansible")
		varsDirs := append([]string{filepath.Join(ansibleDir, "group_vars")}, render.OverrideDirs(filepath.Dir(path))...)
		refs, err := render.SecretRefs(varsDirs, filepath.Join(ansibleDir, "playbook.yaml"), sortedKeys(src))
		if err != nil {
			return nil, nil, err
		}
		for _, names := range refs {
			for _, n := range names {
				if _, ok := out[n]; !ok && !slices.Contains(secrets.IngressSecrets, n) && !slices.Contains(secrets.KubernetesSecrets, n) {
					out[n] = src[n]
					copied = append(copied, n)
				}
			}
		}
		sort.Strings(copied)
	}
	return out, copied, nil
}

// writeSops encrypts values with the .sops.yaml rule for dest and writes them
// there.
func writeSops(root, dest string, values map[string]any) error {
	plain, err := yaml.Marshal(values)
	if err != nil {
		return err
	}
	abs, err := filepath.Abs(dest)
	if err != nil {
		return err
	}
	var enc, stderr bytes.Buffer
	cmd := exec.Command("sops", "encrypt", "--filename-override", abs, "--input-type", "yaml", "--output-type", "yaml")
	cmd.Dir = root
	cmd.Stdin, cmd.Stdout, cmd.Stderr = bytes.NewReader(plain), &enc, &stderr
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("sops encrypt: %v\n%s", err, strings.TrimSpace(stderr.String()))
	}
	if !bytes.Contains(enc.Bytes(), []byte("\nsops:")) {
		return errors.New("sops encrypt: output is not a SOPS file")
	}
	return os.WriteFile(dest, enc.Bytes(), 0o644)
}

func exists(p string) bool {
	_, err := os.Stat(p)
	return err == nil
}

func randomHex(n int) string {
	b := make([]byte, n)
	rand.Read(b)
	return hex.EncodeToString(b)
}

func sortedKeys(m map[string]any) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}
