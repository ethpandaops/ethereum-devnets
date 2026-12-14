# Admin setup

Admins create and resize devnet infrastructure from their own laptops with
`devnetctl infra`. CI never holds cloud tokens. Credentials live in 1Password
and reach OpenTofu only through `op run`, so they are never in a file, your
shell profile, or the environment of anything else you run.

## Tools

```bash
brew install 1password-cli opentofu age sops
```

In the 1Password app, turn on Settings > Developer > Integrate with 1Password
CLI, so each run unlocks with Touch ID. SOPS must be 3.12.1 or later and age
1.3 or later; older versions can't read the post-quantum keys this repo uses.

## Shared credentials

Ask an existing admin for access to the `ethereum-devnets` 1Password vault. It
holds what every admin needs the same copy of:

| Item | Fields | What it is |
| --- | --- | --- |
| `state-passphrase` | `password` | encrypts OpenTofu state; losing it loses every network's state |
| `r2-state-admin` | `access-key-id`, `secret-access-key` | read and write on the `ethereum-devnets-state` bucket |
| `r2-networks-nodes` | `access-key-id`, `secret-access-key` | read only on `ethereum-devnets-networks`; goes into every node's user data |

## Your own tokens

Create these yourself, with an expiry date, and save each in your Private vault
under exactly this name, in a field called `credential`:

| Item | Where to create it | Scope |
| --- | --- | --- |
| `ethereum-devnets-hetzner` | Hetzner Console, project `ethereum-devnets`, Security > API tokens | Read & Write |
| `ethereum-devnets-digitalocean` | DigitalOcean, API > Tokens | custom scopes for Droplets, firewalls, tags, projects, SSH keys, and their read scopes |
| `ethereum-devnets-cloudflare` | Cloudflare, Account API Tokens | Zone DNS Edit and Zone SSL and Certificates Edit on `ethpandaops.io` |

Your own tokens mean every change is attributed to you, and leaving the team
means revoking only yours.

## Secrets access

Generate a post-quantum age key and open a PR adding its public half to
`.sops.yaml`; an existing admin then runs `sops updatekeys` on every
`secrets.sops.yaml`:

```bash
mkdir -p ~/.config/sops/age && umask 077
age-keygen -pq -o ~/.config/sops/age/ethereum-devnets.txt
cat ~/.config/sops/age/ethereum-devnets.txt >> ~/.config/sops/age/keys.txt
age-keygen -y ~/.config/sops/age/ethereum-devnets.txt   # public key for .sops.yaml
```

Add `export SOPS_AGE_KEY_FILE="$HOME/.config/sops/age/keys.txt"` to your shell
profile (SOPS on macOS looks elsewhere by default), and keep a copy of the
secret key in your Private vault.

## Running

```bash
op run --env-file infra/admin.env -- go run ./cmd/devnetctl infra plan  networks/pilot/devnet-0/network.yaml
op run --env-file infra/admin.env -- go run ./cmd/devnetctl infra apply networks/pilot/devnet-0/network.yaml
```

`apply` writes `config/infra.json`; commit it in a PR.
