package render

import (
	"encoding/json"
	"fmt"
	"io/fs"
	"path"
	"sort"
	"strings"

	"gopkg.in/yaml.v3"

	"github.com/ethpandaops/ethereum-devnets/internal/genesis"
	"github.com/ethpandaops/ethereum-devnets/internal/spec"
)

const (
	// Domain is domain in ansible/group_vars/all/all.yaml.
	Domain = "ethpandaops.io"
	// PublicHost serves the public bucket (the deploy job's PUBLIC_BASE_URL).
	PublicHost = "devnets-data.ethpandaops.io"
	// ToolingDir is where defaults/tooling sits in devnets.Tooling.
	ToolingDir = "defaults/tooling"
)

// PublicConfigFiles are the files devnetctl publish puts under
// <network>/config/ in the public bucket, and config.<network> serves.
var PublicConfigFiles = []string{
	"config.yaml", "genesis.ssz", "genesis.json", "genesis_validators_root.txt",
	"deposit_contract.txt", "deposit_contract_block.txt", "deposit_contract_block_hash.txt",
	"bootstrap_nodes.txt", "enodes.txt",
}

// elFiles are the PublicConfigFiles execution clients read, served under /el/.
var elFiles = []string{"genesis.json", "enodes.txt"}

// ToolingInput is what a network's charts depend on besides network.yaml.
type ToolingInput struct {
	Hosts           []Host
	ChainID         uint64
	SignerPublicKey string
	// Overrides are the network's kubernetes/<tool>.yaml, merged last.
	Overrides map[string]map[string]any
}

// Tooling renders the network's Kubernetes charts: config, always, and each
// tool network.yaml lists. It returns files keyed by <tool>/<path>. Secret
// values appear only as argocd-vault-plugin <path:...> references, which
// core ArgoCD fills in from the network's kubernetes.sops.yaml or its own
// devnets.enc.yaml; nothing here reads a secret.
func Tooling(defaults fs.FS, n *spec.Network, in ToolingInput) (map[string][]byte, error) {
	sub := n.Name + "." + Domain
	tools := append([]string{"config"}, n.Tooling...)
	for name := range in.Overrides {
		if !contains(tools, name) {
			return nil, fmt.Errorf("kubernetes/%s.yaml: %s is not in tooling", name, name)
		}
	}
	values := map[string]map[string]any{
		"config":    configValues(n, in, sub),
		"dora":      doraValues(n, in, sub),
		"upgradoor": upgradoorValues(n, in, sub),
	}
	out := map[string][]byte{}
	for _, tool := range tools {
		dir := path.Join(ToolingDir, tool)
		raw, err := fs.ReadFile(defaults, path.Join(dir, "values.yaml"))
		if err != nil {
			return nil, fmt.Errorf("tooling %s: %w", tool, err)
		}
		var v map[string]any
		if err := yaml.Unmarshal(raw, &v); err != nil {
			return nil, fmt.Errorf("%s/values.yaml: %w", dir, err)
		}
		v = merge(merge(v, values[tool]), in.Overrides[tool])
		// The upgradoor chart takes its controller config as one string.
		if u, ok := v["upgradoor"].(map[string]any); ok {
			if c, ok := u["config"].(map[string]any); ok {
				b, err := yaml.Marshal(c)
				if err != nil {
					return nil, err
				}
				u["config"] = string(b)
			}
		}
		b, err := yaml.Marshal(v)
		if err != nil {
			return nil, err
		}
		out[tool+"/values.yaml"] = b
		err = fs.WalkDir(defaults, dir, func(p string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() || p == path.Join(dir, "values.yaml") {
				return err
			}
			b, err := fs.ReadFile(defaults, p)
			out[tool+"/"+strings.TrimPrefix(p, dir+"/")] = b
			return err
		})
		if err != nil {
			return nil, err
		}
	}
	return out, nil
}

func configValues(n *spec.Network, in ToolingInput, sub string) map[string]any {
	var files []any
	add := func(p, target string) {
		files = append(files, map[string]any{"path": p, "upstream": PublicHost, "target": target})
	}
	for _, f := range PublicConfigFiles {
		target := "/" + n.Name + "/config/" + f
		add("/metadata/"+f, target)
		if contains(elFiles, f) {
			add("/el/"+f, target)
		} else {
			add("/cl/"+f, target)
		}
	}
	add("/api/v1/nodes/validator-ranges", "/"+n.Name+"/validator-ranges.json")
	return map[string]any{
		"network": n.Name,
		"chainId": in.ChainID,
		"domain":  sub,
		"config":  map[string]any{"files": files},
	}
}

// auth is an argocd-vault-plugin reference to the nodes' shared nginx login,
// relative to the chart's directory, networks/<f>/<n>/kubernetes/<tool>.
func auth(field string) string {
	return "<path:../../kubernetes.sops.yaml#secret_nginx_shared_basic_auth | jsonPath {." + field + "}>"
}

func ingressHosts(host string) []any {
	return []any{map[string]any{"host": host, "paths": []any{map[string]any{"path": "/", "pathType": "Prefix"}}}}
}

// clients are the hosts that run a beacon node and an execution client,
// sorted by name.
func clients(hosts []Host) []Host {
	var out []Host
	for _, h := range hosts {
		if h.CL != "" {
			out = append(out, h)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

func doraValues(n *spec.Network, in ToolingInput, sub string) map[string]any {
	var cl, el []any
	builders := false
	for _, h := range clients(in.Hosts) {
		cl = append(cl, map[string]any{"name": h.Name, "url": "https://bn-" + h.Name + ".srv." + sub, "authGroup": "pandaops"})
		el = append(el, map[string]any{"name": h.Name, "url": "https://rpc-" + h.Name + ".srv." + sub, "authGroup": "pandaops"})
		builders = builders || h.Builder
	}
	d := map[string]any{
		"ingress":                 map[string]any{"hosts": ingressHosts("dora." + sub)},
		"name":                    n.Name,
		"configPath":              "https://config." + sub + "/cl/config.yaml",
		"validatorNamesInventory": "https://config." + sub + "/api/v1/nodes/validator-ranges",
		"executionGenesisConfig":  "https://config." + sub + "/el/genesis.json",
		"authGroups": map[string]any{"pandaops": map[string]any{
			"credentials": map[string]any{"username": auth("name"), "password": auth("password")},
		}},
		"endpoints":          cl,
		"executionEndpoints": el,
		"blockDbConfig":      map[string]any{"path": n.Name},
	}
	if builders {
		d["buildoorOverviewUrl"] = "https://buildoor." + sub
	}
	return map[string]any{"dora": d}
}

// upgradoorBeacons is how many beacon nodes the controller watches.
const upgradoorBeacons = 10

func upgradoorValues(n *spec.Network, in ToolingInput, sub string) map[string]any {
	var beacons []any
	for _, h := range clients(in.Hosts) {
		if len(beacons) == upgradoorBeacons {
			break
		}
		beacons = append(beacons, "https://"+auth("name")+":"+auth("password")+"@bn-"+h.Name+".srv."+sub)
	}
	url := "https://upgradoor." + sub
	return map[string]any{"upgradoor": map[string]any{
		"config": map[string]any{
			// Agents sign the URL they call, so every public URL must be listed.
			"server": map[string]any{"publicUrls": []any{url}},
			"network": map[string]any{
				"name":               n.Name,
				"beaconEndpoints":    beacons,
				"validatorRangesUrl": "https://config." + sub + "/api/v1/nodes/validator-ranges",
			},
			"agents": map[string]any{"signerPublicKey": in.SignerPublicKey},
			"auth":   map[string]any{"providerUrl": "https://auth." + sub},
		},
		"ingress": map[string]any{"hosts": ingressHosts("upgradoor." + sub)},
	}}
}

// merge deep-merges over into base: maps merge key by key, anything else in
// over replaces base's value.
func merge(base, over map[string]any) map[string]any {
	if base == nil {
		base = map[string]any{}
	}
	for k, v := range over {
		bm, ok1 := base[k].(map[string]any)
		om, ok2 := v.(map[string]any)
		if ok1 && ok2 {
			base[k] = merge(bm, om)
		} else {
			base[k] = v
		}
	}
	return base
}

func contains(s []string, v string) bool {
	for _, x := range s {
		if x == v {
			return true
		}
	}
	return false
}

// ValidatorRanges is the validator ranges inventory dora, buildoor and
// upgradoor read: inclusive "start-end" keys to the node holding them. Only
// our nodes are listed. Where allow_duplicate_validators lets ranges overlap,
// each validator is listed once, under the first node by start, because
// upgradoor rejects overlapping ranges.
func ValidatorRanges(hosts []Host) ([]byte, error) {
	type owned struct {
		r    spec.Range
		host string
	}
	var all []owned
	for _, h := range hosts {
		for _, r := range h.Validators {
			all = append(all, owned{r, h.Name})
		}
	}
	sort.SliceStable(all, func(i, j int) bool { return all[i].r.Start < all[j].r.Start })
	ranges := map[string]string{}
	end := 0
	for _, o := range all {
		start := max(o.r.Start, end)
		if start >= o.r.End {
			continue
		}
		ranges[fmt.Sprintf("%d-%d", start, o.r.End-1)] = o.host
		end = o.r.End
	}
	return json.MarshalIndent(map[string]any{"ranges": ranges}, "", "  ")
}

// PublicConfig is what devnetctl publish puts under <network>/config/: the
// genesis files from config/network-config and the bootnode lists.
func PublicConfig(networkConfig fs.FS, bootnodes []genesis.Bootnode) (map[string][]byte, error) {
	out := map[string][]byte{}
	var enrs, enodes []string
	for _, b := range bootnodes {
		enrs = append(enrs, b.ENR)
		enodes = append(enodes, b.Enode)
	}
	out["bootstrap_nodes.txt"] = []byte(strings.Join(enrs, "\n") + "\n")
	out["enodes.txt"] = []byte(strings.Join(enodes, "\n") + "\n")
	for _, f := range PublicConfigFiles {
		if _, ok := out[f]; ok {
			continue
		}
		b, err := fs.ReadFile(networkConfig, f)
		if err != nil {
			return nil, fmt.Errorf("network-config: %w; run devnetctl genesis", err)
		}
		out[f] = b
	}
	return out, nil
}
