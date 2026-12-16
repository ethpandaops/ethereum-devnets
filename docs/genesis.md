# Genesis allocations

Every network's genesis premines the accounts below. The mnemonic accounts come from the network's `secret_genesis_mnemonic` in `secrets.sops.yaml`, at the derivation path `m/44'/60'/0'/0/<index>`. Their addresses differ per network, so the table lists what each account is for, not its address. To see a network's addresses, decrypt its mnemonic and derive them, or look up a funded account's key in the file named below.

## Mnemonic accounts 0 to 20 hold 1,000,000,000 ETH each

| Index | Used by | Key lives in |
|---|---|---|
| 0 to 9 | Free for the team: manual transactions, contract deployments, faucets run by hand | derive from the mnemonic |
| 10 | spamoor, which sends the network's transaction load | `kubernetes.sops.yaml` as `secret_spamoor_privkey` |
| 11 | assertoor, which funds its test wallets | `kubernetes.sops.yaml` as `secret_assertoor_privkey` |
| 12 | the PoW faucet at `faucet.<network>` | `kubernetes.sops.yaml` as `secret_faucet_privkey` |
| 13 | faucet-agents' payouts, at `faucet-agents.<network>` | `kubernetes.sops.yaml` as `secret_faucet_agents_privkey` |
| 14 | faucet-agents' REST wallet | `kubernetes.sops.yaml` as `secret_faucet_agents_rest_privkey` |
| 15 to 20 | Free; claim one here before giving it to a tool | derive from the mnemonic |

The generator premines exactly these 21 accounts (`genesis.PremineAccounts`). A tool that needs a funded key gets one of the free indexes: add it to `genesis.ToolingAccounts` in `internal/genesis/hd.go`, to `secrets.KubernetesSecrets`, and to this table, then run `devnetctl secrets init -network <network>`, which adds the missing key to an existing network's `kubernetes.sops.yaml`. Core ArgoCD reads that file with a classic X25519 key, so only keys the Kubernetes tooling needs go there, never the mnemonic.

## Other premined accounts

| Account | Balance | What it is |
|---|---|---|
| `0x9a97ee9d32a0d68406e32b34c92afb81ce2bc467` | 100,000 ETH | Arbitrum, as in template-devnets |
| `0x107781Bc6FA8f66B843f4216fd6D5862D3aa4fcd` | 100,000 ETH | Optimism, as in template-devnets |
| `0x118A1030baf8Fa56f9B8235C163d3112FA8c3b89` | 100,000 ETH | Lido, as in template-devnets |
| address of `secret_buildoor_wallet_privkey` | 1,000,000 ETH | buildoor's wallet, which pays the builder deposits; only on networks with builders |

The genesis also holds the system contracts and precompiles the generator adds, each with code or a 1 wei balance. Validators are separate: the first `genesis.validators` keys of the same mnemonic are the genesis validators, and `network.yaml`'s `validators:` map says which node runs each.
