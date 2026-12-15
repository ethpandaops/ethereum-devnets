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

	"github.com/tyler-smith/go-bip39"
	"gopkg.in/yaml.v3"

	"github.com/ethpandaops/ethereum-devnets/internal/render"
	"github.com/ethpandaops/ethereum-devnets/internal/secrets"
)

// runSecretsInit writes whichever of a network's two secrets files is
// missing and keeps the ones that exist.
//
// secrets.sops.yaml gets values only this network should have, generated,
// and with -from the shared credentials the host playbook references, such as
// Docker Hub, xatu or the nginx login, copied from another SOPS file.
// ingress.sops.yaml gets the network's own Loki and remote-write passwords,
// which platform also reads to create the network's ingress users.
//
// The plaintext goes to sops on stdin and never touches disk, and only key
// names are printed.
func runSecretsInit(path, from string) error {
	dir := filepath.Dir(path)
	root := repoRoot(path)

	dest := filepath.Join(dir, "secrets.sops.yaml")
	if exists(dest) {
		fmt.Printf("%s: exists, kept\n", dest)
	} else {
		out, copied, err := networkSecrets(path, from)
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
		return nil
	}
	ingress := map[string]any{}
	for _, k := range secrets.IngressSecrets {
		ingress[k] = map[string]any{"password": randomHex(32)}
	}
	if err := writeSops(root, dest, ingress); err != nil {
		return err
	}
	fmt.Printf("%s: generated %s\n", dest, strings.Join(secrets.IngressSecrets, ", "))
	return nil
}

func networkSecrets(path, from string) (out map[string]any, copied []string, err error) {
	entropy, err := bip39.NewEntropy(256)
	if err != nil {
		return nil, nil, err
	}
	mnemonic, err := bip39.NewMnemonic(entropy)
	if err != nil {
		return nil, nil, err
	}
	out = map[string]any{
		"secret_genesis_mnemonic":    mnemonic,
		"secret_bootnodoor_seed":     randomHex(32),
		"secret_upgradoor_seed":      randomHex(32),
		"secret_cert_encryption_psk": randomHex(32),
	}
	if from != "" {
		src, err := secrets.Load(from)
		if err != nil {
			return nil, nil, err
		}
		ansibleDir := filepath.Join(repoRoot(path), "ansible")
		varsDirs := append([]string{filepath.Join(ansibleDir, "group_vars")}, render.OverrideDirs(filepath.Dir(path))...)
		refs, err := render.SecretRefs(varsDirs, filepath.Join(ansibleDir, "playbook.yaml"), sortedKeys(src))
		if err != nil {
			return nil, nil, err
		}
		for _, names := range refs {
			for _, n := range names {
				if _, ok := out[n]; !ok && !slices.Contains(secrets.IngressSecrets, n) {
					out[n] = src[n]
					copied = append(copied, n)
				}
			}
		}
		sort.Strings(copied)
	}
	// Tooling in Kubernetes logs in to nodes with the team's shared login, so
	// a new one is only for networks started without -from.
	if _, ok := out["secret_nginx_shared_basic_auth"]; !ok {
		out["secret_nginx_shared_basic_auth"] = map[string]any{"name": "devnet", "password": randomHex(16)}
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
