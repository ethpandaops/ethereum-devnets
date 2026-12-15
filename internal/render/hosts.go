// Package render expands a network spec into concrete hosts. It reproduces
// what template-devnets' Terraform computes today, so an identical devnet gets
// the same host names, validator ranges, regions and supernode flags.
package render

import (
	"crypto/md5"
	"encoding/hex"
	"fmt"
	"strconv"

	"github.com/ethpandaops/ethereum-devnets/internal/spec"
)

// Host is one machine of the network.
type Host struct {
	Name      string `yaml:"name" json:"name"`
	Group     string `yaml:"group" json:"group"`
	Cloud     string `yaml:"cloud" json:"cloud"`
	Region    string `yaml:"region" json:"region"`
	Arch      string `yaml:"arch" json:"arch"`
	Size      string `yaml:"size,omitempty" json:"size,omitempty"`
	Bootnode  bool   `yaml:"bootnode,omitempty" json:"bootnode,omitempty"`
	CL        string `yaml:"cl,omitempty" json:"cl,omitempty"`
	EL        string `yaml:"el,omitempty" json:"el,omitempty"`
	Supernode bool   `yaml:"supernode" json:"supernode"`
	// Builder hosts run buildoor; BuilderIndex picks its key from
	// secret_buildoor_builder_mnemonic.
	Builder      bool `yaml:"builder,omitempty" json:"builder,omitempty"`
	BuilderIndex *int `yaml:"builder_index,omitempty" json:"builder_index,omitempty"`
	// Validators are the node's validator ranges from network.yaml, sorted.
	Validators []spec.Range `yaml:"-" json:"-"`
	// Keyrange is Validators as the .keyrange marker writes them.
	Keyrange string `yaml:"validators,omitempty" json:"validators,omitempty"`
}

// Hosts expands bootnodes, then the fleet in order, with each node's
// validator ranges from the validators map.
func Hosts(n *spec.Network, d *spec.Defaults) []Host {
	var hosts []Host
	for i := 0; i < n.Bootnodes.Count; i++ {
		name := fmt.Sprintf("bootnode-%d", i+1)
		hosts = append(hosts, Host{
			Name:      name,
			Group:     "bootnode",
			Cloud:     n.Bootnodes.Cloud,
			Region:    n.Bootnodes.Regions[i%len(n.Bootnodes.Regions)],
			Arch:      "amd64",
			Size:      n.Bootnodes.Size,
			Bootnode:  true,
			Supernode: true,
		})
	}
	builders := 0
	for _, fn := range n.FleetNodes() {
		f := fn.Entry
		regions := f.Regions
		if regions == nil {
			regions = d.Regions[f.Cloud]
		}
		ranges := n.NodeRanges(fn.Name)
		supernode := spec.Count(ranges) >= 128
		if f.Supernode != nil {
			supernode = *f.Supernode
		}
		h := Host{
			Name:       fn.Name,
			Group:      f.Group(),
			Cloud:      f.Cloud,
			Region:     pickRegion(fn.Name, regions),
			Arch:       f.Arch,
			Size:       f.Size,
			CL:         f.CL(),
			EL:         f.EL(),
			Supernode:  supernode,
			Validators: ranges,
			Keyrange:   spec.Ranges(ranges),
		}
		if f.Builder {
			i := builders
			h.Builder, h.BuilderIndex = true, &i
			builders++
		}
		hosts = append(hosts, h)
	}
	return hosts
}

// pickRegion matches Terraform's
// regions[parseint(substr(md5(name), 0, 8), 16) % length(regions)].
func pickRegion(name string, regions []string) string {
	sum := md5.Sum([]byte(name))
	v, _ := strconv.ParseUint(hex.EncodeToString(sum[:])[:8], 16, 64)
	return regions[v%uint64(len(regions))]
}
