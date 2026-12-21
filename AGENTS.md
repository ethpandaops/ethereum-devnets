# Working in ethereum-devnets

Read [README.md](README.md) for what this repo is and
[docs/operating.md](docs/operating.md) for how to do common tasks. This file
holds the rules.

## Secrets

- Never print, log, echo or commit a secret value, not even in a scratch
  file, a test fixture, a commit message or a chat reply. Print key names,
  addresses or public keys only.
- Secrets live in `networks/*/*/{secrets,ingress,kubernetes}.sops.yaml`.
  `devnetctl secrets init -network <network>` generates missing ones. To set
  one by hand, pass it on stdin, never as an argument: `sops set
  --value-stdin <file> '["secret_x"]'`, where the value is JSON, so a string
  keeps its quotes. Never write a decrypted copy to disk; `sops -d` to a
  file, or an editor that saves `.decrypted~` copies, leaves one behind.
- Admin credentials live in `~/.config/ethereum-devnets/admin.env`. Don't
  read it, and don't export its values in a shell you share with other tools.
- A secret reaches a container as a mounted file, never a flag. Define
  `devnet_secret_file_<x>: {name, content}` in the group's group_vars, which
  the playbook writes to `{{ devnet_secret_files_dir }}/<name>`, and mount
  it through the tool's file or `--config` option. Use an environment
  variable only when the tool has no file option. `devnetctl validate`
  fails when a command, entrypoint or `*_args` variable uses a secret,
  directly or through other variables.
- Every container's output on a node ships to ClickHouse after Vector masks
  the node's secret values. Don't run throwaway containers on nodes that
  print anything secret-shaped, fake or not.
- Plaintext overrides in `networks/*/*/ansible/` and `kubernetes/*.yaml` must
  never hold a secret. `devnetctl validate` rejects the known secret
  variables in `ansible/` only; nothing checks `kubernetes/*.yaml`, where a
  secret is referenced as a `<path:...>` placeholder.

## Files you edit and files you don't

- Edit `network.yaml`, the network's `ansible/` and `kubernetes/<tool>.yaml`
  overrides, its `infra/*.tf`, and the shared `ansible/`, `defaults/` and Go
  code.
- Never edit `config/` or `kubernetes/<tool>/` under a network: `devnetctl
  render` writes them, and CI fails when they differ from a fresh render.
  After changing anything they come from, run `go run ./cmd/devnetctl
  render` and commit the result with the change.
- Never edit `networks-archive/`: `devnetctl down` moves a network there,
  without its secrets, as a record of how it was set up. Nothing deploys it.
- Genesis (`config/network-config/`) is generated once. Regenerating it after
  launch forks the network off its own nodes. The one hand edit allowed after
  launch is blob retention, `MIN_EPOCHS_FOR_BLOB_SIDECARS_REQUESTS` and
  `MIN_EPOCHS_FOR_DATA_COLUMN_SIDECARS_REQUESTS` in `config.yaml`. Beacon
  containers carry the file's hash, so the deploy recreates every one at
  once, outside upgradoor's gated roll.
- A change to the shared `ansible/`, `defaults/` or `cmd/devnet-applier`
  reaches every network's nodes on the next merge. A change inside one
  network's directory reaches only that network.

## Merging deploys

Master only takes pull requests, and merging one deploys to live nodes.
`devnetctl up` applies cloud infrastructure. Don't merge a pull request, run
`up`, or run `infra apply` unless a person asked for it in this session.
Pushing a branch and opening a pull request deploy nothing. Commit on a
branch and say what is waiting.

## Checks

Run these before committing; CI runs the same:

```bash
gofmt -l cmd internal          # must print nothing
go vet ./... && go test ./...
go run ./cmd/devnetctl validate
go run ./cmd/devnetctl render  # then git status: nothing under networks/ may change
```

`devnetctl diff` shows what the change does to each network and fails on
unsafe ones, such as validators moved between nodes in one merge; CI runs it
on pull requests.

`validate` and `render` need no credentials. `infra plan` needs an admin's
credentials and is read-only.

Render fetches the coredevs SSH rosters and GitHub keys into each
`inventory.yaml`, so it needs network access, and it can change files on a
clean tree when someone's keys change. That is upstream drift, not your
change. `devnetctl render -check` tells you: it lists key-only drift and
fails on other differences, including SSH keys edited by hand. Leave
key-only drift out of your commit; CI only notices it, and the `ssh-keys`
workflow keeps a `chore(render): refresh SSH keys` pull request open for
it.

## Conventions

- `devnetctl` commands name their network with `-network`, such as
  `-network pilot-devnet-1`.
- Pull request titles are `type(scope): summary`, such as
  `fix(orb-devnet-0): lodestar proposes local blocks only`. Scope a change
  to one network's directory by that network, and a shared change by its
  area, never a network. The `pr-title` check enforces it; CONTRIBUTING.md
  has the table.
- Node names are `<cl>-<el>-<n>`, or `buildoor-<cl>-<el>-<n>` for builders.
  Add and remove nodes with `devnetctl nodes`, which never picks the name of
  a host that still runs.
- Validator ranges are half-open: `0-250` is validators 0 to 249. Every
  genesis validator is on one node or listed in `unassigned`.
- A new Kubernetes tool needs its chart and shared values in
  `defaults/tooling/<tool>/`, its name in the `tooling` enum in
  `schema/network.schema.json`, its derived values in the `values` map of
  `render.Tooling` in `internal/render/tooling.go`, and an entry in
  `toolCharts` in `internal/spec/spec.go` if it ships several charts. A
  network turns it on in `tooling:`.
- Nodes run Debian 13. Anything that reaches the network on a node retries,
  because it runs on hundreds of nodes at once.
