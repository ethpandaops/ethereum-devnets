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
	// ValidatorStart and ValidatorEnd form the half-open range
	// [start, end); both are 0 for hosts without validators.
	ValidatorStart int `yaml:"validator_start,omitempty" json:"validator_start,omitempty"`
	ValidatorEnd   int `yaml:"validator_end,omitempty" json:"validator_end,omitempty"`
}

// Hosts expands bootnodes, then the fleet in order. Validator ranges are
// assigned contiguously in fleet order, starting at 0.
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

	// Several fleet entries may share a client pair; their hosts number on
	// from where the previous entry stopped, like Terraform's start_index.
	next := map[string]int{}
	validator := 0
	for _, f := range n.Fleet {
		regions := f.Regions
		if regions == nil {
			regions = d.Regions[f.Cloud]
		}
		supernode := f.Validators >= 128
		if f.Supernode != nil {
			supernode = *f.Supernode
		}
		for i := 0; i < f.Count; i++ {
			next[f.Clients]++
			name := fmt.Sprintf("%s-%d", f.Clients, next[f.Clients])
			h := Host{
				Name:      name,
				Group:     f.Clients,
				Cloud:     f.Cloud,
				Region:    pickRegion(name, regions),
				Arch:      f.Arch,
				Size:      f.Size,
				CL:        f.CL(),
				EL:        f.EL(),
				Supernode: supernode,
			}
			if f.Validators > 0 {
				h.ValidatorStart = validator
				validator += f.Validators
				h.ValidatorEnd = validator
			}
			hosts = append(hosts, h)
		}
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
