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
	"slices"
	"strings"

	"github.com/santhosh-tekuri/jsonschema/v6"
	"gopkg.in/yaml.v3"

	devnets "github.com/ethpandaops/ethereum-devnets"
)

// Consensus and execution clients the node playbook can run, as grouped in
// template-devnets' inventory.
var (
	ConsensusClients = []string{"lighthouse", "lodestar", "nimbus", "teku", "prysm", "grandine"}
	ExecutionClients = []string{"besu", "ethereumjs", "geth", "nethermind", "erigon", "reth", "nimbusel", "ethrex"}
)

type Network struct {
	Name      string            `yaml:"name"`
	Genesis   Genesis           `yaml:"genesis"`
	Bootnodes Bootnodes         `yaml:"bootnodes"`
	Fleet     []FleetEntry      `yaml:"fleet"`
	Images    map[string]string `yaml:"images"`
	Tooling   []string          `yaml:"tooling"`
	// Validators lists each node's validator ranges, "start-end".
	Validators map[string][]string `yaml:"validators"`
	Unassigned []Unassigned        `yaml:"unassigned"`
	// AllowDuplicateValidators lets ranges overlap, for testing double
	// signing on purpose.
	AllowDuplicateValidators bool `yaml:"allow_duplicate_validators"`
}

type Genesis struct {
	Validators int            `yaml:"validators"`
	Forks      map[string]int `yaml:"forks"`
}

type Bootnodes struct {
	Count   int      `yaml:"count"`
	Cloud   string   `yaml:"cloud"`
	Regions []string `yaml:"regions"`
	Size    string   `yaml:"size"`
}

type FleetEntry struct {
	Clients   string `yaml:"clients"`
	Count     int    `yaml:"count"`
	Cloud     string `yaml:"cloud"`
	Supernode *bool  `yaml:"supernode"`
	// Builder runs buildoor next to the clients, as an ePBS builder.
	Builder bool     `yaml:"builder"`
	Regions []string `yaml:"regions"`
	Arch    string   `yaml:"arch"`
	Size    string   `yaml:"size"`
}

// Group is the inventory group of the entry's nodes and the prefix of their
// names: the client pair, or buildoor-<pair> for builders.
func (f FleetEntry) Group() string {
	if f.Builder {
		return "buildoor-" + f.Clients
	}
	return f.Clients
}

// CL and EL split Clients into its consensus and execution client.
func (f FleetEntry) CL() string { cl, _, _ := strings.Cut(f.Clients, "-"); return cl }
func (f FleetEntry) EL() string { _, el, _ := strings.Cut(f.Clients, "-"); return el }

// Images is defaults/images.yaml.
type Images struct {
	Clients map[string]string `yaml:"default_ethereum_client_images"`
	Tooling map[string]string `yaml:"default_tooling_images"`
}

// Defaults are the repository-wide inputs to validation and rendering.
type Defaults struct {
	Images Images
	// Regions per cloud, used when a fleet entry sets none.
	Regions map[string][]string
}

func LoadDefaults() (*Defaults, error) {
	d := &Defaults{}
	if err := yaml.Unmarshal(devnets.DefaultImages, &d.Images); err != nil {
		return nil, fmt.Errorf("defaults/images.yaml: %w", err)
	}
	var clouds map[string]struct {
		Regions []string `yaml:"regions"`
	}
	if err := yaml.Unmarshal(devnets.DefaultClouds, &clouds); err != nil {
		return nil, fmt.Errorf("defaults/clouds.yaml: %w", err)
	}
	d.Regions = map[string][]string{}
	for cloud, c := range clouds {
		d.Regions[cloud] = c.Regions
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
	for i := range n.Fleet {
		if n.Fleet[i].Arch == "" {
			n.Fleet[i].Arch = "amd64"
		}
	}
	return &n, nil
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

	for i, f := range n.Fleet {
		if !slices.Contains(ConsensusClients, f.CL()) {
			add("fleet[%d]: %q is not a consensus client (%s)", i, f.CL(), strings.Join(ConsensusClients, ", "))
		}
		if !slices.Contains(ExecutionClients, f.EL()) {
			add("fleet[%d]: %q is not an execution client (%s)", i, f.EL(), strings.Join(ExecutionClients, ", "))
		}
		for _, c := range []string{f.CL(), f.EL()} {
			if n.Images[c] == "" && d.Images.Clients[c] == "" {
				add("fleet[%d]: %s has no default image; set images.%s", i, c, c)
			}
		}
		if f.Regions == nil && len(d.Regions[f.Cloud]) == 0 {
			add("fleet[%d]: %s has no default regions; set regions", i, f.Cloud)
		}
	}
	n.checkValidators(add)
	// Core ArgoCD names each tool's app services-<family>-<name>-<tool>
	// (ethPandaOps core-cluster/terraform/argocd.tf) and renders it as the
	// Helm release of that name, which Helm caps at 53 characters.
	for _, t := range n.Charts() {
		if app := "services-" + n.Name + "-" + t; len(app) > 53 {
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
