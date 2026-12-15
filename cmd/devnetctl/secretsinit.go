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

// runSecretsInit writes a new network's secrets.sops.yaml. Values only this
// network should have are generated; shared credentials, such as Docker Hub,
// xatu or the nginx login, are copied from another SOPS file. The plaintext goes
// to sops on stdin and never touches disk, and only key names are printed.
func runSecretsInit(path, from string) error {
	dest := filepath.Join(filepath.Dir(path), "secrets.sops.yaml")
	if _, err := os.Stat(dest); err == nil {
		return fmt.Errorf("%s exists; edit it with sops edit", dest)
	}
	entropy, err := bip39.NewEntropy(256)
	if err != nil {
		return err
	}
	mnemonic, err := bip39.NewMnemonic(entropy)
	if err != nil {
		return err
	}
	out := map[string]any{
		"secret_genesis_mnemonic":    mnemonic,
		"secret_bootnodoor_seed":     randomHex(32),
		"secret_upgradoor_seed":      randomHex(32),
		"secret_cert_encryption_psk": randomHex(32),
	}

	var copied []string
	if from != "" {
		src, err := secrets.Load(from)
		if err != nil {
			return err
		}
		host := filepath.Join(repoRoot(path), "host")
		refs, err := render.SecretRefs(filepath.Join(host, "inventory", "group_vars"), filepath.Join(host, "playbook.yaml"), sortedKeys(src))
		if err != nil {
			return err
		}
		for _, names := range refs {
			for _, n := range names {
				if _, ok := out[n]; !ok {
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
	var generated []string
	for _, k := range sortedKeys(out) {
		if !slices.Contains(copied, k) {
			generated = append(generated, k)
		}
	}

	plain, err := yaml.Marshal(out)
	if err != nil {
		return err
	}
	abs, err := filepath.Abs(dest)
	if err != nil {
		return err
	}
	var enc, stderr bytes.Buffer
	cmd := exec.Command("sops", "encrypt", "--filename-override", abs, "--input-type", "yaml", "--output-type", "yaml")
	cmd.Dir = repoRoot(path)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = bytes.NewReader(plain), &enc, &stderr
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("sops encrypt: %v\n%s", err, strings.TrimSpace(stderr.String()))
	}
	if !bytes.Contains(enc.Bytes(), []byte("\nsops:")) {
		return errors.New("sops encrypt: output is not a SOPS file")
	}
	if err := os.WriteFile(dest, enc.Bytes(), 0o644); err != nil {
		return err
	}
	fmt.Printf("%s: generated %s\n", dest, strings.Join(generated, ", "))
	if len(copied) > 0 {
		fmt.Printf("%s: copied from %s: %s\n", dest, from, strings.Join(copied, ", "))
	}
	return nil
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
