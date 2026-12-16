# Working in ethereum-devnets

Read [README.md](README.md) for what this repo is and
[docs/operating.md](docs/operating.md) for how to do common tasks. This file
holds the rules.

## Secrets

- Never print, log, echo or commit a secret value, not even in a scratch
  file, a test fixture, a commit message or a chat reply. Print key names,
  addresses or public keys only.
- Secrets live in `networks/*/*/{secrets,ingress,kubernetes}.sops.yaml`.
  Change them with `sops set` or `devnetctl secrets init`, which take
  plaintext on stdin. Never write a decrypted copy to disk; `sops -d` to a
  file, or an editor that saves `.decrypted~` copies, leaves one behind.
- Admin credentials live in `~/.config/ethereum-devnets/admin.env`. Don't
  read it, and don't export its values in a shell you share with other tools.
- Plaintext overrides in `networks/*/*/ansible/` and `kubernetes/*.yaml` must
  never hold a secret; `devnetctl validate` rejects the known secret
  variables there.

## Files you edit and files you don't

- Edit `network.yaml`, the network's `ansible/` and `kubernetes/<tool>.yaml`
  overrides, its `infra/*.tf`, and the shared `ansible/`, `defaults/` and Go
  code.
- Never edit `config/` or `kubernetes/<tool>/` under a network: `devnetctl
  render` writes them, and CI fails when they differ from a fresh render.
  After changing anything they come from, run `go run ./cmd/devnetctl
  render` and commit the result with the change.
- Genesis (`config/network-config/`) is generated once. Regenerating it after
  launch forks the network off its own nodes.
- A change to the shared `ansible/`, `defaults/` or `cmd/devnet-applier`
  reaches every network's nodes on the next push. A change inside one
  network's directory reaches only that network.

## Pushing deploys

A push to `master` deploys to live nodes, and `devnetctl up` applies cloud
infrastructure. Don't push, run `up`, or run `infra apply` unless a person
asked for it in this session. Commit locally and say what is waiting.

## Checks

Run these before committing; CI runs the same:

```bash
gofmt -l cmd internal          # must print nothing
go vet ./... && go test ./...
go run ./cmd/devnetctl validate
go run ./cmd/devnetctl render  # then git status: nothing under networks/ may change
```

`validate` and `render` need no credentials. `infra plan` needs an admin's
credentials and is read-only.

## Conventions

- `devnetctl` commands name their network with `-network`, such as
  `-network pilot-devnet-0`.
- Node names are `<cl>-<el>-<n>`, or `buildoor-<cl>-<el>-<n>` for builders.
  Names are never reused; add and remove nodes with `devnetctl nodes`.
- Validator ranges are half-open: `0-250` is validators 0 to 249. Every
  genesis validator is on one node or listed in `unassigned`.
- New Kubernetes tools get a chart under `defaults/tooling/<tool>/` and their
  derived values in `internal/render/tooling.go`; a network turns them on in
  `tooling:`.
- Nodes run Debian 13. Anything that reaches the network on a node retries,
  because it runs on hundreds of nodes at once.
