# Operating networks

Recipes for creating and changing networks, and for finding out what a node
is doing. Run everything from the repository root; `devnetctl` below means
`go run ./cmd/devnetctl`. Set up first with [admins.md](admins.md).

## Every change follows one loop

```bash
git switch -c <branch> origin/master            # 1. a branch per change
# 2. edit network.yaml, or use a command that edits it
devnetctl up -network pilot-devnet-1            # 3. infra, render, commit; asks before each
git push -u origin HEAD && gh pr create --fill  # 4. open a pull request
# 5. merge it once check is green: merging deploys
```

`up` shows the infrastructure plan and asks before applying, so a change
with no new machines just renders and commits. After the merge, CI builds new
bundles (about 2 minutes, in the repo's Actions tab), each node's applier
picks its own up within a minute, and ArgoCD syncs the tooling within a few
minutes.

Changes that need no machines, such as images, tooling or overrides, only
need `devnetctl render` and a commit instead of `up`; `up` is never wrong.

Master only takes pull requests. Run `up` before opening one: the
infrastructure has to exist before merge, because merging is what deploys.
For a new network, merge well before genesis, because its nodes can't start
until the merge deploys them. A pull request merges once `check` passes on a
branch that is up to date with master, and with a code owner's review when it
touches `.github/`, `.sops.yaml` or the gitleaks settings. A comment on the
pull request, updated on every push to its branch, shows what it does to each network, from `devnetctl
diff`: servers added, replaced or removed, validator ranges, images, tooling
and shipping. The check fails when infrastructure isn't applied, when
genesis changes after launch, or when
validators move from one node to another in one merge. Run `devnetctl diff`
locally to see the same before you open it.

After the merge, the deploy run comments on the pull request: **Deploying**
with the revision and networks, or **Nothing to deploy** when the merge
changes nothing the nodes run. Once every node runs the revision, that
comment turns into **Live**. When verify fails it says so and posts a new
comment with the nodes that didn't make it, so the author gets notified.

To follow a deploy, open the deploy run in the Actions tab: its summary names
each network's new revision, such as `20261216T094423Z-392004c`. A node has
it once its `status.json` shows that revision as `applied` with phase `idle`
(see [below](#see-what-a-node-is-doing)). The run's verify job waits for
that on every node of the networks it deployed, and turns red when a node
fails the revision twice in a row or hasn't applied it after 30 minutes, such
as a new node that never booted. Everything already reached the nodes by
then, so a red verify means fixing forward. Its summary shows the nodes that
didn't make it, as `devnetctl status` would.

A deploy rebuilds every network that changed since the last deploy that
succeeded, and every network when a shared file changed (`ansible/`,
`defaults/`, the Go code, `deploy.yaml`). Docs and the rest of
`.github/` deploy nothing. It counts from the last successful deploy, not
the previous push, because GitHub drops a deploy still queued when a newer
one queues: three quick merges can deploy only the first and the last, and
the last then also carries the middle one's changes. Deploys run one at a
time. A node always finishes the revision it is applying, then picks up the
newer one, which holds every earlier change.

## Create a network

```bash
devnetctl new
```

It asks which network to copy (the newest by default), the family and name
(the next free `devnet-N`), the validator count and the forks, then offers to
run `up`. Say no if the nodes should differ: edit the new `network.yaml`, then
run `devnetctl up -network <name>`. Genesis time is 45 minutes after the
genesis step by default; pass `-delay 2h` to `new` or `up` for more.

Beacon nodes keep blobs for 256 epochs, unless `network.yaml` sets
`genesis.blob_retention_epochs` before genesis is generated.

Every genesis validator has `0x02` withdrawal credentials, except the ranges
in `genesis.credentials_0x00` and `genesis.credentials_0x01`.

`genesis` stops if the generator's `config.yaml` lacks a fork or setting that
`network.yaml` has, because a generator image too old for one ignores it. Set
`images.ethereum_genesis_generator` to one that supports it.

`validate`, `genesis` and `up` also check a saved `config.yaml` against the
fork schedule, explicit attester slashings epoch and blob retention in
`network.yaml`. A mismatch stops the command without regenerating genesis.
Once the network's genesis is on `origin/master`, retention may differ.
Never regenerate genesis after launch.

The archive has no secrets, so `new` can't copy an archived network. When
`networks/` is empty, bring the last one back from git for `new` to read, and
delete it before you commit:

```bash
git restore --source <commit before its archive> -- networks/<family>/<name>
devnetctl new                         # answer n to "Run devnetctl up now?"
rm -r networks/<family>/<name>
```

The new network gets the source's nodes, images, tooling and overrides, but
its own mnemonic, seeds and passwords. Validator ranges are copied from the
source when the validator count is the same, and split evenly over its nodes
when it differs; edit them freely before genesis.

`up` publishes the validator keys before it creates any machine: it
generates them from the mnemonic on your machine and uploads them, in
encrypted batches, to the network's `keys/` in the networks bucket, so the
first deploy finds them and generates nothing. A failure there stops `up`
before OpenTofu runs, so no node is billed while it waits. `devnetctl keys
publish -network <name>` does the same step alone. It needs the
`r2-networks-admin` token, which `devnetctl init` asks for.

## Reuse validator keys from a key set

A network generates its own validator keys unless its `network.yaml` names a
key set. A BLS key set holds one mnemonic's keys by validator index under
`bls-keys/<group>/<fingerprint>/` in the networks bucket, outside every
network's prefix, so it outlives the networks that use it and prune never
deletes it. Networks on the same mnemonic share it, whatever their node
layout:

```yaml
genesis:
  validators: 200000
  bls_keys: glamsterdam/a7e8b3b74ee07fec
```

The fingerprint is the mnemonic's, the same 16 hex characters post-quantum
key sets use; the second command in the next section prints it. Set
`secret_genesis_mnemonic` to that mnemonic, then run `up` or `keys publish`.
It copies the validators the network needs from the set. When the network
has more validators than the set, it generates only the missing indices and
adds them to the set. It checks every key it reuses against the network's
mnemonic at its index, and it refuses a set of another fingerprint. The
first network that names a new set creates it, and naming a set on a
network that already has keys adds them to the set.

## Run a network on a post-quantum key set

A post-quantum network's validators sign with leanXMSS keys that
eth2-val-tools `pq-keys` built ahead of time, for one mnemonic and one chain
ID. A set lives in the networks bucket under `pq-keys/<name>`: its `.json`,
`.bin`, `.xmss` and `.vrf` as `pq-keys` wrote them, which hold no secret,
and its keystore archive only as `-keystores.tar.gz.age`, encrypted to every
`age1pq1` recipient in `.sops.yaml`, because every node can read that
bucket. Name the set in `network.yaml` with its chain ID and the izar fork at
genesis:

```yaml
genesis:
  forks: {electra: 0, fulu: 0, gloas: 0, heze: 0, izar: 0}
  chain_id: 708091751
  pq_keys: orb-708091751-leanvm-0.25/a7e8b3b74ee07fec-708091751-validator
  pq: {leanvm: "0.25", xmss_leaves: "0:1048575", vrf_slots: "0:1048575"}
images:
  ethereum_genesis_generator: ghcr.io/ethpandaops/ethereum-genesis-generator:master
```

Izar needs a generator newer than 6.2.15, as above until there is a release.
A network from before Izar has `pq: 0` instead, with a generator of its time.
`genesis` stops if the genesis state doesn't hold the set's public keys.

`genesis.pq` says what the set was built with, and `devnetctl` refuses a set
that differs. `leanvm` is the leanVM release whose keys the network's
clients and generator load, so it follows their images: the first Izar images
load 0.25, and those of pq networks 0.24. `orb-708091751-leanvm-0.25/` holds
the keys of the 0.24 set `orb-708091751/`, converted to 0.25: the same
mnemonic and leaves, with the two halves of each public key swapped.

A set of the merged ERC-8517 and ERC-8519 has a name ending in `-g0`. Its
keys can't be converted from an earlier set, and its `leanvm` is "0.27". In
place of `.xmss` and `.vrf` it holds every key's cache files, joined in
account order as `.xmsscache` and `.vrfcache`, and each node gets its own
keys' caches beside their keystores. To make those two from the output of
`pq-keys`, in its `--out-loc`:

```bash
python3 -I - *-validator-g0.bin <<'EOF'
import sys
name = sys.argv[1].removesuffix(".bin")
keys = open(sys.argv[1], "rb").read()
for ext in ("xmsscache", "vrfcache"):
    with open(f"{name}.{ext}", "wb") as out:
        for i in range(0, len(keys), 80):
            out.write(open(f"keys/0x{keys[i:i+40].hex()}/voting-keystore.{ext}", "rb").read())
EOF
```

Before `up`, set `secret_genesis_mnemonic` to the set's mnemonic, whose
fingerprint is the set's first 16 hex characters, and check it:

```bash
read -rs M && printf '"%s"' "$M" | sops set --value-stdin networks/<family>/<name>/secrets.sops.yaml '["secret_genesis_mnemonic"]'; unset M
sops -d --extract '["secret_genesis_mnemonic"]' networks/<family>/<name>/secrets.sops.yaml | python3 -I -c 'import sys,hashlib; m=" ".join(sys.stdin.read().split()); s=hashlib.pbkdf2_hmac("sha512",m.encode(),b"mnemonic",2048); print(hashlib.sha256(b"leanxmss-erc8517-keys"+s).hexdigest()[:16])'
```

If `new` already created the tooling wallets from a different mnemonic,
`devnetctl secrets init` and `up` stop and name the mismatched entries in
`kubernetes.sops.yaml`. Before launch, verify the mnemonic, remove only
those entries with `sops unset`, and rerun `devnetctl secrets init -network
<name>` to derive the funded wallets. Don't replace wallets on a live network.

Then:

- `devnetctl genesis` reads the set's public keys for the genesis
  validators with the nodes' read token from `admin.env`. It refuses a
  mnemonic of another fingerprint.
- `up`, through `keys publish`, imports the genesis validators' keystores
  from the set into the network's encrypted key batches once, on your
  machine, instead of deriving BLS keys.
- `bundle` adds the set's parameters (`.json`) and each node's validators'
  records (`.bin`, `.xmss`, `.vrf`) to its validators file whenever its validators change. The applier writes
  them as sparse files to `/var/lib/devnet/pq_keys`, which the validator
  clients mount read-only.

CI reads the set with the networks token it already has. Nothing writes
under `pq-keys/` but an admin adding a set, once, with the deploy token.

Only lighthouse, prysm, teku, lodestar, silver, ethlambda, nimbus and grandine
are set up for it, from the `devnet_pq_*` variables in `ansible/group_vars/all/all.yaml`; a network
override of a client's validator flags replaces those too. Builders aren't
supported yet. Networks that share a key set share its chain ID, so only one
of them may run at a time.

A leanXMSS leaf must sign only once. Validators that signed on an earlier
network with the set, or with the one it was converted from, start again at
its first leaf, unless their clients are told a later one, such as with
ethlambda's `--pq-first-unused-leaf` or Lighthouse's
`--xmss-leaf-counter-start`.

## Take a network down

```bash
devnetctl down -network <network>   # then open a pull request and merge it
```

`down` lists every server and DNS record the destroy removes and asks you to
type the network's name. It then moves the network's directory to
`networks-archive/<family>/<name>/` in a commit, and merging it deletes its
tooling from ArgoCD, disks included. The archive keeps everything but the
`*.sops.yaml` secrets, so you can look up how a past network was set up: its
`network.yaml`, overrides, genesis and rendered configs. Nothing deploys,
renders or validates it, and `new` never reuses an archived network's name.
Its empty OpenTofu state and its files in the public bucket stay behind. The
deploy workflow deletes its prefix in the networks bucket 30 days after the
archiving commit; preview what pruning removes with `devnetctl prune -archived
-dry-run` and the networks bucket's credentials.

## Add or remove nodes

```bash
devnetctl nodes add -network pilot-devnet-1 lighthouse-geth                  # one, on node_defaults.cloud
devnetctl nodes add -network pilot-devnet-1 -count 3 -cloud digitalocean teku-besu
devnetctl nodes add -network pilot-devnet-1 -builder teku-nethermind         # an ePBS builder
devnetctl nodes remove -network pilot-devnet-1 nimbus-ethrex-1
devnetctl up -network pilot-devnet-1   # then open a pull request and merge it
```

New nodes never take the name of a host that still runs, so removing
`lighthouse-geth-2` and adding one gives `lighthouse-geth-5`. Once the
highest-numbered node is destroyed, its name can come back. A node set to `{}` in `network.yaml`
gets the defaults; set `cloud`, `regions`, `size` or `arch: arm64` on one node
to change just that node. A new node is running its clients about 8 minutes
after `up` creates it. Removing a node that holds validators fails until its
ranges move. When nodes are removed, `up` lists them under the destroys and
asks you to type the network's name before it deletes their machines.

## Change client images

Set them under `images:` in `network.yaml`, keyed as in
[defaults/images.yaml](../defaults/images.yaml):

```yaml
images:
  geth: ethereum/client-go:v1.17.12
```

Render, commit, and merge a pull request. upgradoor rolls the new image across the nodes a few at
a time and stops if the network's health drops; when `upgradoor` is in the
network's `tooling:`, watch it at `https://upgradoor.<network>.ethpandaops.io`.

To bump an image for every network that doesn't pin it, edit
`defaults/images.yaml` instead, run `devnetctl render` with no `-network` so
every network re-renders, and commit all the changed files. Merging
redeploys every network.

## Move validators

Ranges are listed per node and are half-open: `0-250` is validators 0 to 249.
A node may hold several, such as `[0-250, 900-950]`. `validate` rejects a
validator on two nodes and any genesis validator that is on no node and not
listed under `unassigned`.

Moving keys in a single merge risks the donor and the recipient signing at the
same time, which slashes. Until the rollout does it in two phases on its own,
do it in two pull requests:

1. Take the range off the donor and list it as offline, then render, commit
   and merge:

   ```yaml
   unassigned:
     - { range: 300-400, reason: offline, note: moving to lighthouse-geth-1 }
   ```

2. Wait until the donor's `status.json` shows the new revision as `applied`
   with phase `idle` (see [Every change follows one loop](#every-change-follows-one-loop)),
   then two more epochs. `devnetctl status -network <network>` shows it. A
   donor shown as silent or unreachable hasn't dropped the keys yet: wait
   until it has applied the revision.
3. Remove it from `unassigned`, add it to the recipient's `validators`, and
   merge a second pull request.

A node whose range changes stops the client that holds its keys, removes
them, waits two epochs, then loads its new range. So the donor's remaining
validators miss about 13 minutes of duties, and on Teku, Nimbus and
Grandine, which sign in the beacon node, that node's beacon node stops for
as long.

Record a range handed to someone outside the team as
`{ range: ..., reason: external, holder: <who>, note: <when and why> }`.
Networks that test double signing on purpose set
`allow_duplicate_validators: true`.

## Turn tooling and shipping on or off

`tooling:` in `network.yaml` lists the Kubernetes tools to deploy, such as
dora, spamoor or the faucet; removing one deletes its ArgoCD app and its disk.
Tools that need a funded account use the ones listed in
[genesis.md](genesis.md).

To change a tool's Helm values on one network, add
`kubernetes/<chart>.yaml` next to its `network.yaml`, then render, commit and
merge. It has the same shape as `defaults/tooling/<chart>/values.yaml`, so
values sit under the subchart's key; without it, the override silently does
nothing:

```yaml
# networks/pilot/devnet-1/kubernetes/dora.yaml
dora:
  resources:
    limits: {memory: 4Gi}
```

Render layers the shared defaults, then what it derives from the spec (hosts,
URLs, endpoints), then this file. Maps merge key by key; lists replace the
whole list, so copy a list to change one item. The file is named after the
chart, which is the tool's name except for syncoor, which has
`syncoor-server.yaml` and `syncoor-web.yaml`; any other name fails render.
upgradoor's and erpc's `config` merge as maps and become the config string
afterwards, and erpc's `upstreams` are always all the network's nodes.
Nothing checks these files for secrets: reference a secret as a
`<path:...>` placeholder, as the defaults do. For a change every network
should get, edit `defaults/tooling/<chart>/values.yaml`.

Nodes push metrics to VictoriaMetrics, container logs to ClickHouse
(`external.otel_logs` on clickhouse-raw, through the OTLP gateway), and beacon
and engine API events to the network's xatu ingest, unless `network.yaml`
turns one off, at launch or later:

```yaml
shipping: {metrics: false, logs: false, xatu: false}
```

Turning logs or xatu off removes the Vector or xatu-sentry container on the
next apply; turning it back on starts it again.

To check what arrives, query both stores with the `panda` CLI, after
`panda auth login`. Metrics carry a `network`
label and `instance` named `<network>-<node>`; log rows carry
`ResourceAttributes['network']` and `['host.name']`:

```bash
panda prometheus query devnets 'count by (instance) (up{network="pilot-devnet-1"})'
panda clickhouse query clickhouse-raw "SELECT ResourceAttributes['host.name'] AS node, count()
  FROM external.otel_logs WHERE Timestamp > now() - INTERVAL 15 MINUTE
  AND ResourceAttributes['network'] = 'pilot-devnet-1' GROUP BY node"
```

## Change Ansible settings for one network

Shared settings live in `ansible/group_vars/`. To change one for a single
network, put it in that network's `ansible/group_vars/<group>.yaml` or
`ansible/host_vars/<node>.yaml`, where `<group>` is a client such as
`lighthouse`, `ethereum_node`, or `all`. These outrank the shared files on
that network's nodes only. `validate` rejects files for groups or hosts the
network doesn't have, overrides of variables render sets (such as validator
ranges or bootnodes), and secrets.

## Update the collection by hand

Nodes run the `ethpandaops.general` commit pinned in
`ansible/requirements.lock.yaml`, and it moves only when an admin runs:

```bash
gh workflow run collection.yaml
```

The `collection` workflow compares the pin with the collection's master. When
master has moved, it checks the new commit, then opens a pull request with
the bump, listing the collection commits, and starts check on it. Merging it
rolls the collection out to every node at once, so merge at a quiet moment:
not during a launch, a validator move or a benchmark. To see what a bump would bring in, compare the
pinned commit with master in the collection repo. To undo one, revert the bump
in a pull request.

## Add resources only one network needs

Put another `.tf` file next to the network's `infra/main.tf`, such as an
extra machine on another provider. `up` and `infra plan` pick it up.

## See what a node is doing

For the whole network at once, `devnetctl status -network pilot-devnet-1`
reads every node's status over SSH and lists the ones that need attention
first: not created, unreachable, bootstrapping, silent, or failed with the
task that failed. It exits non-zero until every node is idle on the newest
revision, so `devnetctl status -network pilot-devnet-1 && echo rolled out`
works after a merge. Add `-i <key>` if your SSH key isn't the default.
The header names the newest revision's commit and age, and counts nodes per
state, most urgent first. Only nodes that need attention get a row, most
urgent first: failed nodes collapse into one line per failing task with its
error and next retry, and a running node shows how long it has been applying,
its progress as `120/413`, where 413 is how many tasks its last successful
run took, so the total is an estimate, and its task. `-all` lists every node,
`-node a,b` limits it to some nodes, and `-state failed` lists only nodes in
one state. On a terminal the output has colors and progress bars; set
`NO_COLOR=1` to turn them off. To follow a rollout, add `-watch`, which
redraws in place every 15 seconds (`-interval` changes it) until Ctrl-C.

Nodes are `<node>.<network>.ethpandaops.io`; their IPs are also in
`config/infra.json`. SSH in as `devops`, which has passwordless sudo. Your
key gets there if your GitHub handle is in the `ethpandaops` team of
[ethpandaops/coredevs](https://github.com/ethpandaops/coredevs) or in
`github_all_extra_users` in `ansible/group_vars/all/all.yaml`, and render
fetches the keys from your GitHub account. You don't need to do anything
after a change to coredevs or to your keys: every 6 hours the `ssh-keys`
workflow re-renders and keeps one `chore(render): refresh SSH keys` pull request
open with what changed, and your access arrives once an admin merges it. To
hurry it, run `gh workflow run ssh-keys.yaml` and ask an admin to merge. A
change to `github_all_extra_users` is a normal pull request: render and
commit it with the change.

```bash
ssh devops@lighthouse-geth-1.pilot-devnet-1.ethpandaops.io
cat /var/lib/devnet/status.json          # phase, desired and applied revision, last error
sudo journalctl -u devnet-applier -f     # the applier and full Ansible output
docker ps                                # the running containers
```

`status.json`'s `phase` is `starting` when the applier starts, `waiting`
until CI publishes a bundle for the node, `applying` while Ansible runs,
`rebooting` when a run needs a reboot, `failed` with the next retry time,
and `idle` once the node matches the desired revision. A failed run names the
failing `task` when Ansible failed, and has only `error` when fetching,
verifying or decrypting the bundle failed. The same
state shows in upgradoor's UI as the host's busy and health checks, and as
`devnet_applier_*` metrics.

CI's verify job reads the same file over SSH as `devnet-status`, a user on
every node with no sudo whose one key may only print the node's uptime and
`status.json`.

The Ansible output stays in the node's journal and is never shipped,
because it can contain secrets. Don't paste it anywhere without reading it
first.

## When something goes wrong

- **A node keeps failing.** The applier retries with backoff up to every 30
  minutes, give or take half, so a flaky mirror heals by itself. If
  `status.json` names the same task over and over, the change is broken: fix
  it in a new commit. While it waits for `next_retry`, a failed node keeps
  checking for a new revision and retries within a minute of the fix's
  deploy. To retry the same revision now, run
  `sudo systemctl restart devnet-applier` on it.
- **The "Devnet shipped its leak canary unredacted" alert fires.** A node
  shipped a log line holding its fake secret, so real secrets may have
  shipped too. The alert names the network, node and container. Check that
  the node's Vector runs the current `/data/vector/vector.toml`, fix the
  cause, and rotate any secret that container could have logged. A test
  container you start on a node ships its output as well.
- **Verify is red, or a pull request says "Not live everywhere".** The
  revision reached every node, but some failed it or never applied it. Run
  `devnetctl status -network <network>` to see which and why, then fix
  forward in a new commit. A node that never reported is often a new
  machine that didn't boot; check it in the cloud console.
- **A network should run a change but doesn't.** Check its newest revision
  with `devnetctl status`. To rebuild one network now, run the deploy
  workflow by hand from the Actions tab with its `network.yaml`.
- **The check job fails with "Rendered files are out of date".** Run
  `devnetctl render` and commit what it changes.
- **`up` or `infra plan` fails with 401.** A token expired. Run
  `devnetctl init`, which checks each one and asks for replacements.
- **`sops` can't decrypt.** Your age key isn't on the file yet; see
  [admins.md](admins.md#secrets-access).
- **A tool is missing in ArgoCD.** Check it is in `tooling:` and that
  `kubernetes/<tool>/` was rendered and merged. App names are
  `general-<network>-<tool>`.
- **A node was never created.** `up` creates only what `network.yaml` lists
  after render; check `config/hosts.yaml`.
