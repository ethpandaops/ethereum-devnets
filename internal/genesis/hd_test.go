package genesis

import (
	"slices"
	"testing"

	"github.com/ethpandaops/ethereum-devnets/internal/secrets"
)

// Hardhat's and Anvil's default accounts, from their published test mnemonic.
func TestMnemonicKey(t *testing.T) {
	const mnemonic = "test test test test test test test test test test test junk"
	for i, want := range map[uint32]string{
		0: "ac0974bec39a17e36ba4a6b4d238ff944bacb478cbed5efcae784d7bf4f2ff80",
		1: "59c6995e998f97a5a0044966f0945389dc9e86dae88c7a8412f4603b6b78690d",
	} {
		got, err := MnemonicKey(mnemonic, i)
		if err != nil || got != want {
			t.Errorf("account %d: got %s, %v; want %s", i, got, err, want)
		}
	}
}

// A tool's account must be premined, its own, and kept in a key
// kubernetes.sops.yaml accepts, or the tool runs unfunded or never deploys.
func TestToolingAccounts(t *testing.T) {
	seen := map[uint32]string{}
	for key, i := range ToolingAccounts {
		if i >= PremineAccounts {
			t.Errorf("%s: account %d is not premined", key, i)
		}
		if other, ok := seen[i]; ok {
			t.Errorf("%s and %s share account %d", key, other, i)
		}
		seen[i] = key
		if !slices.Contains(secrets.KubernetesSecrets, key) {
			t.Errorf("%s is not in secrets.KubernetesSecrets", key)
		}
	}
}
