# Admin setup

Admins create and resize devnet infrastructure from their own laptops with
`devnetctl up`. CI never holds cloud tokens. Credentials live in 1Password.
`devnetctl` takes each credential from, in order:

1. the environment, such as when `op run` sets it (below);
2. its env file, `~/.config/ethereum-devnets/admin.env` unless you pass
   `-env-file <path>`;
3. a hidden prompt, whose answer it appends to that env file.

The env file is outside any checkout so it can't be committed. devnetctl
creates it readable only by you and refuses to read it if anyone else can.
It is still plaintext: every program you run can read it, including scripts
from package installs and AI agents. To keep a value out of it, such as the
state passphrase, delete its line; devnetctl then asks for it every run.
Never export these in your shell profile or put them in a `.envrc`.

## Tools

The repository's `Brewfile` lists every tool, the 1Password CLI included:

```bash
brew bundle          # install what's missing
brew bundle check    # list what's missing, install nothing
```

Go must be 1.27 or later, as `go.mod` requires, and OpenTofu 1.13.x, as each
network's `infra/main.tf` pins. SOPS must be 3.12.1 or later and age 1.3 or
later; older versions can't read the post-quantum keys this repo uses. Genesis
also needs Docker running, from Docker Desktop or OrbStack.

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
`.sops.yaml`. An existing admin then runs `sops updatekeys` on every
`networks/*/*/*.sops.yaml` (`secrets`, `ingress` and `kubernetes`) and merges
your PR. Until then, `devnetctl init` reports each network's secrets as
FAILED; that is expected.

```bash
mkdir -p ~/.config/sops/age && umask 077
age-keygen -pq -o ~/.config/sops/age/ethereum-devnets.txt
cat ~/.config/sops/age/ethereum-devnets.txt >> ~/.config/sops/age/keys.txt
age-keygen -y ~/.config/sops/age/ethereum-devnets.txt   # public key for .sops.yaml
```

Add `export SOPS_AGE_KEY_FILE="$HOME/.config/sops/age/keys.txt"` to your shell
profile (SOPS on macOS looks elsewhere by default), and keep a copy of the
secret key in your Private vault.

## Check your setup

From the repository root:

```bash
go run ./cmd/devnetctl init
```

It checks the tools, that your age key opens every network's secrets, and
asks for each credential it lacks, copied from the 1Password app. It then
tests every credential against its service, so an expired or mis-scoped token
fails here instead of halfway through a plan, and offers to replace one that
fails. It also points git at `.githooks`, whose pre-commit hook
runs gitleaks on every commit, so install gitleaks first (`brew
bundle`). If the hook flags a test fixture rather than a real secret, add a
`gitleaks:allow` comment on that line. Rerun it whenever a token expires. If a clipboard history tool such as
Raycast or Alfred is running, exclude 1Password from it.

Then see [operating.md](operating.md) to create and change networks.

## Optional: the 1Password CLI

To skip the prompts, install `1password-cli`, turn on Settings > Developer >
Integrate with 1Password CLI in the app, and run through `infra/admin.env`:

```bash
op run --env-file infra/admin.env -- go run ./cmd/devnetctl up -network pilot-devnet-1
```

Once you approve `op` with Touch ID, anything run in that terminal session can
read every item you can read until the session expires (10 minutes idle, 12
hours at most). Use a dedicated terminal window and run `op signout` when done.
