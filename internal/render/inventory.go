package render

import (
	"encoding/json"
	"fmt"
	"gopkg.in/yaml.v3"
	"os"
	"path"
	"slices"
	"strings"

	"github.com/ethpandaops/ethereum-devnets/internal/genesis"
	"github.com/ethpandaops/ethereum-devnets/internal/spec"
)

// Infra is config/infra.json, written by devnetctl infra apply: what OpenTofu
// created for each host. Nothing in it is secret.
type Infra struct {
	Hosts map[string]InfraHost `json:"hosts"`
}

type InfraHost struct {
	IPv4         string `json:"ipv4"`
	IPv6         string `json:"ipv6,omitempty"`
	AgePublicKey string `json:"age_public_key"`
}

func LoadInfra(path string) (*Infra, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var in Infra
	if err := json.Unmarshal(raw, &in); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	return &in, nil
}

// Group is an Ansible inventory group: hosts directly in it, child groups,
// and variables that must sit in the inventory itself.
type Group struct {
	Hosts    []string
	Children []string
	Vars     map[string]any
}

// Groups reproduces the groups template-devnets' ansible_inventory.tmpl
// builds, so the copied group_vars apply to the same hosts:
//
//   - one group per client pair, such as lighthouse_geth, and bootnode
//   - one group per consensus and per execution client, whose children are
//     the pair groups using it
//   - consensus_node and execution_node over the client groups in use,
//     ethereum_node over both, dns_server over bootnode, mev_boost over
//     consensus_node, and arm for arm64 hosts
//   - buildoor over the builder pair groups, such as buildoor_lighthouse_geth,
//     with ansible_group_priority 100 so its client flags beat the client
//     groups' own. Ansible reads the priority while it loads group_vars, so
//     it has to be an inventory variable.
func Groups(hosts []Host) map[string]*Group {
	g := map[string]*Group{}
	get := func(name string) *Group {
		if g[name] == nil {
			g[name] = &Group{}
		}
		return g[name]
	}
	child := func(parent, name string) {
		p := get(parent)
		if !slices.Contains(p.Children, name) {
			p.Children = append(p.Children, name)
		}
	}
	for _, h := range hosts {
		pair := strings.ReplaceAll(h.Group, "-", "_")
		get(pair).Hosts = append(get(pair).Hosts, h.Name)
		if h.Arch == "arm64" {
			get("arm").Hosts = append(get("arm").Hosts, h.Name)
		}
		if h.Bootnode {
			child("dns_server", pair)
			continue
		}
		if h.Builder {
			child("buildoor", pair)
			get("buildoor").Vars = map[string]any{"ansible_group_priority": 100}
			// Ansible orders groups by depth before priority, so buildoor
			// sits at the client groups' depth, as in glamsterdam-devnet-8.
			child("consensus_node", "buildoor")
		}
		child(h.CL, pair)
		child(h.EL, pair)
		child("consensus_node", h.CL)
		child("execution_node", h.EL)
	}
	if g["consensus_node"] != nil || g["execution_node"] != nil {
		child("ethereum_node", "consensus_node")
		child("ethereum_node", "execution_node")
		get("consensus_node")
		get("execution_node")
	}
	if g["consensus_node"] != nil {
		child("mev_boost", "consensus_node")
	}
	for _, grp := range g {
		slices.Sort(grp.Children)
	}
	return g
}

// HostVars are the per-host inventory variables the template sets, from the
// rendered host and what infra created for it.
func HostVars(h Host, in InfraHost) map[string]any {
	v := map[string]any{
		"ansible_host":                       in.IPv4,
		"ipv6":                               in.IPv6,
		"cloud":                              h.Cloud,
		"cloud_region":                       h.Region,
		"arch":                               h.Arch,
		"ethereum_node_cl_supernode_enabled": h.Supernode,
	}
	// The validator_keys role writes and compares this marker; it reads
	// validator_start and validator_end only to build it.
	v["ethereum_node_cl_validator_enabled"] = len(h.Validators) > 0
	// playbook.yaml runs validator_keys on these, silver's included.
	v["devnet_validators_enabled"] = len(h.Validators) > 0
	if h.CL == "silver" {
		// silver's image has no validator client; playbook.yaml runs
		// Lighthouse's instead (see ansible/group_vars/silver.yaml).
		v["ethereum_node_cl_validator_enabled"] = false
		v["lighthouse_validator_enabled"] = len(h.Validators) > 0
	}
	if len(h.Validators) > 0 {
		v["validator_keys_expected_range"] = h.Keyrange
	}
	if h.Builder {
		v["builder_index"] = *h.BuilderIndex
	}
	return v
}

// NginxProxyTemplateURL is the docker-gen template for nginx-proxy, pinned to
// a release instead of the role default's main branch, so every node renders
// the same nginx config.
const NginxProxyTemplateURL = "https://raw.githubusercontent.com/nginx-proxy/nginx-proxy/1.11.9/nginx.tmpl"

// NetworkVars are the per-network values the shared group_vars leave unset,
// plus the images merged from defaults/images.yaml and the network's
// overrides.
func NetworkVars(n *spec.Network, d *spec.Defaults) map[string]any {
	clients := map[string]string{}
	tooling := map[string]string{}
	for k, v := range d.Images.Clients {
		clients[k] = v
	}
	for k, v := range d.Images.Tooling {
		tooling[k] = v
	}
	for k, v := range n.Images {
		if _, ok := d.Images.Tooling[k]; ok {
			tooling[k] = v
		} else {
			clients[k] = v
		}
	}
	vars := map[string]any{
		"ethereum_network_name":          n.Name,
		"default_ethereum_client_images": clients,
		"default_tooling_images":         tooling,
		"devnet_remote_write_enabled":    n.Shipping.MetricsOn(),
		"devnet_log_shipping_enabled":    n.Shipping.LogsOn(),
		// Turning logs off removes the running Vector container.
		"vector_cleanup": !n.Shipping.LogsOn(),
		// Off, the ethereum_node role removes the xatu-sentry container.
		"ethereum_node_xatu_sentry_enabled": n.Shipping.XatuOn(),
	}
	if pq := n.Genesis.PQ; pq != nil {
		vars["pq_xmss_leaves"] = pq.XMSSLeaves
		vars["pq_vrf_slots"] = pq.VRFSlots
	}
	// Only post-quantum networks set these, so every other network's
	// inventory stays as it was. The group_vars wire up the clients'
	// leanXMSS flags and cache mounts when devnet_pq_keys_dir is defined.
	if n.Genesis.PQKeys != "" {
		vars["devnet_pq_keys_dir"] = NodePQKeysDir
		vars["devnet_pq_keys_name"] = path.Base(n.Genesis.PQKeys)
	}
	return vars
}

// inventoryYAML builds an Ansible YAML inventory. vars holds each host's
// variables; only hosts in it are listed, so a node's inventory names just
// that node while keeping every group it belongs to.
func inventoryYAML(groups map[string]*Group, vars map[string]map[string]any) map[string]any {
	children := map[string]any{}
	for name, g := range groups {
		entry := map[string]any{}
		hosts := map[string]any{}
		for _, h := range g.Hosts {
			if v, ok := vars[h]; ok {
				hosts[h] = v
			}
		}
		if len(hosts) > 0 {
			entry["hosts"] = hosts
		}
		if len(g.Children) > 0 {
			c := map[string]any{}
			for _, ch := range g.Children {
				c[ch] = map[string]any{}
			}
			entry["children"] = c
		}
		if len(g.Vars) > 0 {
			entry["vars"] = g.Vars
		}
		children[name] = entry
	}
	return map[string]any{"all": map[string]any{"children": children}}
}

// Inventory is the network's Ansible inventory: the template's groups, each
// host's variables with its coredevs rosters resolved and its genesis and key
// paths pointed at the node's bundle, and the network variables under all.
// A node runs the playbook against it with --limit set to itself, so
// group_vars that read other hosts, such as bootnode ENRs, still find them.
func Inventory(n *spec.Network, d *spec.Defaults, hosts []Host, in *Infra, bootnodes []genesis.Bootnode, signer string, gv *GroupVars, src Sources) (map[string]any, error) {
	records := map[string]genesis.Bootnode{}
	for _, b := range bootnodes {
		records[b.Name] = b
	}
	vars := map[string]map[string]any{}
	for _, h := range hosts {
		ih, ok := in.Hosts[h.Name]
		if !ok {
			return nil, fmt.Errorf("infra.json has no host %s; run devnetctl infra apply", h.Name)
		}
		v := HostVars(h, ih)
		groups := []string{"all", strings.ReplaceAll(h.Group, "-", "_")}
		if !h.Bootnode {
			groups = append(groups, h.CL, h.EL)
		}
		r, err := gv.RosterVars(groups, src.Roster)
		if err != nil {
			return nil, err
		}
		for k, x := range r {
			v[k] = x
		}
		// Host vars, so no group_vars override can point them elsewhere.
		v["eth_testnet_config_local_dir_src"] = NodeNetworkConfigDir
		v["validator_keys_local_dir"] = NodeValidatorKeysDir
		if h.Bootnode {
			// The records bootnodoor's facts would publish at runtime, so
			// every node knows every bootnode before any of them boots.
			b, ok := records[h.Name]
			if !ok || b.IP != ih.IPv4 {
				return nil, fmt.Errorf("bootnodes.yaml has no record for %s at %s; run devnetctl genesis", h.Name, ih.IPv4)
			}
			v["bootnodoor_fact_enr"] = b.ENR
			v["bootnodoor_fact_el_enr"] = b.ELENR
			v["bootnodoor_fact_enode"] = b.Enode
			v["ethereum_node_fact_discovery_cl_enr"] = ""
			v["ethereum_node_fact_discovery_el_enr"] = ""
		}
		vars[h.Name] = v
	}
	for name := range in.Hosts {
		if _, ok := vars[name]; !ok {
			return nil, fmt.Errorf("infra.json has host %s, which network.yaml no longer defines", name)
		}
	}
	all := NetworkVars(n, d)
	var hostVars []map[string]any
	for _, h := range hosts {
		hostVars = append(hostVars, vars[h.Name])
	}
	keys, err := GitHubKeys(hostVars, src)
	if err != nil {
		return nil, err
	}
	quoted := map[string]any{}
	for user, k := range keys {
		quoted[user] = unsafe(k)
	}
	all["devnet_github_keys"] = quoted
	all["bootstrap_default_user_authorized_keys"] = AuthorizedKeysTemplate
	tmpl, err := src.URL(NginxProxyTemplateURL)
	if err != nil {
		return nil, err
	}
	all["docker_nginx_proxy_conf_tmpl"] = unsafe(tmpl)
	// The applier runs as root; roles that ask for sudo would fail on a
	// node without it.
	all["ansible_become"] = false
	all["upgradoor_signer_public_key"] = signer
	inv := inventoryYAML(Groups(hosts), vars)
	inv["all"].(map[string]any)["vars"] = all
	return inv, nil
}

// unsafe tags text fetched from outside so Ansible never templates it, as it
// never templates a lookup's result: nginx-proxy's template is a Go template
// full of {{ }}, and nothing from GitHub may run as Jinja on a node.
func unsafe(s string) *yaml.Node {
	return &yaml.Node{Kind: yaml.ScalarNode, Tag: "!unsafe", Value: s}
}
