# Operating networks

Recipes for creating and changing networks, and for finding out what a node
is doing. Run everything from the repository root; `devnetctl` below means
`go run ./cmd/devnetctl`. Set up first with [admins.md](admins.md).

## Every change follows one loop

```bash
# 1. edit network.yaml, or use a command that edits it
devnetctl up -network pilot-devnet-0   # 2. infra, render, commit; asks before each
git push                               # 3. deploy
```

`up` shows the infrastructure plan and asks before applying, so a change
with no new machines just renders and commits. After the push, CI builds new
bundles (about 2 minutes, in the repo's Actions tab), each node's applier
picks its own up within a minute, and ArgoCD syncs the tooling within a few
minutes.

Changes that need no machines, such as images, tooling or overrides, only
need `devnetctl render` and a commit instead of `up`; `up` is never wrong.

## Create a network

```bash
devnetctl new
```

It asks which network to copy (the newest by default), the family and name
(the next free `devnet-N`), the validator count and the forks, then offers to
run `up`. Say no if the nodes should differ: edit the new `network.yaml`, then
run `devnetctl up -network <name>`. Genesis time is 45 minutes after the
genesis step by default; pass `-delay 2h` to `new` or `up` for more.

The new network gets the source's nodes, images, tooling and overrides, but
its own mnemonic, seeds and passwords. Validator ranges come from
`devnetctl validators split`; edit them freely before genesis.

## Add or remove nodes

```bash
devnetctl nodes add -network pilot-devnet-0 lighthouse-geth                  # one, on node_defaults.cloud
devnetctl nodes add -network pilot-devnet-0 -count 3 -cloud digitalocean teku-besu
devnetctl nodes add -network pilot-devnet-0 -builder teku-nethermind         # an ePBS builder
devnetctl nodes remove -network pilot-devnet-0 nimbus-ethrex-1
devnetctl up -network pilot-devnet-0 && git push
```

New nodes never reuse a running host's name, so removing `lighthouse-geth-2`
and adding one gives `lighthouse-geth-5`. A node set to `{}` in `network.yaml`
gets the defaults; set `cloud`, `regions`, `size` or `arch: arm64` on one node
to change just that node. A new node is running its clients about 8 minutes
after `up` creates it. Removing a node that holds validators fails until its
ranges move.

## Change client images

Set them under `images:` in `network.yaml`, keyed as in
[defaults/images.yaml](../defaults/images.yaml):

```yaml
images:
  geth: ethereum/client-go:v1.17.12
```

Render, commit, push. upgradoor rolls the new image across the nodes a few at
a time and stops if the network's health drops; watch it at
`https://upgradoor.<network>.ethpandaops.io`. To bump an image for every
network that doesn't pin it, edit `defaults/images.yaml` instead.

## Move validators

Ranges are listed per node and are half-open: `0-250` is validators 0 to 249.
A node may hold several, such as `[0-250, 900-950]`. `validate` rejects a
validator on two nodes and any genesis validator that is on no node and not
listed under `unassigned`.

Moving keys in a single push risks the donor and the recipient signing at the
same time, which slashes. Until the rollout does it in two phases on its own,
do it in two pushes:

1. Take the range off the donor and list it as offline, then render, commit
   and push:

   ```yaml
   unassigned:
     - { range: 300-400, reason: offline, note: moving to lighthouse-geth-1 }
   ```

2. Wait until the donor shows the new revision applied (see below), then two
   more epochs.
3. Remove it from `unassigned`, add it to the recipient's `validators`, and
   push again.

Record a range handed to someone outside the team as
`{ range: ..., reason: external, holder: <who>, note: <when and why> }`.
Networks that test double signing on purpose set
`allow_duplicate_validators: true`.

## Turn tooling and shipping on or off

`tooling:` in `network.yaml` lists the Kubernetes tools to deploy, such as
dora, spamoor or the faucet; removing one removes its ArgoCD app. Override a
tool's Helm values for one network in `kubernetes/<tool>.yaml`, which is
merged over the defaults and what render derives. Tools that need a funded
account use the ones listed in [genesis.md](genesis.md).

Nodes push metrics to VictoriaMetrics and container logs to Loki unless
`network.yaml` turns either off, at launch or later:

```yaml
shipping: {metrics: false, logs: false}
```

## Change Ansible settings for one network

Shared settings live in `ansible/group_vars/`. To change one for a single
network, put it in that network's `ansible/group_vars/<group>.yaml` or
`ansible/host_vars/<node>.yaml`, where `<group>` is a client such as
`lighthouse`, `ethereum_node`, or `all`. These outrank the shared files on
that network's nodes only. `validate` rejects files for groups or hosts the
network doesn't have, overrides of variables render sets (such as validator
ranges or bootnodes), and secrets.

## Add resources only one network needs

Put another `.tf` file next to the network's `infra/main.tf`, such as an
extra machine on another provider. `up` and `infra plan` pick it up.

## See what a node is doing

Nodes are `<node>.<network>.ethpandaops.io`; their IPs are also in
`config/infra.json`. SSH in as `devops` with a key listed in your GitHub
account; render fetches the team's keys, so after adding a key, run render
and push.

```bash
ssh devops@lighthouse-geth-1.pilot-devnet-0.ethpandaops.io
cat /var/lib/devnet/status.json          # phase, desired and applied revision, last error
journalctl -u devnet-applier -f          # the applier and full Ansible output
docker ps                                # the running containers
```

`status.json`'s `phase` is `waiting` until CI publishes a bundle for the node,
`applying` while Ansible runs, `failed` with the failing task and the next
retry time, and `idle` once the node matches the desired revision. The same
state shows in upgradoor's UI as the host's busy and health checks, and as
`devnet_applier_*` metrics.

The Ansible output stays in the node's journal and is never shipped to Loki,
because it can contain secrets. Don't paste it anywhere without reading it
first.

## When something goes wrong

- **A node keeps failing.** The applier retries with backoff up to every 30
  minutes, so a flaky mirror heals by itself. If `status.json` names the
  same task over and over, the change is broken: fix it in a new commit.
- **The check job fails with "Rendered files are out of date".** Run
  `devnetctl render` and commit what it changes.
- **`up` or `infra plan` fails with 401.** A token expired. Run
  `devnetctl init`, which checks each one and asks for replacements.
- **`sops` can't decrypt.** Your age key isn't on the file yet; see
  [admins.md](admins.md#secrets-access).
- **A tool is missing in ArgoCD.** Check it is in `tooling:` and that
  `kubernetes/<tool>/` was rendered and pushed. App names are
  `services-<network>-<tool>`.
- **A node was never created.** `up` creates only what `network.yaml` lists
  after render; check `config/hosts.yaml`.
