package main

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"

	"gopkg.in/yaml.v3"

	devnets "github.com/ethpandaops/ethereum-devnets"
	"github.com/ethpandaops/ethereum-devnets/internal/genesis"
	"github.com/ethpandaops/ethereum-devnets/internal/render"
	"github.com/ethpandaops/ethereum-devnets/internal/spec"
)

// renderTooling writes the network's Kubernetes charts to kubernetes/<tool>/
// next to network.yaml, which core ArgoCD deploys, and removes the charts of
// tools no longer listed. kubernetes/<tool>.yaml files are the network's own
// overrides of a tool's values; render reads them and never writes them.
func renderTooling(n *spec.Network, hosts []render.Host, path, dir string) error {
	signer, missing, err := readSigner(dir)
	if missing != "" || err != nil {
		return err
	}
	kdir := filepath.Join(filepath.Dir(path), "kubernetes")
	overrides := map[string]map[string]any{}
	entries, err := os.ReadDir(kdir)
	if err != nil && !os.IsNotExist(err) {
		return err
	}
	for _, e := range entries {
		name, ok := strings.CutSuffix(e.Name(), ".yaml")
		if e.IsDir() || !ok {
			continue
		}
		raw, err := os.ReadFile(filepath.Join(kdir, e.Name()))
		if err != nil {
			return err
		}
		var v map[string]any
		if err := yaml.Unmarshal(raw, &v); err != nil {
			return fmt.Errorf("%s: %w", filepath.Join(kdir, e.Name()), err)
		}
		overrides[name] = v
	}
	rel, err := filepath.Rel(repoRoot(path), filepath.Dir(path))
	if err != nil {
		return err
	}
	in := render.ToolingInput{
		Hosts: hosts, ChainID: genesis.Derive(n.Name).ChainID, SignerPublicKey: signer,
		RepoPath: filepath.ToSlash(rel), Overrides: overrides,
	}
	// forky needs the chain's timing, which genesis fixes.
	if slices.Contains(n.Tooling, "forky") {
		var c struct {
			Preset      string `yaml:"PRESET_BASE"`
			MinGenesis  uint64 `yaml:"MIN_GENESIS_TIME"`
			Delay       uint64 `yaml:"GENESIS_DELAY"`
			SlotMS      uint64 `yaml:"SLOT_DURATION_MS"`
			SlotSeconds uint64 `yaml:"SECONDS_PER_SLOT"`
		}
		p := filepath.Join(dir, "network-config", "config.yaml")
		raw, err := os.ReadFile(p)
		if err != nil {
			return fmt.Errorf("forky: %w; run devnetctl genesis", err)
		}
		if err := yaml.Unmarshal(raw, &c); err != nil {
			return fmt.Errorf("%s: %w", p, err)
		}
		in.GenesisTime, in.SecondsPerSlot, in.SlotsPerEpoch = c.MinGenesis+c.Delay, c.SlotSeconds, 32
		if c.SlotMS > 0 {
			in.SecondsPerSlot = c.SlotMS / 1000
		}
		if c.Preset == "minimal" {
			in.SlotsPerEpoch = 8
		}
	}
	files, err := render.Tooling(devnets.Tooling, n, in)
	if err != nil {
		return fmt.Errorf("%s: %w", path, err)
	}
	tools := map[string]bool{}
	for name := range files {
		tools[strings.SplitN(name, "/", 2)[0]] = true
	}
	// Each chart directory is generated whole, so start it empty.
	for _, e := range entries {
		if e.IsDir() {
			if _, err := os.Stat(filepath.Join(kdir, e.Name(), "Chart.yaml")); err == nil {
				os.RemoveAll(filepath.Join(kdir, e.Name()))
			}
		}
	}
	for name, b := range files {
		p := filepath.Join(kdir, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			return err
		}
		if strings.HasSuffix(name, ".yaml") && !strings.Contains(name, "/templates/") {
			b = append([]byte(fmt.Sprintf(header, "render")), b...)
		}
		if err := os.WriteFile(p, b, 0o644); err != nil {
			return err
		}
	}
	names := make([]string, 0, len(tools))
	for t := range tools {
		names = append(names, t)
	}
	sort.Strings(names)
	fmt.Printf("%s: %s\n", kdir, strings.Join(names, ", "))
	return nil
}

// runPublish uploads the network's public files to the bucket in the
// environment, the public one: <network>/config/ with the genesis files and
// bootnode lists that config.<network> serves, and
// <network>/validator-ranges.json.
func runPublish(ctx context.Context, n *spec.Network, d *spec.Defaults, dir string) error {
	var bn struct {
		Bootnodes []genesis.Bootnode `yaml:"bootnodes"`
	}
	raw, err := os.ReadFile(filepath.Join(dir, "bootnodes.yaml"))
	if err != nil {
		return fmt.Errorf("%w; run devnetctl genesis", err)
	}
	if err := yaml.Unmarshal(raw, &bn); err != nil {
		return fmt.Errorf("%s: %w", filepath.Join(dir, "bootnodes.yaml"), err)
	}
	files, err := render.PublicConfig(os.DirFS(filepath.Join(dir, "network-config")), bn.Bootnodes)
	if err != nil {
		return err
	}
	ranges, err := render.ValidatorRanges(render.Hosts(n, d))
	if err != nil {
		return err
	}
	c, err := bucketFromEnv()
	if err != nil {
		return err
	}
	objects := map[string][]byte{n.Name + "/validator-ranges.json": ranges}
	for name, b := range files {
		objects[n.Name+"/config/"+name] = b
	}
	keys := make([]string, 0, len(objects))
	for k := range objects {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	if err := parallel(keys, func(k string) error { return c.Put(ctx, k, objects[k]) }); err != nil {
		return err
	}
	fmt.Printf("%s: published %d objects\n", n.Name, len(keys))
	return nil
}
