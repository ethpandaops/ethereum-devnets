# Contributing

**Pull requests are open to ethPandaOps collaborators only.** A merged pull
request deploys straight to live devnet nodes, so every change goes through
the team.

If you're on a client team or otherwise use these devnets, open an issue
instead, with one of the two forms:

- **Report a problem with a devnet**: a node, client, tool or the network
  itself isn't behaving.
- **Request a change**: a new client image, more nodes, a tool, a config
  change, or a new devnet.

Name the network and be exact, such as the full image reference you want,
and we'll make the change. Don't paste secrets into an issue.

SSH access to nodes isn't requested here: it comes from your client team's
list in [ethpandaops/coredevs](https://github.com/ethpandaops/coredevs). Once
you're on it, the nodes pick up your GitHub keys on their next deploy.

Collaborators: see [docs/operating.md](docs/operating.md) for how to change a
network, and [AGENTS.md](AGENTS.md) for the rules.

## Branch names

Push branches to this repository as `<github-username>/<work>`, such as
`qu0b/grandine-pq`, so anyone can tell whose a branch is. The branches the
`collection` and `ssh-keys` workflows open are the exception.

## Pull request titles

A pull request is squash-merged, so its title becomes the commit message on
master. The `pr-title` check requires `type(scope): summary`:

- type is `feat`, `fix`, `docs`, `chore`, `ci`, `refactor`, `test` or
  `revert`.
- summary starts lowercase and has no final period.
- scope is the narrowest thing the change covers:

| The pull request changes | Scope | Example |
| --- | --- | --- |
| one network, including its clients | the network | `fix(orb-devnet-0): lodestar proposes local blocks only` |
| two or three networks only | the networks, comma-separated | `feat(orb-devnet-0,pilot-devnet-3): bump geth` |
| one client on every network | the client | `fix(prysm): give the validator its beacon node's gRPC address` |
| shared files every network uses | the area | `feat(defaults): add gas_limit_schedule` |
| repo machinery, docs or CI | the component | `fix(deploy): count changes from the last successful deploy` |

The check compares the scope with the files: a pull request that changes
only one network's directory must name that network, and one that changes
`ansible/`, `defaults/`, Go code or anything else every network shares must
not name a network. A change to every live network, such as an SSH key
refresh, may name the area instead. Edit the title to rerun the check.
