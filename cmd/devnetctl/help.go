package main

import (
	"flag"
	"fmt"
	"os"
	"strings"
)

// command is one devnetctl command's help: what devnetctl help lists and
// what devnetctl help <command> or <command> -h prints.
type command struct {
	name, synopsis, summary, details string
}

// commands are grouped as the top-level help lists them.
var commandGroups = []struct {
	title    string
	commands []command
}{
	{"Setting up", []command{
		{"init", "init [-env-file path]",
			"Check your tools and age key, and ask for and verify every credential",
			`Run once when you become an admin, and again whenever a token expires.
It checks git, sops, tofu and docker, that SOPS_AGE_KEY_FILE opens every
network's secrets, and each credential against its service: the R2 keys can
read their bucket and the DigitalOcean, Hetzner and Cloudflare tokens are
accepted. It asks only for what is missing or fails, saves answers to the
env file (mode 0600), and never prints a value.

Examples:
  devnetctl init
  devnetctl init -env-file ~/work/devnets.env`},
	}},
	{"Running networks", []command{
		{"new", "new [-env-file path] [-delay 45m]",
			"Create a network from an existing one, asking for its name, validators and forks",
			`Copies the source network's nodes, images, tooling, ansible/ and
kubernetes/*.yaml overrides, infra/main.tf and shared service credentials.
The mnemonic, seeds, passwords and builder keys are always new. Then it
offers to run up. Run it from the repository root.

Example:
  devnetctl new`},
		{"up", "up -network <network> [-env-file path] [-delay 45m]",
			"Bring a network up to date: secrets, keys, infrastructure, genesis once, render, commit",
			`The one command for any change to network.yaml. It checks your tools and
age key first, then adds missing secrets, publishes validator keys (see keys),
plans the infrastructure and shows
what it creates, changes and destroys, applies, generates genesis the first
time (genesis is -delay from then), renders, and commits the network's
directory. It asks before applying, before genesis and before committing;
destroying anything needs you to type the network's name. Every step skips
what is done, so rerun it after a failure. It never pushes: merging a pull
request with the commit is what deploys to the nodes.

Examples:
  devnetctl up -network pilot-devnet-1
  devnetctl up -network pilot-devnet-1 && git push -u origin HEAD && gh pr create --fill`},
		{"keys", "keys publish -network <network> [-out dist] [-env-file path]",
			"Generate the network's validator keys here and upload them to the networks bucket",
			`up runs it before it applies the infrastructure, so no machine waits on
keygen. It keeps the batches the bucket already has and generates only
missing validators, checking every key against the network's mnemonic. With
genesis.bls_keys it takes the validators it needs from that key set and adds
any it generates to the set; with genesis.pq_keys it imports them from the
PQ key set. The deploy job then finds every batch and generates nothing.
Needs NETWORKS_R2_ACCESS_KEY_ID and NETWORKS_R2_SECRET_ACCESS_KEY, which
init asks for. Never prints a key or password.

Example:
  devnetctl keys publish -network pilot-devnet-1`},
		{"down", "down -network <network> [-env-file path]",
			"Destroy a network's servers and DNS records and archive its directory",
			`Plans an OpenTofu destroy of everything the network's infra/ created and
lists it; you type the network's name to go on. Then it moves the network's
directory to networks-archive/<family>/<name>/, without its *.sops.yaml
secrets, and commits, after asking. Merging that commit removes the network's
tooling from ArgoCD and stops deploys to it. The deploy workflow deletes its
prefix in the networks bucket 30 days later; its objects in the public bucket
and its emptied OpenTofu state stay. Rerun it after a failure: it skips what is done.

Example:
  devnetctl down -network <network> && git push -u origin HEAD && gh pr create --fill`},
		{"status", "status [-network <network>]... [-node n,...] [-state s] [-all] [-i key] [-json] [-watch [-interval 15s]] [-wait 30m [-revision id]]",
			"Show what every node's applier is doing, read over SSH",
			`Reads each node's /var/lib/devnet/status.json over SSH as devops, 64 at a
time, so it works with metrics and logs shipping off. Every node network.yaml
expects is listed: not created (no host in config/infra.json), unreachable,
bootstrapping (no status yet, with its uptime), silent (no update in 5
minutes: the applier isn't running), or the applier's phase, with the failing
task and next retry. The header names the newest revision's commit and age
and counts nodes per state, most urgent first. Only nodes that need attention
get a row, most urgent first, and failed nodes collapse into one line per
failing task with its error; -all lists every node. A row shows how long the
node has been applying, silent or booted, and its progress as 120/413, the
total being what its last successful run took. -node limits it to some
nodes, -state lists only nodes in one state. On a terminal it uses colors
(set NO_COLOR to turn them off). -watch redraws every -interval until Ctrl-C,
in place and cut to the window on a terminal. Otherwise it exits non-zero
unless every node is idle on its network's newest revision. Without -network
it checks every network.

-wait polls every -interval until every node is idle on -revision or a newer
one (default: the newest revision any node wants). It fails early when a node
has failed that revision twice in a row, and after -wait with the nodes that
never got there, such as a new node that never reported. The deploy workflow
runs it after every deploy.

Examples:
  devnetctl status -network pilot-devnet-1
  devnetctl status -network pilot-devnet-1 -i ~/.ssh/id_ed25519
  devnetctl status -network pilot-devnet-1 -watch
  devnetctl status -network pilot-devnet-1 -state failed
  devnetctl status -network pilot-devnet-1 -node lighthouse-geth-3,lighthouse-geth-4 -all
  devnetctl status -network pilot-devnet-1 -wait 20m
  devnetctl status -json | jq '.[].nodes[] | select(.state != "idle")'`},
		{"nodes", "nodes add|remove -network <network> ...",
			"Add or remove nodes in network.yaml, with names that never clash",
			`  nodes add -network <network> [-count n] [-cloud c] [-builder] <cl>-<el>
  nodes remove -network <network> <name>...

add names nodes one past the highest number their client pair has in
network.yaml or config/infra.json, so a new node never reuses a running
host's name; -builder adds ePBS builders (buildoor-<cl>-<el>-<n>) with the
next builder_index. remove refuses nodes that hold validators; move their
ranges first. Both only edit network.yaml: run up and open a pull request afterwards.

Examples:
  devnetctl nodes add -network pilot-devnet-1 lighthouse-geth
  devnetctl nodes add -network pilot-devnet-1 -count 3 -cloud digitalocean teku-besu
  devnetctl nodes add -network pilot-devnet-1 -builder teku-nethermind
  devnetctl nodes remove -network pilot-devnet-1 nimbus-ethrex-1 prysm-nimbusel-1`},
		{"diff", "diff [-base origin/master]",
			"Show what your changes do to each network, and fail on unsafe ones",
			`Compares the working tree with its merge base with -base and prints, as
Markdown, per network: servers OpenTofu adds, removes or replaces, validator
ranges, images, tooling, shipping and other changed files. A change to the
shared ansible/, defaults/ or Go code lists every network. It fails when a
change would break a network: genesis changed after launch, validators moved
from one node to another in one merge, or infrastructure not applied
(config/infra.json doesn't match network.yaml). CI posts it on every pull
request. Needs no credentials.

Examples:
  devnetctl diff
  devnetctl diff -base HEAD~1`},
		{"validate", "validate [-network <network>]...",
			"Check network.yaml and the network's ansible/ overrides; every network by default",
			`Catches schema errors, duplicate or missing validators, unknown regions and
overrides of rendered variables. Needs no credentials.

Examples:
  devnetctl validate
  devnetctl validate -network pilot-devnet-1`},
		{"render", "render [-check] [-network <network>]...",
			"Rewrite the generated config/ and kubernetes/ files; every network by default",
			`Writes config/hosts.yaml, config/inventory.yaml and kubernetes/<tool>/ from
network.yaml. Needs no credentials; up runs it for you.

It also fetches the coredevs SSH rosters and their GitHub keys into
inventory.yaml, so a clean tree can change when someone's access changes.
-check then compares with HEAD: it fails when anything else differs, as CI
does, and only lists whose SSH access drifted. A key that matches neither a
fresh render nor origin/master for that handle was edited by hand, and fails.
The ssh-keys workflow keeps a pull request open with that drift.

Examples:
  devnetctl render
  devnetctl render -check
  devnetctl render -network pilot-devnet-1`},
	}},
	{"Single steps (up runs these)", []command{
		{"infra", "infra plan|apply -network <network> [-env-file path]",
			"Run OpenTofu in the network's infra/ with your credentials",
			`plan changes nothing. apply asks as tofu does, then writes config/infra.json
with the node names, IPs and age public keys.

Example:
  devnetctl infra plan -network pilot-devnet-1`},
		{"genesis", "genesis -network <network> [-delay 45m]",
			"Generate genesis once, then the bootnode ENRs and enodes",
			`Needs Docker and your age key. Genesis is generated only if
config/network-config/ is missing; delete it to regenerate before launch.

Example:
  devnetctl genesis -network pilot-devnet-1 -delay 30m`},
		{"secrets", "secrets init -network <network> [-from other.sops.yaml]",
			"Create the network's missing SOPS files",
			`Generates the values only this network uses; -from copies shared service
credentials from another SOPS file. Prints only key names.

Example:
  devnetctl secrets init -network pilot-devnet-1`},
		{"validators", "validators split -network <network> -per-node <n>",
			"Give a new network's nodes their first validator ranges",
			`Runs once, when no node holds validators yet; after that, edit the ranges
in network.yaml by hand.

Example:
  devnetctl validators split -network pilot-devnet-1 -per-node 250`},
	}},
	{"CI only (the deploy workflow runs these)", []command{
		{"keygen", "keygen -network <network> [-out dist]", "Generate the network's validator keystores", ""},
		{"bundle", "bundle -network <network> [-out dist] [-signing-key path] [-revision id] [-applier-dir dir]", "Build and sign one revision of every node's bundle", ""},
		{"sync", "sync pull|push -network <network> [-out dist]", "Copy keys and bundles between dist and the networks bucket", ""},
		{"prune", "prune [-network <network>]... [-applied rev,...] [-keep 5] [-archived [-grace 720h]] [-dry-run]",
			"Delete old revisions, unused validators files and archived networks from the networks bucket", ""},
		{"publish", "publish -network <network>", "Upload the public genesis files and validator ranges", ""},
		{"put", "put <key> <file>", "Upload one file to DEVNET_BUCKET", ""},
		{"signing-key", "signing-key <path>", "Create the bundle signing key and print its public key", ""},
		{"check-roles", "check-roles <collection dir>", "Check the playbook's roles do no network lookups on nodes", ""},
	}},
}

const helpFooter = `<network> is a network's name, such as pilot-devnet-1, its directory, or its
network.yaml. Run devnetctl from the repository root.

A typical change, on a branch, since master only takes pull requests:
  git switch -c <branch> origin/master
  devnetctl nodes add -network pilot-devnet-1 lighthouse-geth
  devnetctl up -network pilot-devnet-1
  git push -u origin HEAD && gh pr create --fill   # merging it deploys

Run devnetctl help <command> for details and examples. Guides: docs/admins.md
(setup) and docs/operating.md (changes and debugging).`

// usage is the short form printed on a wrong invocation.
var usage = func() string {
	var b strings.Builder
	b.WriteString("usage:\n")
	for _, g := range commandGroups {
		for _, c := range g.commands {
			fmt.Fprintf(&b, "  devnetctl %s\n", c.synopsis)
		}
	}
	b.WriteString("\nRun devnetctl help for what each does.")
	return b.String()
}()

func printHelp() {
	fmt.Println("devnetctl manages the devnets in this repository: one network.yaml each.")
	for _, g := range commandGroups {
		fmt.Printf("\n%s:\n", g.title)
		for _, c := range g.commands {
			fmt.Printf("  %-12s %s\n", c.name, c.summary)
		}
	}
	fmt.Println("\n" + helpFooter)
}

func findCommand(name string) (command, bool) {
	for _, g := range commandGroups {
		for _, c := range g.commands {
			if c.name == name {
				return c, true
			}
		}
	}
	return command{}, false
}

// setUsage makes fs -h print the command's help, then its flags.
func setUsage(fs *flag.FlagSet, name string) {
	fs.Usage = func() {
		c, _ := findCommand(name)
		printCommand(c)
		fmt.Fprintln(os.Stderr, "\nFlags:")
		fs.PrintDefaults()
	}
}

func printCommand(c command) {
	fmt.Fprintf(os.Stderr, "usage: devnetctl %s\n\n%s.\n", c.synopsis, c.summary)
	if c.details != "" {
		fmt.Fprintf(os.Stderr, "\n%s\n", c.details)
	}
}
