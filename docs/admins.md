# Admin setup

Admins create and resize devnet infrastructure from their own laptops with
`devnetctl infra`. CI never holds cloud tokens. Credentials live in 1Password.
`devnetctl infra` takes each credential from, in order:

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

```bash
brew install opentofu age sops
```

SOPS must be 3.12.1 or later and age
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

Run these from the repository root. A new network:

```bash
go run ./cmd/devnetctl new
```

It asks which network to start from (the newest by default), the family and
name (the next free `devnet-N` by default), the genesis validator count and
the forks. It copies the source's nodes, images, tooling, `ansible/` and
`kubernetes/*.yaml` overrides and `infra/main.tf`, and its shared service
credentials. The mnemonic, seeds, passwords and builder keys only this
network uses are always new. Edit the new `network.yaml` if the nodes should differ, then let
`new` run `up`, or run it yourself.

Every change after that, such as adding hosts or changing images, is: edit
`network.yaml`, then

```bash
go run ./cmd/devnetctl up -network <family>-<name>
git push
```

Add and remove hosts with `nodes`, which picks names that never clash with a
running host; the network is its name or its path:

```bash
go run ./cmd/devnetctl nodes add -network pilot-devnet-0 -count 2 -cloud digitalocean lighthouse-geth
go run ./cmd/devnetctl nodes add -network pilot-devnet-0 -builder teku-nethermind
go run ./cmd/devnetctl nodes remove -network pilot-devnet-0 nimbus-ethrex-1
```

Removing a node that still holds validators fails; move its ranges to another
node or to `unassigned` first.

Nodes push metrics to VictoriaMetrics and container logs to Loki unless
`network.yaml` turns either off, at launch or later:

```yaml
shipping: {metrics: false, logs: false}
```

Render, commit and push as for any change. Nodes then drop Prometheus's
remote write and remove the Vector container; setting it back to `true`
restores both.

`up` checks for `tofu`, `sops`, `git`, Docker (only before genesis) and that
your age key opens the network's secrets before it changes anything. Then it
adds missing secrets, plans the infrastructure and shows what it creates,
changes and destroys, generates genesis the first time, renders, and commits
the network's directory. It asks before applying, before genesis, and before
committing; destroying or replacing anything needs you to type the network's
name. Every step skips what's already done, so rerun it after a failure. It
never pushes: the push is what deploys.

The first run asks for the credentials it lacks; copy them from the 1Password
app. If a clipboard history tool such as Raycast or Alfred is running,
exclude 1Password from it.

The single steps are still there, such as `devnetctl infra plan|apply`,
`genesis`, `render` and `secrets init`, for when you want just one.

### Optional: the 1Password CLI

To skip the prompts, install `1password-cli`, turn on Settings > Developer >
Integrate with 1Password CLI in the app, and run through `infra/admin.env`:

```bash
op run --env-file infra/admin.env -- go run ./cmd/devnetctl up -network pilot-devnet-0
```

Once you approve `op` with Touch ID, anything run in that terminal session can
read every item you can read until the session expires (10 minutes idle, 12
hours at most). Use a dedicated terminal window and run `op signout` when done.
