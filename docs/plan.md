# ethereum-devnets plan

Every new devnet becomes one `network.yaml` in `ethpandaops/ethereum-devnets`. `devnetctl` turns it into infrastructure, genesis and bootnode ENRs, CI turns that into one signed bundle per node, and a small applier on each node pulls its bundle and runs it. upgradoor stays as the health-gated rollout layer on top. Launching, upgrading, or resizing a devnet is a commit to master, and nobody runs `ansible-playbook`. pilot-devnet-1 (Hegota) and pilot-devnet-3 (Glamsterdam) run on this setup with their tooling deployed through ArgoCD, and pilot-devnet-4 tested it at 178 nodes and 168,000 validators. The next step is the first real devnet, orb-devnet-0.

The push model has reached its limit. glamsterdam devnet-9 and devnet-10 ran about 1,008 hosts each, and that took `forks = 400`, the mitogen strategy, and a hand-written `scripts/gen-devnet10-inventory.py` because Terraform no longer matched the topology. Each family repo also carries its own copy of the roughly 70 template files, so a fix lands in five places. Live networks such as glamsterdam-devnet-8 stay on their current repos and tooling; this plan covers only devnets created from now on.

A launch flows through these steps:

1. An admin changes `network.yaml`, by hand or with `devnetctl new` and `devnetctl nodes`, and runs `devnetctl up`. It creates the machines, writes their non-secret outputs to `config/infra.json`, generates genesis and the bootnode ENRs the first time, renders the generated files and commits.
2. The admin pushes. CI's check job validates the spec and that the rendered files are current.
3. CI renders each node's vars and generates its secrets and validator keys.
4. CI publishes one signed bundle per node to object storage.
5. Each node boots from stock Debian, pulls its bundle, and applies it; upgradoor gates later image rolls.
6. Nodes report their applied revision and health through the metrics pipeline they already have.

## One spec per devnet; everything else is generated

A devnet's spec states intent, not per-host detail. You say how many nodes of each client pair you want, and list which validators each node runs. Nothing assigns validators by default: every range is written down, so the spec shows exactly where each key lives.

```yaml
# networks/bogota/devnet-3/network.yaml
name: bogota-devnet-3
genesis:
  validators: 120000
  forks: { fulu: 0, gloas: 0 }
bootnodes: { count: 4, regions: [ams3, nyc1, sgp1, fra1] }
node_defaults: { cloud: hetzner }
nodes:                            # every node by name; devnetctl nodes add/remove
  lighthouse-geth-1: { validators: [0-300] }    # half-open ranges
  lighthouse-geth-2: { validators: [300-600, 119000-119500] }
  prysm-nethermind-1: { cloud: digitalocean, validators: [600-750] }
  buildoor-lighthouse-geth-1: { builder_index: 0 }
  # ...
unassigned:                       # every gap must be listed here
  - { range: 119500-120000, reason: external, holder: client-team-x, note: handed over 2026-12-01 }
images: { geth: ethereum/client-go:v1.16.2 }   # overrides defaults/images.yaml
tooling: [dora, checkpointz, spamoor, assertoor]
```

`devnetctl validate` rejects a validator held by two nodes, an `external` range that a node also holds, a range past the genesis count, and any gap not listed in `unassigned`. Each unassigned range is either `offline` or `external`, and an external one names its holder, so a handover to a third party stays on record. `allow_duplicate_validators: true` turns off the duplicate and external-overlap checks for networks that test double signing on purpose. A node holding 128 or more validators runs as a supernode unless it sets `supernode`. `devnetctl validators split -per-node N` gives a new network's nodes their first ranges, which you then edit by hand.

Nodes are listed by name, never counted, so adding or removing one never renames another. `devnetctl nodes add -network <network> [-count n] [-cloud c] [-builder] <cl>-<el>` numbers new nodes past every name still in `network.yaml` or `config/infra.json`, and `devnetctl nodes remove -network <network> <name>...` refuses a node that still holds validators. `<network>` is the network's name, such as `pilot-devnet-1`, or its path.

ePBS builders are nodes named `buildoor-<cl>-<el>-<n>`. They run the clients without validators plus buildoor, and each sets a unique `builder_index`, which picks its key from `secret_buildoor_builder_mnemonic`; `nodes add -builder` picks the next free one. `devnetctl genesis` premines the buildoor wallet, which pays the builder deposits, and `validate` rejects validators on a builder.

The repository holds specs, shared defaults, and the code that turns them into running nodes. People edit `network.yaml`, `defaults/`, and `ansible/`. A network can override the shared `ansible/group_vars` with its own `ansible/group_vars/` and `ansible/host_vars/`, which win on that network's nodes only; `devnetctl validate` rejects overrides of rendered values, such as validator ranges, and of secrets. Everything under `config/` and `kubernetes/` is generated and committed so reviewers see it change. Each network has a small OpenTofu root module in `infra/` that calls the shared module with its rendered hosts and keeps its own state key. Resources only one network needs go in extra `.tf` files beside it, and later networks pin the shared module to a release tag such as `infra-v1`, so a module change never reaches a running network until someone bumps its ref. The pilot points at the module in the same checkout until `infra-v1` is cut.

```text
ethereum-devnets/
├── AGENTS.md                   rules for people and agents changing this repo
├── README.md                   what the repo is, quick start, where things are
├── .sops.yaml                  age recipients: team members, CI, and the ArgoCD keys
├── go.mod                      one Go module for devnetctl and the applier
├── cmd/
│   ├── devnetctl/              init, new, up, down, status, nodes, validate, render, and CI's keygen, bundle, sync, publish
│   └── devnet-applier/         the node daemon, plus its busy and check subcommands for upgradoor
├── internal/                   shared code: spec, render, genesis, keys, bundle, signing, secrets
├── schema/
│   └── network.schema.json     the contract every network.yaml must meet
├── defaults/
│   ├── images.yaml             default image per client and tool
│   ├── clouds.yaml             default and allowed regions per cloud
│   └── tooling/                one chart per Kubernetes tool: Chart.yaml, vendored dependency, shared values
├── ansible/                    node playbook, from ethpandaops.general
│   ├── playbook.yaml
│   ├── requirements.yaml       role versions; ethpandaops.general tracks master
│   ├── requirements.lock.yaml  the exact collection commit every revision uses
│   └── group_vars/             shared defaults for every network, from template-devnets
├── infra/
│   └── modules/network/        nodes, firewalls, cloud-init, DNS (node records and public hosts), certificate pack
├── networks/
│   └── <family>/<name>/        e.g. pilot/devnet-3
│       ├── network.yaml        the spec
│       ├── ansible/            optional group_vars/ and host_vars/ that override ansible/group_vars here only
│       ├── infra/main.tf       thin root module: backend, state encryption, shared module ref
│       ├── secrets.sops.yaml   encrypted to team and CI only
│       ├── ingress.sops.yaml   Loki and remote-write logins, also readable by platform's ArgoCD plugin
│       ├── kubernetes.sops.yaml the tooling's keys, also readable by core ArgoCD's plugin
│       ├── config/             generated: hosts, inventory, infra outputs, genesis, bootnodes, upgradoor config
│       └── kubernetes/         generated charts for ArgoCD, one per tool; <tool>.yaml overrides
├── networks-archive/           networks taken down with devnetctl down, without their secrets
└── .github/workflows/
    ├── check.yaml              gofmt, vet, tests, gitleaks, validate, render is current
    ├── deploy.yaml             keygen, bundle, sign, and publish a revision
    └── collection.yaml         run by hand: bumps requirements.lock.yaml to the collection's master
```

Per-node renders are not committed; each deploy builds them from the committed files. Validator keys and bundles go to object storage, never to git.

## Nodes pull their desired state; CI never pushes to hosts

A new node boots from the clouds' stock Debian 13 image, and a retrying bootstrap service installs the applier, which then sets up the OS and containers, as the boot section below describes. After that, the applier polls a small revision pointer. When the pointer changes, it fetches its bundle, checks the signature, decrypts its own secrets, writes the files, and creates or removes containers.

The load is small. 1,000 nodes polling every 30 seconds is about 33 requests per second, and that is 33 conditional GETs against the network's bucket. This is also why nodes don't clone git: 1,000 clones per change would hit GitHub rate limits. If the store goes down, nodes keep running their last applied state. SSH stays for debugging.

## Three buckets, split by who may read them: public, networks, and state

The buckets live on Cloudflare R2. Access rules decide the layout: R2 scopes a token to whole buckets, as Object Read only or Object Read & Write, not to prefixes, so data with different readers lives in different buckets.

| Bucket | Holds | Read by | Written by |
| --- | --- | --- | --- |
| `ethereum-devnets-public`, one, behind a CDN | `<network>/config/`: `genesis.ssz`, `config.yaml`, `genesis.json`, bootnode ENRs and enodes; `<network>/validator-ranges.json` and `inventory.json`; `applier/<sha256>/devnet-applier-linux-<arch>`, which nodes pin by hash in user data | anyone | deploy job |
| `ethereum-devnets-networks`, one, private | one prefix per network: the signed pointer, revisions, and validator keys (below) | every node, through one shared read-only token; CI jobs | the deploy job |
| `ethereum-devnets-state`, one, private | encrypted OpenTofu state, one key per network | admins running `devnetctl infra` | admins running `devnetctl infra` |

The networks bucket holds one prefix per network:

```text
ethereum-devnets-networks/bogota-devnet-3/
├── pointer.json                  signed: the desired revision     
├── revisions/<rev>/
│   ├── manifest.json             signed: SHA-256 of every file in this revision
│   ├── playbook.tar.gz           node playbook, group_vars, vendored roles and collections
│   ├── config.tar.gz             inventory of every host and genesis files, the same for every node
│   └── nodes/<node>/
│       └── secrets.age           this node's secrets, upgradoor host key and certificate, bootnode key; encrypted to this node only
├── validators/<sha256>.age       one node's keystores and passwords, laid out for its client; encrypted to that node only
└── keys/
    └── batches/<start>-<end>.age 1,000 validators' EIP-2335 keystores and passwords; encrypted to CI and team only
```

`devnetctl bundle` writes this layout. The tarballs are reproducible, so the same commit gives the same hashes, and nodes cache files by hash, so an unchanged playbook isn't downloaded again. The inventory lists every host because each node's run reads other hosts' variables, such as bootnode ENRs; nothing in it is secret, and `bundle` refuses to publish if any secret value turns up in it. A node's `secrets.age` holds only the secrets its groups' variables use: a Nethermind node gets the Seq key, the DNS host gets the ZeroSSL key, and no node gets the mnemonic or a seed. Signatures are ML-DSA-65, each bound to the document type, so a signed pointer can't pass as a manifest.

All nodes of all networks share one read-only token, which goes into user data next to the node's age key. Sharing is safe because everything a node can read is either non-secret or encrypted to someone else: other nodes' `secrets.age`, and key batches only CI and the team can decrypt. A node can also read other networks' prefixes, which exposes only the same kind of encrypted files. One bucket per network with its own read token would hide even those, but OpenTofu would then need a Cloudflare token that can create API tokens, the most powerful credential in the setup. A fixed set of tokens, created once by an admin, keeps the Cloudflare token OpenTofu uses limited to DNS records and certificates in one zone.

Writes come only from CI's deploy job, with the `deploy` environment's token, and nobody writes by hand. Write access alone can't make a node run anything. CI signs the manifest and pointer with a key held in the deploy environment, nodes pin its public key from user data, and they refuse a pointer whose revision number is lower than the one they run. One signing key covers every network: it exists only as a deploy-environment secret handed to each job, so per-network keys would sit in the same place and protect nothing extra. It rotates without rebuilding nodes, because a pointer can name the next key, signed by the current one, and nodes switch once they see it. That path covers routine rotation only: whoever holds a leaked key can announce a next key too, so a real leak still means recreating the network's nodes. Rolling back is a new revision that points at old content. Nothing prunes the bucket yet: old revisions and a torn-down network's prefix stay. Team members get no standing keys, and read through the cloud console when debugging.

The public bucket is served on a custom domain through Cloudflare's CDN, because clients, tooling, and people download `genesis.ssz` from it. The private buckets see about 33 small reads per second at 1,000 nodes, plus one burst of bundle downloads at launch. The state bucket is new and separate from `merge-testnets`, which every old devnet repo shares.

R2 won because it charges nothing for egress, which matters when 1,000 nodes download bundles and anyone can download genesis, and because the team already runs DNS on Cloudflare. DigitalOcean Spaces would also work: since January 2025 it has per-bucket Read and Read/Write/Delete keys, which Terraform creates with `digitalocean_spaces_key`, up to 200 keys per account by default. Hetzner Object Storage was rejected, because its keys read and write every bucket in their project, and restricting them takes bucket policies or one project per network. The three buckets live in the existing Cloudflare Terraform in `ethpandaops/ethPandaOps` (`cloudflare/terraform/ethereum-devnets.tf`), next to the other R2 buckets. Their tokens are created by hand in the dashboard, because a Terraform-managed token keeps its secret in that stack's state, readable by anyone with access to the state bucket. The comment at the top of that file lists each token, its permission, its expiry, and where it is kept.

## Every node reports what it runs through the metrics and logs pipelines it already has

Every node already runs Prometheus with remote write to VictoriaMetrics and Vector shipping logs, so tracking needs no new service. The applier exposes a few metrics for each layer (`os`, `containers`): the revision it should run, the revision it has applied, when it last succeeded, the result of its last run, and how many tasks the last drift check would change. The full Ansible output stays in the node's local journal and is never shipped, because it can contain secrets; only task names and results leave the node, as metrics.

Today the applier writes `/var/lib/devnet/status.json` after every step: its phase (`starting`, `waiting`, `applying`, `rebooting`, `failed` or `idle`), the desired and applied revisions, the current task and attempt, the next retry, the last error, and when it last succeeded. It writes the same facts as metrics to `/var/lib/devnet/metrics/devnet_applier.prom`, which node_exporter's textfile collector exports. upgradoor reads them through two applier subcommands: `devnet-applier busy` holds off package upgrades and reboots while a run is in flight, and `devnet-applier check` marks the host unhealthy when the applier has failed. Both treat an unknown phase as busy or failed, and a run with no progress for 30 minutes stops counting as busy and makes `check` report the host unhealthy, so a dead applier can't block upgradoor forever.

`devnetctl status` reads every node's `status.json` over SSH, 64 at a time, so it works with shipping off. It lists every node the spec expects, the ones that need attention first, and exits non-zero until all are idle on the newest revision; `-watch` redraws it every 15 seconds:

```text
pilot-devnet-0: 10 of 14 nodes idle on 20261216T120057Z-c4978e6
NODE                        STATE     APPLIED                   DETAIL
bootnode-1                  applying  20261216T115449Z-4ece981  task 212/413: ethpandaops.general.bootnodoor : Get ENODE record
prysm-nimbusel-1            failed    20261216T115449Z-4ece981  attempt 2; task 31/413: ethpandaops.general.bootstrap : Update Repository cache; retry in 3m10s
lighthouse-geth-1           idle      newest
```

The task total is what the node's last successful run took, an estimate. Rollout waves and drift reporting aren't built; a fleet-wide view is the Grafana dashboard on the applier metrics, still to do.

The same metrics drive a Grafana dashboard and an alert when a node fails or falls behind. Failures name the failing task; the full output is read on the node. A node that stops reporting counts as silent, not up to date. Dashboards, people, and AI agents all read this same data, and it replaces watching playbook output.

## Failed runs retry on their own; alerts catch a bad change

A mirror returning 500 or a slow registry can't be told apart from a real bug after one run, so retries happen inside a run and between runs. Rollout waves, the third level, are deferred: for now every node gets each revision at once, and a broken change is fixed forward.

1. **Inside a run.** Tasks that reach the network retry on their own. The `apt` module's `update_cache_retries`, `retries`/`until` on downloads, and `Acquire::Retries` in the host playbook's apt config cover most failures. Roles in `ethpandaops.general` that lack this get it added.
2. **Between runs.** If a run still fails, the applier runs the whole playbook again with exponential backoff and jitter: about 1, 2, 4, then 8 minutes, capped at 30. Rerunning from the start is safe because the roles are idempotent. The jitter keeps 1,000 nodes from hitting a recovering mirror at the same second. It keeps retrying while the desired revision is unchanged, and a new revision resets the counter. Image pulls in the container layer retry the same way.
3. **Across the rollout (deferred).** `devnetctl rollout` would run as a short GitHub Actions job every few minutes and on demand. Each run reads the current wave's metrics, moves the pointer forward at most one wave (canaries, then 10%, then the rest), and exits, so no job holds a runner for hours and all rollout state lives in the pointer. It advances only when the current wave's metrics show success. If more than a set share of a wave fails, or the canaries fail after their retries, it pauses the rollout and posts the failing task and node names on the PR. A broken change would therefore stop at a handful of nodes, and the fix would be a new PR or `devnetctl rollout resume` once the outside problem clears.

We deferred the waves because fixing forward works at this size. On the pilot, a deliberately broken change failed all 14 nodes within a minute, the clients kept running and the chain kept finalizing, and the revert reached every node within a minute, even one in the middle of its backoff. Three Grafana alerts in platform's `rules-devnets.yaml` tell us when to fix: a node that failed the same revision three times, an applier that stopped refreshing its metrics for 10 minutes, and a node off its revision for an hour. Without waves, three things need care:

- **A broken applier can't be fixed by a new release.** It never pulls the fix, so each node needs SSH. The silent-applier alert is the signal.
- **The collection bump reaches every node at once.** So it runs only when an admin starts the `collection` workflow, at a moment they choose.
- **Validator moves rely on the operator's ordering.** Push the donors' change, wait until `devnetctl status` shows every donor applied, then push the recipients' (see operating.md).

A node that keeps failing shows in status as `failed (attempt 6, task: Install common packages)`, and the alert fires after a set number of attempts rather than on the first. For 1,000-node launches, a pull-through registry cache in front of Docker Hub keeps a flood of image pulls off Docker Hub's rate limits.

## upgradoor keeps gating rollouts; a new applier takes over Ansible's deploy job

upgradoor is a rollout scheduler, not a deployer. Its README says so: "upgradoor never creates containers: Ansible deploys them, upgradoor only recreates them on a newer digest of their tag (or an override)." What it does well is exactly what a 1,000-node devnet needs during upgrades, and it already ships with a load test for `-hosts 1000`:

- It recreates a container on a new image or command line, keeping everything else from `docker inspect`, with rollback if the recreate fails.
- It grants leases a few hosts at a time, within a validator-weight budget, behind a network gate (participation and finality lag from a beacon node), canary first, and releases a slot only when the host is at head, peered, and attesting.
- It runs package upgrades and reboots under the same gate, plus named host actions defined in `agent.yaml`.
- It has per-client and per-kind policies, team-scoped permissions through authenticatoor, an audit log, a UI, and signed releases.

What it lacks is everything Ansible does before that point. Its `managed.yaml` records only an image and a command per container (`plan.Deployed`), so it cannot create a container, or change env, volumes, ports, networks, or labels. It writes no files, so network config, genesis, keystores, and Prometheus or Vector configs are out of reach. It delivers no secrets and never removes a container. Its host certificate is issued by Ansible on the controller machine with the devnet seed, and its controller runs per devnet in Kubernetes, so the controller must exist before agents can do anything.

So the split stays exactly where it is today: Ansible deploys and upgradoor rolls. The difference is that Ansible now runs on each node. The client roles in `ethpandaops.general` (geth, teku, lodestar, nethermind, besu, erigon, grandine, and more) already call `upgradoor deploy` and pass `docker_container` comparisons that leave the image to upgradoor. An image bump in `network.yaml` therefore reaches nodes as an upgradoor "spec" need and rolls with health gating, canaries, and budgets, with no new code. Changes upgradoor can't express, such as a new volume or a new sidecar, the playbook applies itself, in the waves the pointer sets. CI issues each host's upgradoor certificate, since CI already holds the devnet seed, and ships it in that node's encrypted bundle; the `upgradoor_agent` role takes it as an input instead of issuing it on the controller.

The two stay separate systems with one ownership rule. The applier owns what a node is: OS state, files, secrets, which containers exist, and their full definition. upgradoor owns when a running container moves to its new image or command, plus package upgrades and reboots. The applier never recreates a container just because its image changed; it records the new image with `upgradoor deploy` and leaves the roll to upgradoor. upgradoor needs no code changes for this, because it already works this way with Ansible. Folding the applier into upgradoor was rejected: it would need a new need kind, a wider `managed.yaml`, file and secret delivery, and a protocol bump in a 65k-line codebase with signed releases.

## Ansible stays for the OS and the containers, but each node runs it on itself

Ansible stays for both layers, because everything it does on a host is host-local once CI resolves the cross-host values, and the `ethpandaops.general` roles already describe it well. What goes away is the controller pushing over SSH to 1,000 hosts. The repo keeps one `ansible/` playbook built from those roles, with an OS play and a container play. Every bundle carries the playbook, its vars, and the vendored roles as a tarball with a hash. On a node's first run, and whenever the hash changes, the applier runs `ansible-playbook --connection=local` on the node itself. This works like `ansible-pull`, but it doesn't use the command: `ansible-pull` clones git on every node, which means 1,000 clones per change, no signature check, and no tie to the bundle revision. It also reruns it every few hours in `--check` mode and reports drift to the status endpoint.

The `ethpandaops.general` collection keeps tracking `master`, as every devnet repo does today, but each revision runs one exact commit of it. `ansible/requirements.yaml` says `master`; `ansible/requirements.lock` records the commit SHA. `devnetctl render` builds the playbook tarball from the lock, never from live master, so the same repo commit always produces the same tarball and status can name the collection commit each node runs. An admin runs `collection.yaml` by hand on the dedicated runners; it had a 15-minute schedule until we deferred rollout waves. When master has moved, it installs the new commit, runs `devnetctl check-roles` against it, pushes the lock bump to master with the collection commits it brings in, and starts deploy. It pushes instead of opening a PR because this private repo can't protect branches or auto-merge, and the commits were already reviewed in the collection repo. The bump changes the tarball hash, so every network gets a new revision, which reaches every node at once until rollout waves exist. With waves, a bad collection commit would stop at each network's canaries, and the schedule could come back.

The container play reuses today's roles almost unchanged. None of the container roles (`ethereum_node`, the client roles, `validator_keys`, `ethereum_testnet_config`, `bootnodoor`, `prometheus`, `vector`, `node_exporter`, `docker_nginx_proxy`, `xatu_sentry`) reads `hostvars` or delegates to the controller. The cross-host lookups live in the inventory's group vars instead, such as bootnode ENRs read from `hostvars[primary_bootnode]`. `devnetctl render` resolves those values for each node in CI and ships them as a plain vars file, so the roles see what they see today. The applier runs the OS play when the playbook or OS vars change and the container play when the node's vars change. The Docker SDK that the `docker_container` module needs comes from Debian's `python3-docker` package, so nothing installs from PyPI.

A review of every role the node playbook reaches found seven places where today's playbook assumes a controller, and each now has a fix:

- `upgradoor_agent` signs host certificates on the controller with the network's seed. CI now issues each node's ML-DSA host key and certificate from `secret_upgradoor_seed` and ships them in `secrets.age`; the role installs them and never sees the seed (collection PR #640). `devnetctl genesis` writes the signer public key every agent pins to `config/upgradoor.yaml`.
- SSH keys come from a `url` lookup per GitHub handle, run on every host. `devnetctl render` fetches each handle's keys once and writes them into the inventory, so 1,000 nodes never call GitHub.
- nginx-proxy's config template is another `url` lookup, of a moving branch. Render fetches it once, pinned to nginx-proxy 1.11.9.
- Both fetched values are tagged `!unsafe` in the inventory, as a lookup's result is, so Ansible never evaluates text from outside as Jinja on a root shell. Render also rejects any roster entry that isn't a valid GitHub handle.
- Validator key sources pointed at `files/validator_keys` next to the inventory on the controller. They now read from `validator_keys_local_dir`, which render points at the node's decrypted secrets.
- `ethereum_inventory_web` builds a page from every host's facts. It leaves the node playbook; the deploy job publishes the inventory and validator ranges instead.
- `validator_keys_reshuffle` assumed every host pauses in one play. Each node now runs it alone: a node whose range changed stops its client, removes its keys, waits two epochs and loads its new range, and the rollout's two phases below order donors before recipients. Outside reshuffle mode the role never replaced keys once a client had some, which the pilot's move test caught.
- `bootstrap_server` sets `become: true`, which needs sudo. The applier already runs as root, so the inventory sets `ansible_become: false`.

`devnetctl check-roles` keeps it that way. It follows every role the playbook reaches in the pinned collection, including those pulled in by `include_role`, and fails on any `url` or `pipe` lookup that render doesn't resolve, and on any role chosen by a variable, which it can't follow. The collection bump workflow runs it, so a new lookup in the collection stops at the PR instead of running on every node.

Rendering Docker Compose files in CI was rejected. Compose recreates a container itself when its image changes, which bypasses upgradoor's gating, and after upgradoor recreates a container its compose labels are stale, so the next `compose up` restarts it again. It would also mean rewriting every client role's flags and volumes as compose templates. The cost of keeping Ansible is a coarser PR diff: CI shows each node's resolved vars changing, not the final container definitions.

So changing the SSH server config is a PR that edits a role or a var. CI renders the new OS layer, nodes apply it locally in waves (canaries first), and status shows which nodes run which OS revision. No one SSHes anywhere, no host waits on another, and running hosts never need replacing for a config change.

Changes that disrupt the node go through upgradoor instead of applying at once, with one exception: a node's very first run. It runs `apt dist-upgrade` with retries so a stock image starts current. If that leaves `/var/run/reboot-required`, the playbook writes `/var/lib/devnet/reboot-requested` and stops, and the applier reboots once before any client starts, since nothing runs there yet to protect. For the same reason, until a node completes its first run the applier passes `upgradoor_deploy=immediate`, so a container that crash-loops on a bad flag takes the fixed definition from the next revision instead of waiting for an upgradoor roll. After that a playbook handler that needs a reboot sets `/var/run/reboot-required`, which upgradoor already detects and reboots under its health gate. A change that needs a Docker daemon restart becomes an upgradoor host action defined in `agent.yaml`, so it also runs under a lease. Some changes are gentler than they look: Docker log rotation in `daemon.json` only applies to containers created afterwards, and with `live-restore` enabled a daemon restart keeps containers running.

The host work Ansible does today splits into these homes:

| Today | Example | New home |
| --- | --- | --- |
| Same on every host | `bootstrap` (devops user, sudo, sshd hardening, common packages, chrony, swap off, registry login), `oh_my_zsh`, `geerlingguy.docker`, `docker_cleanup` cron, `ndppd` package, unattended-upgrades config | `ansible/` playbook: run locally on first boot and on every change |
| Depends on the host | hostname and `/etc/hosts`, Docker `shared` network with the host's IPv6 prefix, ndppd config, IPv6 route fix | same playbook, with host facts from cloud metadata, run on first boot before the applier starts containers |
| Containers and their files | `node_exporter`, `prometheus`, `vector`, `docker_nginx_proxy` with basic auth, `brakebear`, `xatu_sentry`, the clients | container play, same roles, with per-node vars from the bundle |
| Changes over time | SSH keys from the coredevs registry, package upgrades, reboots | keys rendered into the bundle by CI on every change and by a daily scheduled render, so a key added on GitHub reaches nodes within a day; packages and reboots stay with upgradoor |

There is no prebuilt base image for now. Every node starts from the stock Debian 13 image, `debian-13-x64` on DigitalOcean and `debian-13` on Hetzner, the same images today's Terraform uses, and its first local run installs everything, as today's Ansible run does. Debian is the only supported OS: the playbook fails early on anything else, and the schema has no OS field. That costs a few minutes per node at launch and leans on apt mirrors, which the retries below absorb, and both clouds run mirrors close to their machines. If the scale test shows boots too slow or too flaky, Packer can build an image from the same playbook later, and nothing else changes. The `pip` installs for Ansible's Docker modules go away; the playbook installs Debian's `python3-docker` instead. `dns_server` and `wildcard_cert_issuer` run on one host, so they become a bundle for that host.

Writing the OS layer into the applier instead, as files plus systemd units, was rejected: it would reimplement Ansible's idempotent modules and drop the roles the team already maintains.

## A new node boots from stock Debian and retries every step until it succeeds

cloud-init runs each step once. A failed `runcmd` is logged and skipped, and nothing tries it again, so cloud-init only does work that needs no network. It writes three things and starts one service:

- `/etc/devnet/node.yaml`: node name, network, bucket endpoints, CI's signing public key, and the applier version with its SHA-256.
- `/etc/devnet/node.key` and the bucket read key, root-only, mode 0600.
- `devnet-bootstrap.service` and its script, which cloud-init enables and starts.

The bootstrap service retries until it succeeds: `Restart=on-failure` with a growing delay from 10 seconds up to 5 minutes (`RestartSteps` and `RestartMaxDelaySec`, in systemd 254 and later; Debian 13 ships 257), and `StartLimitIntervalSec=0` so systemd never gives up. Every step checks whether it already happened, so a restart resumes where the last attempt failed. It waits for network and DNS, downloads the applier binary from the public bucket, checks it against the SHA-256 from user data, then starts `applier.service`, which also restarts forever. It finally writes a marker so later boots skip it. The applier is one static Go binary, so this stage installs no packages. User data pins only the first build. After that, each signed manifest names the current applier build per architecture, stored by hash under the network's prefix in the networks bucket. A node whose binary differs downloads it, checks the hash, replaces itself, and re-executes before it applies the revision, so a fix to the applier reaches running nodes with the next deploy.

Ansible itself needs no PyPI or Galaxy. The applier installs Debian 13's own `ansible-core` package (2.19) with apt on its first run, and the playbook tarball carries every role and collection, installed by CI from `ansible/requirements.lock.yaml`. Shipping `ansible-core` as wheels with a `uv` binary was rejected: it needs separate builds for amd64 and arm64 and adds about 50 MB to every node's download, to avoid an apt mirror nodes already depend on. After that, the remaining internet dependencies are the Debian and Docker apt repos and the upgradoor release download, all inside the playbook, plus container registries for image pulls. All of them retry with backoff as described above, and none needs a person to restart anything. cloud-init writes `Acquire::Retries "10"` for apt, so a mirror that returns a 500 on one request costs a retry, not a failed run, and the playbook's own apt tasks retry ten times on top. Every failed bootstrap attempt sleeps a random 0 to 60 seconds before systemd restarts it, because systemd's backoff has no jitter, and the applier's retries are jittered too, so 1,000 nodes that failed together don't retry together. The playbook's apt tasks also wait on the dpkg lock, in case another apt process holds it during a fresh machine's first minutes.

Until the applier's first run starts Prometheus, a stuck node reports nothing. `devnetctl status` knows every node the spec expects, so a node that never reported shows as `bootstrapping` with its uptime, or `unreachable`, separate from `silent` nodes whose applier stopped updating. Bootstrap writes its progress to the journal and the serial console, so the cloud console shows the failing step without SSH, and it never prints a value from user data. Retrying forever also means a permanent error, such as a wrong pinned hash, loops forever; status names the step, and the fix is a new revision or a replaced node.

## Admins run OpenTofu from their laptops at first; CI never holds cloud tokens

An admin runs every apply, as the team does today, until the tokens can be fenced well enough to hand to CI. Running locally doesn't make the tokens any narrower; it changes who can use them. In CI, anything merged to `master` that reaches an `infra` environment could use them, in a public repo where outside contributors and AI agents open PRs. On a laptop, only a handful of admins can, and a person reads every plan. The cost is a manual step in each launch and resize, and tokens on a few laptops instead of in one place.

An admin runs `devnetctl up -network <network>`, which runs `tofu plan`, shows what it creates and destroys, asks for confirmation, and applies. It then writes the outputs the rest of the pipeline needs, which are node names, IPs, and age public keys and none of them secret, to `networks/<family>/<name>/config/infra.json`, renders, and commits; the admin pushes. A credential-free plan check on pull requests isn't built yet. CI renders genesis and bundles from `infra.json`, so CI never needs Tofu state or cloud tokens, and its blast radius shrinks to the R2 buckets and the signing key. Nodes boot as soon as the apply finishes and wait for their bundle.

Each admin uses their own scoped token in place of a shared one, so every change is attributed and leaving the team means revoking one person's tokens. `devnetctl infra` pins the OpenTofu and provider versions so two laptops never apply with different ones. Moving applies into CI later means adding an `infra` environment and one workflow that runs the same command, and it makes sense once the dedicated DigitalOcean team and a separate DNS zone exist. Each provider limits a token differently, so each is fenced in its own way:

| Token | Can touch | Fenced by |
| --- | --- | --- |
| Hetzner | everything in one project, read and write | the shared `ethereum-devnets` project, which holds every devnet; Hetzner binds every token to one project |
| DigitalOcean | the resource types in its scopes, across its whole team | the shared `ethereum-devnets` project only groups resources, because tokens can't be limited to a project, so real fencing needs a dedicated DigitalOcean team; custom scopes for Droplets, firewalls, reserved IPs, tags, SSH keys, and the read scopes those need, without `droplet:admin`, domains, databases, Kubernetes, or Spaces keys; an expiry date |
| Cloudflare DNS | DNS records and certificate packs in the zones it names | the admin's own token; any admin token with DNS Edit and SSL Edit on `ethpandaops.io` works |
| R2 state, networks, public | objects in the buckets they name | Object Read only or Object Read & Write on specific buckets; an expiry date |

Every devnet shares one `ethereum-devnets` project on each cloud, and the infra module labels every Hetzner resource and tags every DigitalOcean resource with its network name, so listings, cleanup, and teardown work per network. Projects per devnet were rejected: Hetzner can't create projects or their tokens through its API, caps accounts at 20 projects by default, and applies server limits per account anyway, and DigitalOcean projects fence nothing.

The account limits on both clouds cap what a leaked token can spend, so the Droplet and server limits stay near the largest planned devnet rather than far above it, with billing alerts on both accounts. The exact DigitalOcean scope list gets settled in the pilot, because a missing scope fails the apply with a clear 403.

The `dns` module creates the same Cloudflare resources the current repos do, in the same apply as the nodes. Bootnodes get A and AAAA records, and `srv.<network>` is delegated to them by NS records, so the `dns_server` role on the bootnodes serves every node name below it, and `wildcard_cert_issuer` gets a ZeroSSL wildcard for those names by answering the ACME challenge itself. The public hosts `<network>.ethpandaops.io` and `*.<network>.ethpandaops.io` are proxied CNAMEs to the services cluster's Cloudflare tunnel, and because Cloudflare's universal certificate covers only one level below `ethpandaops.io`, each network also gets a Let's Encrypt certificate pack for `*.<network>`. That pack is why the token needs SSL and Certificates Edit. The pilot creates the public hosts from the start, though they serve nothing until ArgoCD deploys the network's Kubernetes apps.

The Cloudflare token is the weak spot today. The current repos write node records straight into the `ethpandaops.io` zone, and Cloudflare scopes DNS tokens to whole zones, not to record names, so a token that adds `bootnode-1.<network>.ethpandaops.io` could also rewrite every other ethpandaops.io record. While only admins hold that token, new devnets keep using `ethpandaops.io`; the last section covers when that changes. State sits in the R2 state bucket with OpenTofu's state encryption and native lockfile locking, which the pilot checks against R2, so two admins can't apply at once. Each admin holds the state encryption key and a state bucket token, because the state holds every node's private key. Outputs such as node private keys are marked sensitive, so a plan never prints them.

## Bootnode ENRs are computed before any node boots

Startup has a real dependency chain: every node needs bootnode ENRs and enodes in its config before it starts. Today that comes from runtime facts such as `bootnodoor_fact_enr`, which forces Ansible to touch bootnodes before every other host. In the new setup, `devnetctl genesis` computes all of it ahead of time from three inputs:

1. **Key:** each bootnode's key derives from a seed, as `bootnodoor_privkey` already does with `sha256(secret_bootnodoor_seed:chain_id)`.
2. **IP:** OpenTofu gives bootnodes reserved IPs, so the address is known after provisioning and survives a rebuild.
3. **Fork digest:** the ENR's `eth2` field comes from the genesis fork version and `genesis_validators_root`, which the genesis step outputs.

With those three, `devnetctl genesis` signs the CL ENRs and builds the EL enodes into `config/bootnodes.yaml`, and render turns that into the bootnode lists every client reads at startup. CI derives the same bootnode keys from the seed when it builds each bootnode's bundle. Only bootnodes need a precomputed identity. All other nodes generate their own keys on first start. Any later fork that changes the `eth2` field doesn't matter for discovery, because peers learn the updated ENR over discv5.

## Discovery at 1,000 nodes uses several dedicated bootnodes

Every node lists every bootnode. Bootnodes run bootnodoor only, as a pure discovery service, so they never fill up their own peer slots and turn into a hub. My starting rule is at least 3 bootnodes, or one per 250 nodes, spread across regions; the scale test will tell us whether that holds. Clients keep their normal peer limits, and the EL side uses discv5 through bootnodoor, as it does today. Publishing an EIP-1459 DNS node list is optional. We add it only if the scale test shows slow EL peering.

The scale test checks the parts that break first. We measure time from genesis until every node has its target peer count, bootnode CPU during the genesis rush, and how long one image bump takes to reach all nodes.

## Each node gets only its own secrets, encrypted to it, and only validator keys reach its disk

Today every secret in `all.sops.yaml` is decrypted on the operator's laptop, and each host receives whatever its group vars reference. The table lists what glamsterdam-devnet-8 and the template use, and where each one goes in the new setup:

| Secret | Used by today | New home |
| --- | --- | --- |
| `secret_genesis_mnemonic` | genesis, validator keystores | CI only; nodes get only the passwords for the keystores assigned to them |
| `secret_bootnodoor_seed` | bootnode key, `sha256(seed:chain_id)` | CI only; bootnodes get only their derived key |
| `secret_upgradoor_seed` | upgradoor host certificates | CI only; nodes get only their certificate |
| `secret_nginx_shared_basic_auth` | nginx proxy, snooper API | every node |
| `secret_xatu_sentry` | xatu-sentry, snooper | every node |
| `secret_prometheus_remote_write`, `secret_loki` | Prometheus, Vector | every node; generated per network in `ingress.sops.yaml`, which platform also reads to create the network's ingress users, so that file alone is also encrypted to platform's classic age key |
| `secret_dockerhub` | registry login in `bootstrap` | every node |
| `nethermind_seq_api_key`, `_seq_server`, `_push_gateway` | Nethermind flags | Nethermind nodes, in a mounted `--config` file |
| `secret_zerossl`, `secret_cert_encryption_psk` | `wildcard_cert_issuer` | the DNS host; the EAB pair in a mounted certbot `--config` file |
| `secret_buildoor_wallet_privkey`, `_builder_mnemonic` | buildoor | buildoor hosts |
| `secret_mev_*` (6 keys) | MEV relay and builder | the MEV relay host, when enabled |
| `secret_r2` | `s3_playbook.yaml` uploads | CI only |
| `secret_dora_api_key` and other tooling keys | Kubernetes tooling | ArgoCD decrypts, as today; never sent to hosts |
| `secret_spamoor_privkey`, `secret_assertoor_privkey`, `secret_faucet_privkey`, `secret_faucet_agents_privkey`, `secret_faucet_agents_rest_privkey` | spamoor, assertoor and the two faucets | core ArgoCD, from `kubernetes.sops.yaml`; premined mnemonic accounts 10 to 14, listed in [genesis.md](genesis.md) |
| cloud, Cloudflare, state bucket tokens | Terraform | each admin's own scoped tokens, never in GitHub |

Several keys sit in the SOPS file but nothing in devnet-8 reads them: `secret_ethstats`, `goomy_private_key`, `tysm_secret_key`, `tysm_secret_access_key`, `tempo_grpc_url`, and the bootnode file's `cl_bootnode_privkey`. The schema maps each tool to the secrets it needs, so a new devnet carries only the secrets for tools its spec enables.

Delivery works in four steps. CI decrypts the network's `secrets.sops.yaml` and derives what it can: bootnode keys and upgradoor certificates. Validator keys work differently, as the next section explains. It then picks only the secrets each node's tools need and encrypts them to that node's age public key as `secrets.age` in its bundle. The applier decrypts them into `/run/devnet/secrets/`, a tmpfs with files mode 0400. Containers mount single secret files read-only, and the local Ansible run reads a vars file from the same place. A tmpfs empties on reboot, so a `devnet-secrets.service` unit, ordered before `docker.service`, decrypts the bundle again at boot; containers that Docker restarts on its own then find their secret files where they left them. Validator keys are the exception: they come in their own `validators.age` and go to disk, because clients read keystores from their data directories anyway and 50,000 keys would fill a tmpfs. They stay EIP-2335 encrypted there, but the passwords sit next to them, so a root shell on a node can read that node's validators, which the next section accepts.

SOPS moves from PGP to post-quantum age keys, with recipients for the team and for CI. Hybrid ML-KEM-768 + X25519 keys (`age1pq1…`) are built into age since 1.3.0 and are its default since 1.4.0, released 1 December 2026, which now warns on classical keys. SOPS reads and writes them since 3.12.1. The applier and `devnetctl` use `filippo.io/age` 1.3 or later, so every `secrets.age` and key batch is post-quantum too, and CI fails on any SOPS file with a recipient that isn't `age1pq1…`. The cost is size: each PQ recipient adds about 4.8 KB to a SOPS file, and a PQ public key is about 2,000 characters. ArgoCD is the one place that can't read these files today, which the ArgoCD section below handles. An agent can edit a secrets file's structure without ever seeing plaintext.

Nodes never get a SOPS key and can't read `secrets.sops.yaml`. SOPS is only how the repo stores secrets. Each node instead has a plain age keypair: OpenTofu generates it when it creates the node, passes the private key through cloud-init user data, and outputs the public key for CI. For each node, CI collects that node's secrets into one small file and encrypts it once to the node's public key. That file is `secrets.age` in the node's bundle; its validator keys go in a separate `validators.age`, encrypted the same way. Rotating a secret is a SOPS edit, after which CI re-encrypts the bundles of the nodes that use it. A replaced node gets a new keypair, and its old bundle becomes useless.

Per-node encryption is the boundary that matters, because client teams log in as the `devops` user, which has passwordless sudo, so anyone with SSH on a node is root there and can read that node's secrets. The cost is that node private keys sit in Tofu state and in user data. OpenTofu's built-in state encryption covers the state. User data stays readable from the cloud metadata endpoint for the life of the machine, so the host playbook blocks `169.254.169.254` from Docker networks, which keeps containers from reading the key. For devnets I think that trade is fine. The stricter option is for nodes to generate their own key and register it with a one-time token, which adds a registration service.

## Secrets never go on command lines, in logs, or to external systems

Today's setup already leaks in ways the new one has to close. Vector ships the stdout of every container, apart from an exclude list, to the external OTLP gateway. Several secrets are passed as flags: `--sk={{ tx_fuzz_txs_privkey }}`, `--Seq.ApiKey=`, and an `--rpc=` URL with the basic-auth password in it. Flags show in `ps` and `docker inspect`, upgradoor records each container's command line, and many clients print their flags at startup. The new setup follows six rules:

1. **Files, not flags.** A secret reaches a container as a mounted file, through the client's file option, such as `--sk-file` style flags or a config file. An environment variable is the fallback only where a client has no file option, and it never goes in a command line or a label. A group's group_vars define `devnet_secret_file_<x>`, which the setup play writes into a root-only directory, so Nethermind and certbot load theirs through `--config` files. buildoor, the engine snooper and the nginx certificate loader have no file option and keep environment variables. `devnetctl validate` fails when a command, entrypoint or argument list references a secret, directly or through other variables.
2. **Ansible stays quiet.** Every task that handles a secret sets `no_log: true`, and `ansible-lint` enforces it in CI. The run's output stays in the local journal. Vector reads only Docker logs today, not the journal, and the host playbook keeps it that way.
3. **Vector redacts as a backstop.** A transform before every external sink masks every secret value the node holds, word for word, because `devnetctl bundle` lists them in the node's encrypted vars. It then masks credentials in URLs (`://user:pass@`), `Authorization` headers, credential-named `key=value` pairs, and runs of 12 to 24 short lowercase words, the shape of a BIP-39 phrase. Bare 64-hex strings stay, because block and transaction hashes look the same as private keys. A redaction failure drops the line instead of shipping it.
4. **CI refuses leaks.** `devnetctl render` knows every secret value, so it fails if any appears in plaintext in a rendered file, a PR summary, or its own output. The genesis generator writes the mnemonic into `metadata/mnemonics.yaml` and echoes it in its `set -x` log, so `devnetctl genesis` copies only an allowlist of output files, prints that log only redacted, and fails if a secret turns up in anything it wrote. Workflows mask values with `::add-mask::`.
5. **A canary proves it.** Each devnet gets a fake secret, `leakcanary-<hash of the network name>`, delivered like the real ones, and a `leak-canary` container prints it every five minutes, so ClickHouse's `external.otel_logs`, where devnet logs land, should only ever show `leak canary <redacted>`. A Grafana rule in platform (`rules-devnets.yaml`) alerts on any `leakcanary-` line from any container, which proves the redaction works end to end. On the pilot it caught Vector restarting with its new config only after the canary had started; the playbook now restarts Vector before starting containers.
6. **The public repo never holds plaintext.** The repo will be public, so only `*.sops.yaml` files may hold secrets. `devnetctl validate`, which the check job runs, fails if any of them has a value SOPS didn't encrypt, or is encrypted to recipients other than the ones `.sops.yaml` lists for it, which catches a file decrypted in place or a missed `sops updatekeys`. gitleaks scans the whole history in the check job and every staged change in a pre-commit hook that `devnetctl init` turns on; `.gitleaks.toml` adds a rule for post-quantum age identities, which gitleaks' own rules miss. GitHub's secret scanning push protection goes on when the repo turns public, since a private repo needs a paid plan for it. Keystores and their passwords never enter git; they live only in the network bucket. A secret that reaches git counts as leaked and gets rotated, because rewriting history doesn't remove it from forks and clones. Encrypted SOPS files in a public repo are what the current devnet repos already do.

## Validator keys are generated once and move between nodes without regenerating

`devnetctl keygen` creates every keystore for the network once, from the genesis mnemonic at the same derivation path genesis deposits use, and CI uploads them to the bucket's `keys/` prefix in batches of 1,000 validators. Each keystore is EIP-2335 encrypted with its own random password, and each batch holds its keystores and passwords encrypted to the `.sops.yaml` recipients, the team and CI, so no node can open it. One object per 1,000 validators keeps uploads and downloads bound by bandwidth: one object per keystore took 34 minutes to upload for pilot-devnet-4's 168,000 validators. Networks created before batches had that per-keystore layout, and keygen converts them into batches without regenerating any key. `devnetctl bundle` puts a node's keystores and their passwords into a `validators.age` for that node, already laid out in the per-client directories `eth2-val-tools` writes today, and only those its client reads: `keys/` and `secrets/` for Lighthouse, Lodestar, ethlambda and silver (whose validators run Lighthouse's client), `nimbus-keys/` and `secrets/` for Nimbus, `teku-keys/` and `teku-secrets/` for Teku and Grandine, and Prysm's wallet, plus a `.keyrange` marker such as `0-300,119000-119500`. Today, by contrast, every Ansible run regenerates each host's range on the operator's machine with `eth2-val-tools keystores --insecure`.

The file is named by a hash of its inputs: the format version, the node's age key, its client, its ranges, and the keys. A revision that changes no assignment reuses every file, so bundling only re-encrypts what moved, and CI syncs the bucket's `validators/` prefix down before bundling. Anyone who can write to the bucket could replace a file, and anyone can encrypt one to a node's public key, so bundle reuses a file only when the published pointer and manifest, signed by CI, list it with that hash, and rebuilds it otherwise. The applier downloads the file only when its hash differs from the one it last applied, decrypts it to `/var/lib/devnet/validator_keys/` (directory 0700, files 0600), and removes that directory when the node no longer holds validators. The unchanged `validator_keys` role then copies the keys into the client's data directory. Nodes never download keystores themselves.

Large nodes stay cheap. On a test network with one 50,000-key Lighthouse node, keygen for 51,000 keys took 5.6 seconds and 226 MB of memory. That node's `validators.age` is 16.5 MB and its `secrets.age` 8 KB; a node with 250 validators gets about 85 KB. On a Debian 13 node, the decrypt peaks at 138 MB of memory and takes under a second for 100,001 files (391 MB on disk), and the `validator_keys` role copies them into the client's data directory in 10 seconds with the right marker.

This keeps keys independent of hosts, as rotation needs. Moving 300 validators from one node to another edits the two nodes' ranges in `network.yaml`. CI rebuilds those two nodes' `validators.age`, and the keystores in the bucket never change. The `--insecure` flag only weakens the keystore's key-derivation step, which doesn't matter when each password is 32 random bytes; it is also why keygen is fast.

One key that every node can decrypt was rejected. Client teams get SSH on nodes through the coredevs registry, so anyone with a shell on any node could decrypt all 120,000 keys and run them elsewhere. That double-signs and slashes validators on a network we need to keep healthy. Per-key passwords cost one extra file per validator and use a format every client already reads.

A move keeps the safety order of today's `reshuffle_validators.yaml`, which stops the validator client, wipes the keys, waits at least two epochs, then loads the keys on the recipient, and aborts if any host is unreachable. Today an admin does that in two pushes, as [operating.md](operating.md#move-validators) describes: the first drops the keys from the donor, and the second, once the donor has applied it and two more epochs have passed, gives them to the recipient. A rollout that holds the recipients' bundles until every donor reports the drop, so a silent donor stalls the move on its own, is deferred.

Keygen runs once per network, and again only when the validator count grows, when it adds only the new validators and refuses keys that don't derive from the network's mnemonic. It needs the mnemonic, so it runs in the deploy job on the dedicated runners. Their two shared vCPUs make it slow for big networks: pilot-devnet-4's 168,000 keys took 6 minutes there, and 8.4 seconds on an 18-core laptop. For big networks, and for post-quantum keys, which are bigger and slower to generate, `devnetctl keys publish` will let an admin generate and upload the batches while OpenTofu creates the machines. It is designed but not built.

Post-quantum networks skip keygen. Their keys come from a precomputed key set in the networks bucket under `pq-keys/<set>/`, which `genesis.pq_keys` names, with its keystore archive encrypted to the team and CI. `devnetctl bundle` puts each node's slices of the set's `.xmss` and `.vrf` files into its `validators.age`, and the applier writes them as sparse files to `/var/lib/devnet/pq_keys`. orb-devnet-0 runs this way, after pilot-devnet-5 tested it on a small copy.

## Secret-handling CI runs on two dedicated self-hosted runners; pull requests run on the org's shared pool

Jobs split by whether they touch secrets. The check job (gofmt, vet, tests, gitleaks, `validate`, and the render-is-current check) needs none. On pull requests it runs on the org's shared self-hosted pool (`self-hosted-ghr`), because a branch can change the workflow and everything it runs, and because GitHub-hosted minutes for this private repo are blocked by billing; on pushes to master it runs on the dedicated runners. The deploy job decrypts: it generates keys, encrypts each node's bundle, signs and publishes. It and the hand-run collection bump run only from master, on the dedicated runners.

The two runners are small DigitalOcean droplets, `ethereum-devnets-ci-1` in ams3 and `ethereum-devnets-ci-2` in nyc3, created and configured in `ethpandaops/ethPandaOps/github-actions-runners`. Their runner group serves only this repo, and only `check.yaml`, `deploy.yaml` and `collection.yaml` from master, so neither another repo's jobs nor a branch's workflow can land on them. The second runner is for availability, so a launch doesn't depend on one machine. They are long-lived, and update and reboot themselves at night once no job is running.

The runners hold no secrets at rest. Every credential is a secret of a GitHub environment that only master can use:

| Environment | Holds | Used by | Gate |
| --- | --- | --- | --- |
| `deploy` | CI age key, CI signing key, write tokens for the networks and public buckets | `deploy.yaml` | `master` only |
| `verify` | SSH key of each node's `devnet-status` user, which may only print the node's uptime and `status.json` | `deploy.yaml`'s verify job, on the org's shared pool | `master` only |

The deploy job writes the age and signing keys to files for its run and deletes them in its last step. Between jobs a runner keeps only `~/.cache/ethereum-devnets/dist`: each live network's key batches, encrypted to CI and the team, and its validators files, encrypted to their nodes, so the next deploy doesn't download them again. Anything else that ran on a runner could read the next deploy's keys while they are on disk, which is why only reviewed workflows from master may run there, and why whoever can push to master is trusted with the deploy secrets.

Only collaborators can open pull requests, a repository setting, so going public doesn't let strangers run code in CI. Everyone else reports problems and asks for changes through the issue forms in `.github/ISSUE_TEMPLATE/`, as `CONTRIBUTING.md` explains, and a collaborator makes the change. Pull requests never run on these runners: `check.yaml` sends them to the org's shared pool, and the runner group refuses workflows from any other ref. The shared pool also serves other repos, so when the repo goes public, `check.yaml` moves pull requests to GitHub-hosted runners, which are free for public repos. Going public also brings what this private repo can't have on the current plan: branch protection for master. `.github/CODEOWNERS` already names an admin, @skylenet, as owner of `.github/`, `.sops.yaml` and the gitleaks settings, and branch protection that requires code owner reviews makes its review mandatory. Workflows on fork pull requests from outside collaborators should wait for approval before they run, even on GitHub's runners.

Keeping tokens on the runner hosts instead was rejected. Any job that lands on a runner could read them, whatever its environment, so approvals would stop protecting them, and rotating a token would mean editing two hosts by hand. An external vault handing out short-lived credentials would be stronger, but none of the three providers exchanges GitHub's OIDC tokens for short-lived ones, so a vault would store the same long-lived tokens and add a service to run. Tokens get an expiry where the provider supports one, and are rotated yearly and whenever someone with access leaves.

The runners matter for changes, not for running networks. If both are down, every devnet keeps running its last applied state, and only pushes, launches, and rollouts wait.

## Tooling deploys through the existing ArgoCD setups, each with a new generator for this repo

Two ArgoCD setups discover devnet repos by name today, and both expect the old layout. Core ArgoCD (`ethpandaops/ethpandaops`, `core-cluster/terraform/argocd.tf`) runs the `ethpandaops-devnets-discovery` ApplicationSet. It lists every repo matching `*-devnets` that has a top-level `kubernetes/`, creates one Application per `kubernetes/<devnet>/<tool>/Chart.yaml`, and deploys it to namespace `<class>-<devnet>` on the services cluster through the `devnets` project. It renders with the `argocd-vault-plugin-helm-devnets` sidecar, which holds a devnets-only age key. Platform ArgoCD (`ethpandaops/platform`, `mca-devnets-classes` and `applications/devnet-class`) does the same listing and creates each network's xatu stack, cannons, sentries, and archive node pair, reading `kubernetes/*/config/values.yaml` and files under `ansible/inventories/<dir>/`.

`ethereum-devnets` matches the name pattern, but nothing else fits: its class would be "ethereum", its charts sit under `networks/<family>/<name>/kubernetes/`, and it has no `ansible/` directory. The changes:

- **Core:** add the repo to `discoveryExclude` in `shared/devnets.yaml`, and add a second ApplicationSet that reads `networks/*/*/kubernetes/*/Chart.yaml` and deploys to a namespace named after the network, such as `bogota-devnet-3`. The `devnets` project needs no change: its `sourceRepos` glob already covers the repo, and its namespace patterns (`*-devnet-*`, `*-sepsf-*`, `*-msf-*`, `*-pbt-*`, `*-hsf-*`) are also the names traefik-devnets serves.
- **Core:** render with the existing `argocd-vault-plugin-helm-devnets` sidecar. Its argocd-vault-plugin bundles SOPS 3.7.3 and can't parse PQ keys, so the secrets the charts need, the nodes' shared nginx login and the funded keys of spamoor, assertoor and the faucets, sit in each network's `kubernetes.sops.yaml`, which also lists that sidecar's classic X25519 key, the same exception as `ingress.sops.yaml`. A PQ render sidecar can replace it once the charts need more secrets.
- **Platform:** add the repo to `excludeRepositories`, and add a generator that reads `networks/*/*/kubernetes/config/values.yaml`, plus a rendered `config/images.yaml` where the archive pair reads today's `ansible/inventories/<dir>/group_vars/all/images.yaml`. ClickHouse grants still need each family's database prefix added by hand, as they do now.
- **This repo:** `devnetctl render` writes `networks/<family>/<name>/kubernetes/<tool>/` for `config` and every tool in `network.yaml`'s `tooling:`, from `defaults/tooling/<tool>/` (chart, vendored dependency, shared values) plus what it derives from the spec: hosts, endpoints, URLs and the upgradoor signer key. A network's `kubernetes/<tool>.yaml` overrides those values. Shared service credentials stay `<path:...>` references into core's `devnets.enc.yaml`. `config.<network>` proxies to the public bucket, where the deploy job's `devnetctl publish` puts the genesis files, bootnode lists and `validator-ranges.json`.

The existing ApplicationSets keep serving glamsterdam and the other live repos unchanged; the exclusions only stop them from misreading the new repo.

## AI native means one schema, one CLI, and state you can read

An agent working in this repo needs what a new teammate does. `AGENTS.md` explains the layout and the rules, and `devnetctl help <command>` explains each command with examples. The JSON schema makes a bad spec fail in `devnetctl validate` before CI does. `devnetctl status` shows what every node is running, and `-json` gives it to an agent as data. `devnetctl diff` summarizes what a change does to each network, and the check job posts it on every pull request. Not built yet: skills for common operations, such as creating a devnet or bumping a client.

## Rollout: prove it on a small pilot, then at 100 nodes

- [x] Write the schema, `devnetctl validate` and `devnetctl render`, with an explicit `nodes:` map that `devnetctl nodes add` and `nodes remove` edit
- [x] Generate genesis and the bootnode ENRs and enodes with `devnetctl genesis`, which `devnetctl up` runs before nodes need them
- [x] Write the `ansible/` playbook from the existing roles, and the cloud-init template and retrying bootstrap service, on stock Debian 13 for both clouds and both architectures
- [x] Ship the playbook in signed bundles that each node's applier pulls, with per-network overrides in `networks/<family>/<name>/ansible/`
- [x] Test a live OS change (an sshd drop-in) on the pilot: every node reloaded sshd with no reboot, and SSH sessions held open across the rollout never dropped
- [x] Add `requirements.lock.yaml` and the collection bump workflow
- [x] Roll a collection bump to the pilot through the workflow
- [x] Test retries on the pilot by failing an apt mirror and pushing a deliberately broken change: both healed without SSH, but with no canaries the broken change reached every node within a minute
- [x] Create the three R2 buckets by hand, keep their tokens out of Terraform state, and build `devnetctl infra` and `devnetctl up` for admin-run applies
- [x] Build the self-updating applier and render per-node vars in CI, on the pilot devnet with one node per client pair
- [x] Have the applier write `status.json` and textfile metrics, and gate upgradoor through `devnet-applier busy` and `devnet-applier check`
- [x] Set up the repo guardrails: the SOPS encryption and recipient check, and gitleaks in CI and a pre-commit hook
- [x] Run secret-handling CI on the two dedicated runners, restricted to this repo
- [x] Add per-node secret delivery and keygen with per-key passwords
- [x] List validator ranges explicitly per node, validate them, and ship each node's keys as its own `validators.age`, checked with a 50,000-key node
- [x] Test a two-phase validator move on the pilot, including a silent donor: the move waited while the donor was silent, but once back it kept every key until `validator_keys` ran in reshuffle mode; after that no key ran on two nodes and none was slashed
- [x] Move every secret off client command lines to file options, and add the Vector redaction and the leak canary
- [x] Alert on any shipped `leakcanary-` line ([platform#5353](https://github.com/ethpandaops/platform/pull/5353))
- [x] Add the core and platform ArgoCD generators, with classic-key exceptions for the files their sidecars decrypt, and deploy the pilot's tooling through them
- [x] Add platform's generator for this repo's `ingress.sops.yaml` files, so pilot nodes can log in to Loki and VictoriaMetrics
- [x] Confirm the pilot's metrics and logs arrive: metrics in VictoriaMetrics from every node, bootnodes once they wrote to the right endpoint, and container logs in ClickHouse's `external.otel_logs` through the OTLP gateway, which sends nothing to Loki
- [x] Run a scale test: pilot-devnet-4 launched 178 DigitalOcean nodes with 168,000 validators and finalized. Clients ran on every node 4 to 13 minutes after its first bundle, but the deploy job took 42 minutes, 35 of them uploading keystores one at a time; batching has since cut that to an estimated 10. Time to full peering and an image rollout weren't measured. A 1,000-node test costs too much for now; the design still targets 1,000 nodes
- [x] Launch the next real devnet from this repo: orb-devnet-0 runs 52 hosts on precomputed post-quantum keys ([#3](https://github.com/ethpandaops/ethereum-devnets/pull/3)), and its maintainers change it through pull requests

Follow-ups that came out of the pilot:

- [x] Measure first boot: 8 minutes for `lighthouse-geth-4`. Fast enough for now, so it stays as is: nginx has to come before the client, which people reach through it, and we skipped pre-pulling images
- [x] Build `devnetctl status`, which reads every node's applier status over SSH
- [x] Build a Grafana dashboard on the applier metrics ([platform#5360](https://github.com/ethpandaops/platform/pull/5360))
- [x] Set `upgradoor_agent_status_files` once upgradoor releases status-file forwarding, so its UI shows the applier's phase
- [x] Teach cartographoor to read this repo ([cartographoor#129](https://github.com/ethpandaops/cartographoor/pull/129))
- [x] Limit pull requests to collaborators, with issue forms for everyone else
- [ ] Make the repo public. At the same time, move pull request checks from the shared pool to GitHub-hosted runners, turn on secret scanning push protection, require approval for workflows on fork pull requests from outside collaborators, and protect master, requiring code owner reviews so `.github/CODEOWNERS` takes effect, and a passing `check` on a branch that is up to date with master, so the diff comment and the checks see what the merge will deploy
- [ ] Build `devnetctl keys publish`, so an admin can generate and upload a big network's key batches while OpenTofu runs; post-quantum keys will need it
- [ ] Prune old revisions and torn-down networks' prefixes from the networks bucket
- [ ] Deferred: build `devnetctl rollout` and `rollout.yaml`, so a broken change stops at the canaries. Until then `devnetctl bundle` points every node at each revision at once, and we fix forward
- [ ] Alert when a node's applier fails, goes silent or gets stuck ([platform#5356](https://github.com/ethpandaops/platform/pull/5356), in review)
- [x] Check every deploy: a verify job waits until every deployed node applies the revision, and fails on a node that fails it twice or never reports
- [x] Send every network change, infra included, through a pull request whose checks show what it changes, and tell it when its revision deploys and goes live ([#1](https://github.com/ethpandaops/ethereum-devnets/issues/1))
- [ ] Lock master once the repo is public, and have the collection workflow open a pull request instead of pushing
- [ ] Hold a move's recipients in the pointer until every donor reports the revision applied, so a silent donor stalls the move without relying on the operator's check

The pilot serves `/api/v1/nodes/validator-ranges`, which cartographoor reads. The node inventory endpoint that template-devnets also publishes is left out, because nothing reads it.

It's done when we can launch a 100-node devnet where an admin runs one `devnetctl up` and everything else is a push. The biggest risk is an applier bug that breaks every node at once. The silent-applier alert and the SSH escape hatch limit that; canary-first rollout of the applier would too, once the waves exist.

I rejected three alternatives. ansible-pull would still clone git on every node and still depend on cross-host facts, such as ENRs taken from `hostvars`, which a pull run can't see. Kubernetes on the node VMs would mean one control plane stretched across 1,000 machines in several clouds and regions, with host networking for p2p, and that is a lot to run for a devnet. NixOS would give clean pulls, but the clients ship as Docker images and the team would need to learn Nix.

## Fully automated infrastructure comes later, with its own accounts

Admins keep running OpenTofu until the team decides to automate it. Handing applies to CI first needs credentials that can be fenced: a dedicated DigitalOcean team and a DNS zone that holds only devnet records. That last one moves hostnames off `*.ethpandaops.io`, which also means a new wildcard certificate and a change to the services tunnel that routes `*.ethpandaops.io` to traefik-devnets. Until then, new devnets use `ethpandaops.io`, as the current repos do.
