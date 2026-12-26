# Admin setup

Admins create and resize devnet infrastructure from their own laptops with
`devnetctl up`. CI never holds cloud tokens. Setting up takes five steps, once
per laptop:

1. [Install the tools](#1-install-the-tools)
2. [Get the shared credentials](#2-get-the-shared-credentials)
3. [Create your own tokens](#3-create-your-own-tokens)
4. [Get access to the secrets](#4-get-access-to-the-secrets)
5. [Run `devnetctl init`](#5-run-devnetctl-init), which asks for each
   credential and saves it

**You don't need the 1Password CLI (`op`).** `devnetctl init` asks for each
credential once and saves it on your laptop; you copy the values from the
1Password app. The CLI is an [optional alternative](#optional-the-1password-cli).

## 1. Install the tools

| Tool | Version | Why |
| --- | --- | --- |
| Go | 1.27 or later | runs `devnetctl` (`go.mod`) |
| OpenTofu | 1.13.x | creates the servers; each network's `infra/main.tf` pins it |
| SOPS | 3.12.1 or later | opens network secrets |
| age | 1.3 or later | the post-quantum key SOPS uses |
| gitleaks | any | the pre-commit hook |
| Docker | any | genesis only |

Older SOPS and age can't read the post-quantum keys this repo uses.

On macOS, with Homebrew, and Docker Desktop or OrbStack for Docker:

```bash
brew install go opentofu age sops gitleaks
```

On Linux, [Homebrew](https://brew.sh) works the same way and is the easiest
way to get new enough versions; distribution packages of SOPS and age are
often too old. Without Homebrew, download each from its releases page:
[Go](https://go.dev/dl/), [OpenTofu](https://github.com/opentofu/opentofu/releases),
[SOPS](https://github.com/getsops/sops/releases),
[age](https://github.com/FiloSottile/age/releases) and
[gitleaks](https://github.com/gitleaks/gitleaks/releases). Use Docker Engine
from your distribution or Docker's own packages.

## 2. Get the shared credentials

Ask an existing admin for access to the `ethereum-devnets` 1Password vault. It
holds what every admin needs the same copy of:

| Item | Fields | What it is |
| --- | --- | --- |
| `state-passphrase` | `password` | encrypts OpenTofu state; losing it loses every network's state |
| `r2-state-admin` | `access-key-id`, `secret-access-key` | read and write on the `ethereum-devnets-state` bucket |
| `r2-networks-nodes` | `access-key-id`, `secret-access-key` | read only on `ethereum-devnets-networks`; goes into every node's user data |
| `r2-networks-admin` | `access-key-id`, `secret-access-key` | read and write on `ethereum-devnets-networks`; `devnetctl keys publish` uploads key batches with it |

## 3. Create your own tokens

Create these yourself, with an expiry date. Your own tokens mean every change
is attributed to you, and leaving the team means revoking only yours.

| Token | Where to create it | Scope |
| --- | --- | --- |
| Hetzner | Hetzner Console, project `ethereum-devnets`, Security > API tokens | Read & Write |
| DigitalOcean | DigitalOcean, API > Tokens | custom scopes for Droplets, firewalls, tags, projects, SSH keys, and their read scopes |
| Cloudflare | Cloudflare, Account API Tokens | Zone DNS Edit and Zone SSL and Certificates Edit on `ethpandaops.io` |

Keep a copy in your Private 1Password vault. If you'll use the 1Password CLI,
name the items `ethereum-devnets-hetzner`, `ethereum-devnets-digitalocean`
and `ethereum-devnets-cloudflare`, each with the token in a field called
`credential`.

## 4. Get access to the secrets

Network secrets are encrypted with SOPS to each admin's age key. Generate a
post-quantum key:

```bash
mkdir -p ~/.config/sops/age && umask 077
age-keygen -pq -o ~/.config/sops/age/ethereum-devnets.txt
cat ~/.config/sops/age/ethereum-devnets.txt >> ~/.config/sops/age/keys.txt
age-keygen -y ~/.config/sops/age/ethereum-devnets.txt   # public key for .sops.yaml
```

Add `export SOPS_AGE_KEY_FILE="$HOME/.config/sops/age/keys.txt"` to your shell
profile. Linux SOPS already looks there, but macOS SOPS looks elsewhere by
default. Keep a copy of the secret key in your Private vault.

Then open a PR adding the public key to `.sops.yaml`. An existing admin runs
`sops updatekeys` on every `networks/*/*/*.sops.yaml` and merges it. Until
then, `devnetctl init` reports each network's secrets as FAILED; that is
expected.

## 5. Run `devnetctl init`

From the repository root:

```bash
go run ./cmd/devnetctl init
```

It checks your tools and that your age key opens every network's secrets.
Then it asks for each credential it doesn't have yet, one at a time, at a
hidden prompt:

| Prompt | Paste |
| --- | --- |
| `TF_VAR_state_passphrase` | `state-passphrase` from the shared vault |
| `AWS_ACCESS_KEY_ID`, `AWS_SECRET_ACCESS_KEY` | `r2-state-admin` from the shared vault |
| `TF_VAR_nodes_r2_access_key_id`, `TF_VAR_nodes_r2_secret_access_key` | `r2-networks-nodes` from the shared vault |
| `NETWORKS_R2_ACCESS_KEY_ID`, `NETWORKS_R2_SECRET_ACCESS_KEY` | `r2-networks-admin` from the shared vault |
| `DIGITALOCEAN_TOKEN`, `HCLOUD_TOKEN`, `CLOUDFLARE_API_TOKEN` | your own tokens |

It saves your answers to `~/.config/ethereum-devnets/admin.env`, so you're
asked only once. It then tests each credential against its service, so an
expired or mis-scoped token fails here instead of halfway through a plan, and
offers to replace any that fail. When a token expires, rerun `init` and paste
the new one.

`init` also points git at `.githooks`, whose pre-commit hook runs gitleaks on
every commit. If the hook flags a test fixture rather than a real secret, add
a `gitleaks:allow` comment on that line.

Then see [operating.md](operating.md) to create and change networks.

## How devnetctl finds your credentials

Every command that needs a credential takes it from the first of these that
has it:

1. your shell environment, such as when `op run` sets it;
2. the env file, `~/.config/ethereum-devnets/admin.env`, or the file you pass
   with `-env-file <path>`;
3. a hidden prompt, whose answer it appends to the env file.

The env file is outside any checkout, so it can't be committed. devnetctl
creates it readable only by you and refuses to read it if anyone else can.
It is still plaintext: every program you run can read it, including scripts
from package installs and AI agents. To keep one value out of it, such as the
state passphrase, delete its line; devnetctl then asks for it on every run.

Never export these in your shell profile or put them in a `.envrc`. If a
clipboard history tool such as Raycast or Alfred is running, exclude
1Password from it, since you paste credentials from there.

## Optional: the 1Password CLI

If you'd rather keep credentials off disk, devnetctl can read them from
1Password on each run instead of from the env file. Install `1password-cli`,
turn on Settings > Developer > Integrate with 1Password CLI in the app, name
your own tokens as in [step 3](#3-create-your-own-tokens), and run commands
through `infra/admin.env`, which holds 1Password references, not values:

```bash
op run --env-file infra/admin.env -- go run ./cmd/devnetctl up -network pilot-devnet-1
```

Once you approve `op`, with Touch ID on macOS or system authentication on
Linux, anything run in that terminal session can
read every item you can read until the session expires (10 minutes idle, 12
hours at most). Use a dedicated terminal window and run `op signout` when
done.
