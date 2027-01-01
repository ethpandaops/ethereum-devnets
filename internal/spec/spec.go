// Package spec loads and checks a network.yaml: first against
// schema/network.schema.json, then against the rules a schema can't express,
// such as validator totals and known clients.
package spec

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io/fs"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"

	"github.com/santhosh-tekuri/jsonschema/v6"
	"gopkg.in/yaml.v3"

	devnets "github.com/ethpandaops/ethereum-devnets"
)

// Consensus and execution clients the node playbook can run, as grouped in
// template-devnets' inventory.
var (
	ConsensusClients = []string{"lighthouse", "lodestar", "nimbus", "teku", "prysm", "grandine", "ethlambda", "silver"}
	ExecutionClients = []string{"besu", "ethereumjs", "geth", "nethermind", "erigon", "reth", "nimbusel", "ethrex"}
)

type Network struct {
	Name      string    `yaml:"name"`
	Genesis   Genesis   `yaml:"genesis"`
	Bootnodes Bootnodes `yaml:"bootnodes"`
	// NodeDefaults fill in what a node leaves out.
	NodeDefaults NodeDefaults `yaml:"node_defaults"`
	// Nodes are keyed by name, <cl>-<el>-<n> or buildoor-<cl>-<el>-<n>.
	// Names are written down, so adding or removing a node never renames
	// another.
	Nodes      map[string]Node   `yaml:"nodes"`
	Images     map[string]string `yaml:"images"`
	Tooling    []string          `yaml:"tooling"`
	Unassigned []Unassigned      `yaml:"unassigned"`
	// AllowDuplicateValidators lets ranges overlap, for testing double
	// signing on purpose.
	AllowDuplicateValidators bool `yaml:"allow_duplicate_validators"`
	// Shipping turns pushing metrics, logs and xatu events to the shared
	// stack on or off. Each is on unless set to false.
	Shipping Shipping `yaml:"shipping"`
}

type Shipping struct {
	Metrics *bool `yaml:"metrics"`
	Logs    *bool `yaml:"logs"`
	Xatu    *bool `yaml:"xatu"`
}

// MetricsOn reports whether nodes push metrics to VictoriaMetrics.
func (s Shipping) MetricsOn() bool { return s.Metrics == nil || *s.Metrics }

// LogsOn reports whether nodes ship container logs to Loki.
func (s Shipping) LogsOn() bool { return s.Logs == nil || *s.Logs }

// XatuOn reports whether nodes run xatu sentry and send it and the engine
// snooper's events to the network's xatu ingest.
func (s Shipping) XatuOn() bool { return s.Xatu == nil || *s.Xatu }

// GasLimitEntry is the gas limit proposers vote for by default from Epoch on.
type GasLimitEntry struct {
	Epoch    int   `yaml:"epoch" json:"epoch"`
	GasLimit int64 `yaml:"gas_limit" json:"gas_limit"`
}

type Genesis struct {
	Validators int            `yaml:"validators"`
	Forks      map[string]int `yaml:"forks"`
	// GasLimit is the genesis block's gas limit; 0 means 200M.
	GasLimit int64 `yaml:"gas_limit"`
	// GasLimitSchedule is the EIP-8261 GAS_LIMIT_SCHEDULE; empty means 200M
	// from the Gloas epoch.
	GasLimitSchedule []GasLimitEntry `yaml:"gas_limit_schedule"`
	BalanceTiers     string          `yaml:"balance_tiers"`
	// BalanceTierChunk is how many validators in a row get the same tier; 0
	// means the generator's 25.
	BalanceTierChunk int `yaml:"balance_tier_chunk"`
	// Credentials0x00 and Credentials0x01 are the ranges of genesis
	// validators with those withdrawal credentials; every other one has 0x02.
	Credentials0x00 []string `yaml:"credentials_0x00"`
	Credentials0x01 []string `yaml:"credentials_0x01"`
	// WithdrawalAccount is the mnemonic account that the 0x01 and 0x02
	// validators withdraw to; nil means the generator's shared address.
	WithdrawalAccount *uint32 `yaml:"withdrawal_account"`
	// AttesterSlashingsDisabledEpoch is EIP-8560's
	// ATTESTER_SLASHINGS_DISABLED_EPOCH; nil means the generator's default.
	AttesterSlashingsDisabledEpoch *int `yaml:"attester_slashings_disabled_epoch"`
	// AttestingSet sizes Izar's attesting set; nil means the generator's
	// defaults.
	AttestingSet *AttestingSet `yaml:"attesting_set"`
	// BlobRetentionEpochs is how long beacon nodes keep blobs and data
	// columns; 0 means 256 epochs.
	BlobRetentionEpochs int    `yaml:"blob_retention_epochs"`
	ChainID             uint64 `yaml:"chain_id"`
	PQ                  *PQ    `yaml:"pq"`
	// PQKeys names a precomputed leanXMSS key set in the PQ keys bucket by
	// its path without extension, <prefix>/<fingerprint>-<chain_id>-validator[-g0].
	// Validators then use its keys instead of BLS keys from the mnemonic.
	PQKeys string `yaml:"pq_keys"`
}

// AttestingSet holds the sizes of Izar's core and orbit, in validators.
type AttestingSet struct {
	OrbitSize int `yaml:"orbit_size"`
	CoreSize  int `yaml:"core_size"`
	// CoreSweep grows the core during the network's life, on clients and a
	// generator of the orbit-measurements spec branch.
	CoreSweep *CoreSweep `yaml:"core_sweep"`
}

// CoreSweep grows the core from CoreSize to MaxSize over Levels sizes, each
// held for HoldEpochs epochs, and starts over.
type CoreSweep struct {
	MaxSize    int `yaml:"max_size"`
	Levels     int `yaml:"levels"`
	HoldEpochs int `yaml:"hold_epochs"`
}

// PQFork is the fork that gives validators leanXMSS keys: izar, or pq on
// networks from before Izar. ok is false on a network without either.
func (g Genesis) PQFork() (name string, epoch int, ok bool) {
	for _, name := range []string{"izar", "pq"} {
		if e, ok := g.Forks[name]; ok {
			return name, e, true
		}
	}
	return "", 0, false
}

// PQ holds what a network's leanXMSS and VRF keys are built with: the leanVM
// release its clients and genesis generator load keys of, and the ranges.
type PQ struct {
	LeanVM     string `yaml:"leanvm"`
	XMSSLeaves string `yaml:"xmss_leaves"`
	VRFSlots   string `yaml:"vrf_slots"`
}

// PQClients are the consensus clients whose group_vars wire up leanXMSS
// keys and caches, as pq-devnets runs them.
var PQClients = []string{"lighthouse", "lodestar", "prysm", "teku", "silver", "ethlambda", "nimbus", "grandine"}

var pqKeySet = regexp.MustCompile(`(^|/)([0-9a-f]{16})-([0-9]+)-validator(-g0)?$`)

// PQKeySet splits a pq_keys name into the fingerprint of the mnemonic it
// was built from and the chain ID it was built for.
func PQKeySet(name string) (fingerprint string, chainID uint64, ok bool) {
	m := pqKeySet.FindStringSubmatch(name)
	if m == nil {
		return "", 0, false
	}
	id, err := strconv.ParseUint(m[3], 10, 64)
	return m[2], id, err == nil
}

// PQKeyCaches says whether the key set called name is of the merged ERC-8517
// and ERC-8519: its keys are of generation 0, which its name ends in, and
// every keystore has its key caches beside it. Sets from before have one
// cache file for the network instead.
func PQKeyCaches(name string) bool { return strings.HasSuffix(name, "-g0") }

type Bootnodes struct {
	Count   int      `yaml:"count"`
	Cloud   string   `yaml:"cloud"`
	Regions []string `yaml:"regions"`
	Size    string   `yaml:"size"`
}

type NodeDefaults struct {
	Cloud   string   `yaml:"cloud"`
	Regions []string `yaml:"regions"`
	Arch    string   `yaml:"arch"`
	Size    string   `yaml:"size"`
}

type Node struct {
	Cloud string `yaml:"cloud"`
	// Validators are the node's validator ranges, "start-end".
	Validators []string `yaml:"validators"`
	// BuilderIndex picks a buildoor-* node's builder key from
	// secret_buildoor_builder_mnemonic. It is set by hand, so it never
	// changes under a running builder.
	BuilderIndex *int     `yaml:"builder_index"`
	Supernode    *bool    `yaml:"supernode"`
	Regions      []string `yaml:"regions"`
	Arch         string   `yaml:"arch"`
	Size         string   `yaml:"size"`
}

// NamedNode is a node with what its name says: its inventory group, which
// is the name without the number, its clients, and whether it builds.
type NamedNode struct {
	Name string
	Node
	Group   string
	CL, EL  string
	Number  int
	Builder bool
}

var nodeName = regexp.MustCompile(`^((buildoor-)?([a-z0-9_]+)-([a-z0-9_]+))-([0-9]+)$`)

// ParseNodeName splits <cl>-<el>-<n> or buildoor-<cl>-<el>-<n>.
func ParseNodeName(name string) (NamedNode, bool) {
	m := nodeName.FindStringSubmatch(name)
	if m == nil {
		return NamedNode{}, false
	}
	num, _ := strconv.Atoi(m[5])
	return NamedNode{Name: name, Group: m[1], Builder: m[2] != "", CL: m[3], EL: m[4], Number: num}, true
}

// NodeList is every node, sorted by group and then number, so
// lighthouse-geth-10 follows lighthouse-geth-9.
func (n *Network) NodeList() []NamedNode {
	var out []NamedNode
	for name, node := range n.Nodes {
		nn, _ := ParseNodeName(name)
		nn.Name, nn.Node = name, node
		out = append(out, nn)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Group != out[j].Group {
			return out[i].Group < out[j].Group
		}
		if out[i].Number != out[j].Number {
			return out[i].Number < out[j].Number
		}
		return out[i].Name < out[j].Name
	})
	return out
}

// Images is defaults/images.yaml.
type Images struct {
	Clients map[string]string `yaml:"default_ethereum_client_images"`
	Tooling map[string]string `yaml:"default_tooling_images"`
}

// Defaults are the repository-wide inputs to validation and rendering.
type Defaults struct {
	Images Images
	// Regions per cloud, used when a node sets none.
	Regions map[string][]string
	// Available are the regions each cloud accepts.
	Available map[string][]string
}

func LoadDefaults() (*Defaults, error) {
	return ParseDefaults(devnets.DefaultImages, devnets.DefaultClouds)
}

// ParseDefaults reads defaults/images.yaml and defaults/clouds.yaml, such as
// another commit's.
func ParseDefaults(images, cloudsYAML []byte) (*Defaults, error) {
	d := &Defaults{}
	if err := yaml.Unmarshal(images, &d.Images); err != nil {
		return nil, fmt.Errorf("defaults/images.yaml: %w", err)
	}
	var clouds map[string]struct {
		Regions   []string `yaml:"regions"`
		Available []string `yaml:"available"`
	}
	if err := yaml.Unmarshal(cloudsYAML, &clouds); err != nil {
		return nil, fmt.Errorf("defaults/clouds.yaml: %w", err)
	}
	d.Regions, d.Available = map[string][]string{}, map[string][]string{}
	for cloud, c := range clouds {
		d.Regions[cloud], d.Available[cloud] = c.Regions, c.Available
	}
	return d, nil
}

var compiledSchema = func() *jsonschema.Schema {
	doc, err := jsonschema.UnmarshalJSON(bytes.NewReader(devnets.Schema))
	if err != nil {
		panic(fmt.Sprintf("schema/network.schema.json: %v", err))
	}
	c := jsonschema.NewCompiler()
	if err := c.AddResource("network.schema.json", doc); err != nil {
		panic(err)
	}
	return c.MustCompile("network.schema.json")
}()

// Load reads, schema-checks and rule-checks the network.yaml at path. Every
// problem found is returned together, one per line.
func Load(path string, raw []byte, d *Defaults) (*Network, error) {
	n, err := Parse(path, raw)
	if err != nil {
		return nil, err
	}
	if problems := n.check(path, d); len(problems) > 0 {
		return nil, fmt.Errorf("%s:\n  %s", path, strings.Join(problems, "\n  "))
	}
	return n, nil
}

// Parse reads and schema-checks network.yaml without the rule checks, for
// tools that fill in what the rules need, such as validators split.
func Parse(path string, raw []byte) (*Network, error) {
	var doc any
	if err := yaml.Unmarshal(raw, &doc); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	// The schema validator takes JSON values, so convert YAML's through JSON.
	js, err := json.Marshal(doc)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	inst, err := jsonschema.UnmarshalJSON(bytes.NewReader(js))
	if err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	if err := compiledSchema.Validate(inst); err != nil {
		return nil, fmt.Errorf("%s: does not match schema/network.schema.json:\n%v", path, err)
	}

	var n Network
	if err := yaml.Unmarshal(raw, &n); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	if n.Bootnodes.Cloud == "" {
		n.Bootnodes.Cloud = "digitalocean"
	}
	if n.NodeDefaults.Arch == "" {
		n.NodeDefaults.Arch = "amd64"
	}
	for name, node := range n.Nodes {
		if node.Cloud == "" {
			node.Cloud = n.NodeDefaults.Cloud
		}
		// Regions and sizes are named per cloud, so a node on another
		// cloud than node_defaults.cloud takes its own cloud's defaults.
		if node.Cloud == n.NodeDefaults.Cloud {
			if node.Regions == nil {
				node.Regions = n.NodeDefaults.Regions
			}
			if node.Size == "" {
				node.Size = n.NodeDefaults.Size
			}
		}
		if node.Arch == "" {
			node.Arch = n.NodeDefaults.Arch
		}
		n.Nodes[name] = node
	}
	return &n, nil
}

// checkPQ checks a network on a precomputed key set: the keys match only the
// chain ID they were built for, they replace BLS keys only from genesis on,
// and only some clients know how to load them.
func (n *Network) checkPQ(add func(string, ...any)) {
	if n.Genesis.PQKeys == "" {
		return
	}
	_, chain, ok := PQKeySet(n.Genesis.PQKeys)
	switch {
	case !ok:
		add("genesis.pq_keys: %q is not <prefix>/<fingerprint>-<chain_id>-validator[-g0]", n.Genesis.PQKeys)
	case n.Genesis.ChainID != chain:
		add("genesis.pq_keys: the key set is for chain %d; set genesis.chain_id: %d", chain, chain)
	}
	if _, _, ok := n.Genesis.PQFork(); !ok {
		add("genesis.pq_keys: validators have only post-quantum keys, so the izar fork must be at genesis (forks.izar: 0)")
	}
	for _, nn := range n.NodeList() {
		switch {
		case nn.Builder:
			add("nodes.%s: builders have no post-quantum keys yet", nn.Name)
		case !slices.Contains(PQClients, nn.CL):
			add("nodes.%s: %s isn't set up for post-quantum keys (%s)", nn.Name, nn.CL, strings.Join(PQClients, ", "))
		}
	}
}

// toolCharts are the tools that deploy as several charts, each its own
// ArgoCD app: syncoor's two app-template charts can't share one release.
var toolCharts = map[string][]string{"syncoor": {"syncoor-server", "syncoor-web"}}

// Charts are the charts devnetctl render writes under kubernetes/: config,
// always, and each tool's charts, in tooling order.
func (n *Network) Charts() []string {
	out := []string{"config"}
	for _, t := range n.Tooling {
		if c, ok := toolCharts[t]; ok {
			out = append(out, c...)
		} else {
			out = append(out, t)
		}
	}
	return out
}

func (n *Network) check(path string, d *Defaults) []string {
	var problems []string
	add := func(format string, args ...any) { problems = append(problems, fmt.Sprintf(format, args...)) }

	// networks/<family>/<name>/network.yaml must be called <family>-<name>.
	dir := filepath.Dir(path)
	if want := filepath.Base(filepath.Dir(dir)) + "-" + filepath.Base(dir); filepath.Base(filepath.Dir(filepath.Dir(dir))) == "networks" && n.Name != want {
		add("name %q does not match its directory; want %q", n.Name, want)
	}

	checkRegions := func(where, cloud string, regions []string) {
		for _, r := range regions {
			if !slices.Contains(d.Available[cloud], r) {
				add("%s: %s has no region %s (%s; add new ones to defaults/clouds.yaml)", where, cloud, r, strings.Join(d.Available[cloud], ", "))
			}
		}
	}
	if (n.NodeDefaults.Regions != nil || n.NodeDefaults.Size != "") && n.NodeDefaults.Cloud == "" {
		add("node_defaults: regions and size are per cloud; set node_defaults.cloud")
	}
	pqFork, pqEpoch, hasPQ := n.Genesis.PQFork()
	if _, ok := n.Genesis.Forks["pq"]; ok && pqFork == "izar" {
		add("genesis.forks: izar replaces pq; set only one of them")
	}
	if hasPQ && n.Genesis.PQ == nil {
		add("genesis.pq: a network with the %s fork needs leanvm, xmss_leaves and vrf_slots", pqFork)
	}
	// Validators would need BLS keys until the fork and registered
	// post-quantum keys after it.
	if hasPQ && pqEpoch != 0 {
		add("genesis.forks: the %s fork is supported only at genesis (forks.%s: 0)", pqFork, pqFork)
	}
	// Keygen makes only BLS keys, which can't sign from the fork on.
	if hasPQ && pqEpoch == 0 && n.Genesis.PQKeys == "" {
		add("genesis.pq_keys: a network with the %s fork needs a key set", pqFork)
	}
	if !hasPQ && n.Genesis.PQ != nil {
		add("genesis.pq: set only with the izar or pq fork in genesis.forks")
	}
	if s := n.Genesis.AttestingSet; s != nil && pqFork != "izar" {
		add("genesis.attesting_set: set only with the izar fork in genesis.forks")
	} else if s != nil && s.CoreSweep != nil {
		// The spec asserts these when it computes the core.
		if c := s.CoreSweep; c.MaxSize < s.CoreSize || s.CoreSize%32 != 0 || c.MaxSize%32 != 0 {
			add("genesis.attesting_set: core_size and core_sweep.max_size must be multiples of 32, and max_size at least core_size")
		}
	}
	checkRegions("node_defaults", n.NodeDefaults.Cloud, n.NodeDefaults.Regions)
	checkRegions("bootnodes", n.Bootnodes.Cloud, n.Bootnodes.Regions)
	builderIndexes := map[int]string{}
	for _, nn := range n.NodeList() {
		where := "nodes." + nn.Name
		if !slices.Contains(ConsensusClients, nn.CL) {
			add("%s: %q is not a consensus client (%s)", where, nn.CL, strings.Join(ConsensusClients, ", "))
		}
		if !slices.Contains(ExecutionClients, nn.EL) {
			add("%s: %q is not an execution client (%s)", where, nn.EL, strings.Join(ExecutionClients, ", "))
		}
		for _, c := range []string{nn.CL, nn.EL} {
			if n.Images[c] == "" && d.Images.Clients[c] == "" {
				add("%s: %s has no default image; set images.%s", where, c, c)
			}
		}
		switch {
		case nn.Cloud == "":
			add("%s: no cloud; set cloud or node_defaults.cloud", where)
		case nn.Regions == nil && len(d.Regions[nn.Cloud]) == 0:
			add("%s: %s has no default regions; set regions", where, nn.Cloud)
		default:
			checkRegions(where, nn.Cloud, nn.Regions)
		}
		switch {
		case nn.Builder && nn.BuilderIndex == nil:
			add("%s: builders need a builder_index; devnetctl nodes add picks a free one", where)
		case nn.Builder && builderIndexes[*nn.BuilderIndex] != "":
			add("%s: builder_index %d is also %s's", where, *nn.BuilderIndex, builderIndexes[*nn.BuilderIndex])
		case nn.Builder:
			builderIndexes[*nn.BuilderIndex] = nn.Name
		case nn.BuilderIndex != nil:
			add("%s: only buildoor-* nodes take a builder_index", where)
		}
	}
	n.checkValidators(add)
	n.checkCredentials(add)
	n.checkPQ(add)
	// mgmt's ArgoCD names each tool's app general-<family>-<name>-<tool>
	// (platform's devnets-discovery ApplicationSet) and renders it as the
	// Helm release of that name, which Helm caps at 53 characters.
	for _, t := range n.Charts() {
		if app := "general-" + n.Name + "-" + t; len(app) > 53 {
			add("tooling: ArgoCD app %s is %d characters, over Helm's 53; shorten the network name", app, len(app))
		}
	}
	for _, t := range n.Charts() {
		if _, err := fs.Stat(devnets.Tooling, "defaults/tooling/"+t+"/values.yaml"); err != nil {
			add("tooling: devnetctl can't render %s yet; it has no defaults/tooling/%s", t, t)
		}
	}
	for name := range n.Images {
		if _, ok := d.Images.Clients[name]; ok {
			continue
		}
		if _, ok := d.Images.Tooling[name]; ok {
			continue
		}
		if slices.Contains(ConsensusClients, name) || slices.Contains(ExecutionClients, name) {
			continue
		}
		add("images.%s: not a client or tool in defaults/images.yaml", name)
	}
	slices.Sort(problems)
	return problems
}
