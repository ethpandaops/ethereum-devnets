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
	// RepoPath is the network's directory in the repository, such as
	// networks/pilot/devnet-1.
	RepoPath string
	// GenesisTime, SecondsPerSlot and SlotsPerEpoch come from the network's
	// genesis config.yaml; forky needs them.
	GenesisTime, SecondsPerSlot, SlotsPerEpoch uint64
	// Overrides are the network's kubernetes/<tool>.yaml, merged last.
	Overrides map[string]map[string]any
}

// Tooling renders the network's Kubernetes charts: config, always, and each
// tool network.yaml lists. It returns files keyed by <tool>/<path>. Secret
// values appear only as argocd-vault-plugin <path:...> references, which
// mgmt's ArgoCD fills in from the network's kubernetes.sops.yaml or its own
// devnets.enc.yaml; nothing here reads a secret.
func Tooling(defaults fs.FS, n *spec.Network, in ToolingInput) (map[string][]byte, error) {
	sub := n.Name + "." + Domain
	tools := n.Charts()
	for name := range in.Overrides {
		if !contains(tools, name) {
			return nil, fmt.Errorf("kubernetes/%s.yaml: %s is not a chart of a listed tool", name, name)
		}
	}
	syncoor := syncoorValues(n, sub)
	values := map[string]map[string]any{
		"config":         configValues(n, in, sub),
		"dora":           doraValues(n, in, sub),
		"upgradoor":      upgradoorValues(n, in, sub),
		"authenticatoor": authenticatoorValues(sub),
		"checkpointz":    checkpointzValues(in, sub),
		"spamoor":        spamoorValues(in, sub),
		"assertoor":      assertoorValues(in, sub),
		"homepage":       homepageValues(n, in, sub),
		"erpc":           erpcValues(in, sub),
		"dugtrio":        dugtrioValues(n, in, sub),
		"faucet":         faucetValues(n, in, sub),
		"faucet-agents":  faucetAgentsValues(n, in, sub),
		"buildoor":       buildoorValues(in, sub),
		"forkmon":        forkmonValues(n, in, sub),
		"forky":          forkyValues(n, in, sub),
		"tracoor":        tracoorValues(n, in, sub),
		"slashoor":       slashoorValues(n, in, sub),
		"syncoor-server": {"syncoor-server": syncoor["syncoor-server"]},
		"syncoor-web":    {"syncoor-web": syncoor["syncoor-web"]},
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
		// The upgradoor and erpc charts take their config file as one string.
		if u, ok := v[tool].(map[string]any); ok && (tool == "upgradoor" || tool == "erpc") {
			if c, ok := u["config"].(map[string]any); ok {
				// Every erpc project serves from all the nodes.
				if tool == "erpc" {
					projects, _ := c["projects"].([]any)
					for _, p := range projects {
						if p, ok := p.(map[string]any); ok {
							p["upstreams"] = erpcUpstreams(in, sub)
						}
					}
				}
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
		"extraEnv":           doraEnv(n),
	}
	if builders {
		d["buildoorOverviewUrl"] = "https://buildoor." + sub
	}
	return map[string]any{"dora": d}
}

func doraEnv(n *spec.Network) []any {
	env := [][2]string{
		{"FRONTEND_PPROF", "true"},
		{"FRONTEND_SHOW_SENSITIVE_PEER_INFOS", "true"},
		{"API_CORS_ORIGINS", "*"},
		{"FRONTEND_ENABLE_DAS_GUARDIAN_MASS_SCAN", "true"},
	}
	if n.Shipping.XatuOn() {
		dsn := func(stage, host string) string {
			return "https://pandaops-dora:<path:/secrets/services/services.enc.yaml#clickhouse | jsonPath {." + stage + ".chproxy.pandaops-dora}>@" + host + ".xatu.ethpandaops.io"
		}
		env = append(env,
			[2]string{"XATU_ENABLED", "true"},
			[2]string{"XATU_NETWORK_NAME", n.Name},
			[2]string{"XATU_RAW_CLICKHOUSE_DSN", dsn("raw", "clickhouse")},
			[2]string{"XATU_RAW_CLICKHOUSE_CACHED_DSN", dsn("raw", "clickhouse-raw-cached")},
			[2]string{"XATU_RAW_DATABASE", n.Name},
			[2]string{"XATU_CBT_CLICKHOUSE_DSN", dsn("refined", "clickhouse-refined")},
			[2]string{"XATU_CBT_CLICKHOUSE_CACHED_DSN", dsn("refined", "clickhouse-refined-cached")},
			[2]string{"XATU_CBT_DATABASE", n.Name},
		)
	}
	out := make([]any, len(env))
	for i, e := range env {
		out[i] = map[string]any{"name": e[0], "value": e[1]}
	}
	return out
}

// upgradoorBeacons is how many beacon nodes the controller watches.
const upgradoorBeacons = 10

func upgradoorValues(n *spec.Network, in ToolingInput, sub string) map[string]any {
	var beacons []any
	for _, h := range clients(in.Hosts) {
		if len(beacons) == upgradoorBeacons {
			break
		}
		beacons = append(beacons, withAuth("bn", h.Name, sub))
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

func authenticatoorValues(sub string) map[string]any {
	issuer := "https://auth." + sub
	return map[string]any{"authenticatoor": map[string]any{
		"issuer":             issuer,
		"allowedReturnHosts": []any{"*." + sub},
		// providers is a list, so merge replaces it whole.
		"providers": []any{map[string]any{"name": "authentik", "type": "oidc", "oidc": map[string]any{
			"issuerURL":        "https://authentik.analytics.production.platform.ethpandaops.io/application/o/authenticatoor/",
			"callbackURL":      issuer + "/authentik/callback",
			"clientId":         "authenticatoor",
			"clientSecretFile": "/etc/authenticatoor/secrets/oidc-client-secret",
			"bearer": map[string]any{
				"issuerURL": "https://authentik.analytics.production.platform.ethpandaops.io/application/o/devnet-authenticatoor/",
				"audiences": []any{"devnet-authenticatoor"},
			},
			"teamRules": []any{map[string]any{"claim": "groups", "prefix": "team:"}},
		}}},
		"ingress": map[string]any{"hosts": ingressHosts("auth." + sub)},
	}}
}

// withAuth is a node endpoint with the shared nginx login in its URL.
func withAuth(prefix, host, sub string) string {
	return "https://" + auth("name") + ":" + auth("password") + "@" + prefix + "-" + host + ".srv." + sub
}

// privkey is an argocd-vault-plugin reference to a funded account's key in
// the network's kubernetes.sops.yaml (genesis.ToolingAccounts).
func privkey(key string) string {
	return "<path:../../kubernetes.sops.yaml#" + key + ">"
}

func checkpointzValues(in ToolingInput, sub string) map[string]any {
	var upstreams []any
	for _, h := range clients(in.Hosts) {
		upstreams = append(upstreams, map[string]any{"name": h.Name, "address": withAuth("bn", h.Name, sub), "dataProvider": true})
	}
	return map[string]any{"checkpointz": map[string]any{
		"ingress": map[string]any{"hosts": ingressHosts("checkpoint-sync." + sub)},
		"config":  map[string]any{"beacon": map[string]any{"upstreams": upstreams}},
	}}
}

func spamoorValues(in ToolingInput, sub string) map[string]any {
	var rpcs []any
	for _, h := range clients(in.Hosts) {
		// Groups are the name's parts, such as buildoor, lighthouse, geth and 1,
		// and the name itself, so spammers can pick nodes by client.
		groups := strings.Join(append(strings.Split(h.Name, "-"), h.Name), ",")
		rpcs = append(rpcs, "group("+groups+")name("+h.Name+")"+withAuth("rpc", h.Name, sub))
	}
	return map[string]any{"spamoor": map[string]any{
		"ingress":         map[string]any{"hosts": ingressHosts("spamoor." + sub)},
		"privateKey":      privkey("secret_spamoor_privkey"),
		"authProviderUrl": "https://auth." + sub,
		"rpcEndpoints":    rpcs,
	}}
}

func assertoorValues(in ToolingInput, sub string) map[string]any {
	var endpoints, pairs, validators []any
	for _, h := range clients(in.Hosts) {
		endpoints = append(endpoints, map[string]any{
			"name": h.Name, "executionUrl": withAuth("rpc", h.Name, sub), "consensusUrl": withAuth("bn", h.Name, sub),
		})
		pairs = append(pairs, h.Name)
		if len(h.Validators) > 0 {
			validators = append(validators, h.Name)
		}
	}
	return map[string]any{"assertoor": map[string]any{
		"ingress":                 map[string]any{"hosts": ingressHosts("assertoor." + sub)},
		"authProviderUrl":         "https://auth." + sub,
		"endpoints":               endpoints,
		"validatorNamesInventory": "https://config." + sub + "/api/v1/nodes/validator-ranges",
		"globalVariables": map[string]any{
			"walletPrivkey":      privkey("secret_assertoor_privkey"),
			"clientPairNames":    pairs,
			"validatorPairNames": validators,
		},
	}}
}

// homepageLinks are the tools the homepage links to when the network deploys
// them: the theme's params.ethereum key and the link's name.
var homepageLinks = []struct{ tool, key, name, prefix string }{
	{"erpc", "rpcUrl", "JSON RPC", "rpc"},
	{"dugtrio", "beaconRpcUrl", "Beacon RPC", "beacon"},
	{"dora", "doraUrl", "Dora the Explorer", "dora"},
	{"faucet", "faucetUrl", "Faucet", "faucet"},
	{"assertoor", "assertoorUrl", "Assertoor", "assertoor"},
	{"spamoor", "spamoorUrl", "Spamoor", "spamoor"},
	{"checkpointz", "checkpointSyncUrl", "Checkpoint Sync", "checkpoint-sync"},
	{"upgradoor", "upgradoorUrl", "Upgradoor", "upgradoor"},
	{"syncoor", "syncoorUrl", "Syncoor", "syncoor"},
	{"forkmon", "forkmonUrl", "Forkmon", "forkmon"},
}

func homepageValues(n *spec.Network, in ToolingInput, sub string) map[string]any {
	base := "https://" + sub
	cfg := "https://config." + sub
	eth := map[string]any{
		"chainName": n.Name,
		"chainId":   fmt.Sprint(in.ChainID),
		"github":    "https://github.com/ethpandaops/ethereum-devnets/tree/master/" + in.RepoPath,
	}
	links := []any{map[string]any{"name": "Network config", "dataLookup": "github"}}
	for _, l := range homepageLinks {
		if contains(n.Tooling, l.tool) {
			eth[l.key] = "https://" + l.prefix + "." + sub
			links = append(links, map[string]any{"name": l.name, "dataLookup": l.key})
		}
	}
	var md strings.Builder
	fmt.Fprintf(&md, "## Network config\n%s\n\n", eth["github"])
	fmt.Fprintf(&md, "## Validator ranges\n- %s/api/v1/nodes/validator-ranges\n\n", cfg)
	md.WriteString("## Genesis configuration\n### Execution layer clients\n")
	for _, f := range elFiles {
		fmt.Fprintf(&md, "- %s/el/%s\n", cfg, f)
	}
	md.WriteString("\n### Consensus layer clients\n")
	for _, f := range PublicConfigFiles {
		if !contains(elFiles, f) {
			fmt.Fprintf(&md, "- %s/cl/%s\n", cfg, f)
		}
	}
	return map[string]any{"testnet-homepage": map[string]any{
		"ingress":        map[string]any{"hosts": ingressHosts(sub)},
		"customArgs":     []any{"-b", base},
		"customMarkdown": md.String(),
		"config": map[string]any{
			"baseURL": base,
			"title":   n.Name,
			"params":  map[string]any{"ethereum": eth, "links": links},
		},
	}}
}

func erpcUpstreams(in ToolingInput, sub string) []any {
	var out []any
	for _, h := range clients(in.Hosts) {
		out = append(out, map[string]any{"endpoint": withAuth("rpc", h.Name, sub)})
	}
	return out
}

func erpcValues(in ToolingInput, sub string) map[string]any {
	return map[string]any{"erpc": map[string]any{
		"ingress": map[string]any{"hosts": ingressHosts("rpc." + sub)},
		"config": map[string]any{"server": map[string]any{"aliasing": map[string]any{"rules": []any{map[string]any{
			"matchDomain": "*", "serveProject": "main", "serveArchitecture": "evm", "serveChain": fmt.Sprint(in.ChainID),
		}}}}},
	}}
}

func dugtrioValues(n *spec.Network, in ToolingInput, sub string) map[string]any {
	var endpoints []any
	for _, h := range clients(in.Hosts) {
		endpoints = append(endpoints, map[string]any{"name": h.Name, "url": withAuth("bn", h.Name, sub)})
	}
	return map[string]any{"dugtrio": map[string]any{
		"ingress":              map[string]any{"hosts": ingressHosts("beacon." + sub)},
		"dugtrioFrontendTitle": "Dugtrio: " + n.Name,
		"endpoints":            endpoints,
	}}
}

func faucetValues(n *spec.Network, in ToolingInput, sub string) map[string]any {
	var rpcs []any
	for _, h := range clients(in.Hosts) {
		rpcs = append(rpcs, map[string]any{"name": h.Name, "url": withAuth("rpc", h.Name, sub), "priority": 5})
	}
	f := map[string]any{
		"ingress":                              map[string]any{"hosts": ingressHosts("faucet." + sub)},
		"faucetTitle":                          n.Name + " PoW Faucet",
		"faucetPrivkey":                        privkey("secret_faucet_privkey"),
		"faucetRpcEndpoints":                   rpcs,
		"faucetAuthenticatoorAuthUrl":          "https://auth." + sub,
		"faucetAuthenticatoorExpectedAudience": sub,
	}
	if len(rpcs) > 0 {
		f["faucetRpcUrl"] = rpcs[0].(map[string]any)["url"]
	}
	if contains(n.Tooling, "dora") {
		f["faucetExplorerLink"] = "https://dora." + sub + "/tx/{txid}"
	}
	return map[string]any{"powfaucet": f}
}

// faucetAgentsValues is the faucet's RPC endpoints and explorer link, behind
// the chart's basic-auth middleware, which Traefik names <namespace>-<name>.
func faucetAgentsValues(n *spec.Network, in ToolingInput, sub string) map[string]any {
	f := faucetValues(n, in, sub)["powfaucet"].(map[string]any)
	return map[string]any{"powfaucet": map[string]any{
		"ingress": map[string]any{
			"hosts":       ingressHosts("faucet-agents." + sub),
			"annotations": map[string]any{"traefik.ingress.kubernetes.io/router.middlewares": n.Name + "-basic-auth@kubernetescrd"},
		},
		"faucetTitle":        n.Name + " Agent Faucet",
		"faucetPrivkey":      privkey("secret_faucet_agents_privkey"),
		"faucetRpcUrl":       f["faucetRpcUrl"],
		"faucetRpcEndpoints": f["faucetRpcEndpoints"],
		"faucetExplorerLink": f["faucetExplorerLink"],
		"extraEnv":           []any{map[string]any{"name": "FAUCET_ETH_REST_WALLET_KEY", "value": privkey("secret_faucet_agents_rest_privkey")}},
	}}
}

func buildoorValues(in ToolingInput, sub string) map[string]any {
	var apis []any
	for _, h := range clients(in.Hosts) {
		if h.Builder {
			apis = append(apis, "https://api-"+h.Name+".srv."+sub)
		}
	}
	return map[string]any{"buildoor-overview": map[string]any{
		"ingress": map[string]any{"hosts": ingressHosts("buildoor." + sub)},
		"hosts":   apis,
	}}
}

// slashoorValues points slashoor at every beacon node, which it watches and
// submits slashings through, and at dora for older proposer slashings.
func slashoorValues(n *spec.Network, in ToolingInput, sub string) map[string]any {
	var endpoints []any
	for _, h := range clients(in.Hosts) {
		endpoints = append(endpoints, withAuth("bn", h.Name, sub))
	}
	config := map[string]any{"beacon": map[string]any{"endpoints": endpoints}}
	if contains(n.Tooling, "dora") {
		config["dora"] = map[string]any{"enabled": true, "url": "https://dora." + sub}
	}
	return map[string]any{"slashoor": map[string]any{"config": config}}
}

func forkmonValues(n *spec.Network, in ToolingInput, sub string) map[string]any {
	var endpoints []any
	for _, h := range clients(in.Hosts) {
		endpoints = append(endpoints, map[string]any{"name": h.Name, "addr": withAuth("rpc", h.Name, sub)})
	}
	return map[string]any{"forkmon": map[string]any{
		"ingress":   map[string]any{"hosts": ingressHosts("forkmon." + sub)},
		"network":   n.Name,
		"endpoints": endpoints,
	}}
}

func forkyValues(n *spec.Network, in ToolingInput, sub string) map[string]any {
	var sources []any
	for _, h := range clients(in.Hosts) {
		sources = append(sources, map[string]any{"name": h.Name, "type": "beacon_node", "config": map[string]any{
			"address": withAuth("bn", h.Name, sub), "polling_interval": fmt.Sprintf("%ds", in.SecondsPerSlot),
		}})
	}
	return map[string]any{"forky": map[string]any{
		"ingress": map[string]any{"hosts": ingressHosts("forky." + sub)},
		"config": map[string]any{"forky": map[string]any{
			"store": map[string]any{"config": map[string]any{"key_prefix": n.Name + "/forky"}},
			"ethereum": map[string]any{"network": map[string]any{"name": n.Name, "spec": map[string]any{
				"seconds_per_slot": in.SecondsPerSlot, "slots_per_epoch": in.SlotsPerEpoch, "genesis_time": in.GenesisTime,
			}}},
			"sources": sources,
		}},
	}}
}

// latestFork is the last fork network.yaml schedules, such as gloas, leaving
// out the post-quantum ones, pq and izar.
func latestFork(n *spec.Network) string {
	last := ""
	for _, f := range genesis.Forks {
		if _, ok := n.Genesis.Forks[f.Name]; ok && f.Name != "pq" && f.Name != "izar" {
			last = f.Name
		}
	}
	return last
}

func tracoorValues(n *spec.Network, in ToolingInput, sub string) map[string]any {
	var agents []any
	for _, h := range clients(in.Hosts) {
		agents = append(agents, map[string]any{"name": h.Name, "ethereum": map[string]any{
			"overrideNetworkName": n.Name,
			"beacon":              map[string]any{"nodeAddress": withAuth("bn", h.Name, sub)},
			"execution": map[string]any{
				"nodeAddress": withAuth("rpc", h.Name, sub), "traceDisableMemory": true, "traceDisableStack": true, "traceDisableStorage": true,
			},
		}})
	}
	return map[string]any{"tracoor-single": map[string]any{
		"ingress": map[string]any{"http": map[string]any{"hosts": ingressHosts("tracoor." + sub)}},
		"config": map[string]any{
			"shared": map[string]any{"store": map[string]any{"config": map[string]any{"bucket_name": n.Name + "/tracoor"}}},
			"server": map[string]any{"ethereum": map[string]any{
				"config": map[string]any{"repository": "ethpandaops/ethereum-devnets", "branch": "master", "path": in.RepoPath + "/config/network-config"},
				"tools":  map[string]any{"zcli": map[string]any{"fork": latestFork(n)}},
			}},
			"agents": agents,
		},
	}}
}

// syncoorHosts is an app-template ingress host routed to the main service.
func syncoorHosts(host string) []any {
	return []any{map[string]any{"host": host, "paths": []any{map[string]any{
		"path": "/", "pathType": "Prefix", "service": map[string]any{"identifier": "main", "port": "http"},
	}}}}
}

// syncoorRuns are the result directories syncoor runs write per network, as
// on glamsterdam-devnet-8: the suffix and how the UI labels it.
var syncoorRuns = []struct{ name, label, suffix string }{
	{"cl-full-checkpoint-sync", "CL Fullnode + CL Checkpoint Sync", ""},
	{"cl-super-checkpoint-sync", "CL Supernode + CL Checkpoint Sync", "-clsupernode"},
	{"cl-full-genesis-sync", "CL Fullnode + CL Genesis Sync", "-clcheckpointsyncdisabled"},
	{"cl-super-genesis-sync", "CL Supernode + CL Genesis Sync", "-clsupernode-clcheckpointsyncdisabled"},
}

func syncoorValues(n *spec.Network, sub string) map[string]any {
	var dirs []any
	for _, r := range syncoorRuns {
		dirs = append(dirs, map[string]any{"name": r.name, "displayName": r.label, "url": "https://syncoor-data.ethpandaops.io/devnets/" + n.Name + r.suffix})
	}
	cfg, _ := json.MarshalIndent(map[string]any{
		"directories":         dirs,
		"syncoorApiEndpoints": []any{map[string]any{"name": "Syncoor", "url": "https://syncoor-api." + sub}},
	}, "", "  ")
	return map[string]any{
		"syncoor-server": map[string]any{
			"secrets": map[string]any{"secretenv": map[string]any{"stringData": map[string]any{
				"AUTH_TOKEN": "syncoor" + auth("name") + ":" + auth("password"),
			}}},
			"ingress": map[string]any{"main": map[string]any{"hosts": syncoorHosts("syncoor-api." + sub)}},
		},
		"syncoor-web": map[string]any{
			"configMaps": map[string]any{"config": map[string]any{"data": map[string]any{"config.json": string(cfg) + "\n"}}},
			"ingress":    map[string]any{"main": map[string]any{"hosts": syncoorHosts("syncoor." + sub)}},
		},
	}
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
