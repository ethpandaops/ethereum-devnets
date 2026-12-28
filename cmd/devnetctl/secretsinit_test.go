package main

import (
	"strings"
	"testing"

	"github.com/tyler-smith/go-bip39"

	"github.com/ethpandaops/ethereum-devnets/internal/genesis"
)

func TestToolingAccountsAfterMnemonicChange(t *testing.T) {
	entropy := make([]byte, 32)
	first, err := bip39.NewMnemonic(entropy)
	if err != nil {
		t.Fatal(err)
	}
	entropy[0]++
	second, err := bip39.NewMnemonic(entropy)
	if err != nil {
		t.Fatal(err)
	}
	const name = "secret_faucet_privkey"
	kube := map[string]any{}
	if _, err := ensureToolingAccounts(kube, first); err != nil {
		t.Fatal(err)
	}
	original := kube[name]
	if original == nil {
		t.Fatal("missing faucet wallet")
	}
	if added, err := ensureToolingAccounts(kube, first); err != nil || len(added) != 0 {
		t.Fatalf("unchanged mnemonic: added %v, error %v", added, err)
	}
	_, err = ensureToolingAccounts(kube, second)
	if err == nil || !strings.Contains(err.Error(), name) || strings.Contains(err.Error(), original.(string)) {
		t.Fatal("expected a mismatch identifying the wallet by name only")
	}
	if kube[name] != original {
		t.Fatal("replaced existing faucet wallet")
	}
}

// A new network never copies its source's builder keys, though the playbook
// references them: its wallet is premined in
// genesis and its builder keys register on chain.
func TestNetworkSecretsBuilderKeysAreNew(t *testing.T) {
	const srcMnemonic = "abandon abandon abandon abandon abandon abandon abandon abandon abandon abandon abandon about"
	const srcWallet = "4c0883a69102937d6231471b5dbb6204fe5129617082792ae468d01a3f362318"
	src := map[string]any{
		"secret_buildoor_builder_mnemonic": srcMnemonic,
		"secret_buildoor_wallet_privkey":   srcWallet,
	}
	out, copied, err := networkSecrets("../../networks/pilot/devnet-1/network.yaml", src)
	if err != nil {
		t.Fatal(err)
	}
	m, _ := out["secret_buildoor_builder_mnemonic"].(string)
	w, _ := out["secret_buildoor_wallet_privkey"].(string)
	if m == srcMnemonic || !bip39.IsMnemonicValid(m) || len(strings.Fields(m)) != 24 {
		t.Errorf("builder mnemonic: copied or invalid (%d words)", len(strings.Fields(m)))
	}
	if w == srcWallet || len(w) != 64 {
		t.Errorf("wallet key: copied or not 64 hex characters")
	}
	if _, err := genesis.Address(w); err != nil {
		t.Errorf("wallet key: %v", err)
	}
	for _, k := range copied {
		if strings.HasPrefix(k, "secret_buildoor_") {
			t.Errorf("copied %s from the source network", k)
		}
	}
}
