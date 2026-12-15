package main

import (
	"bytes"
	"fmt"
	"os"

	"gopkg.in/yaml.v3"

	"github.com/ethpandaops/ethereum-devnets/internal/spec"
)

// runSplit writes a validators map into network.yaml that gives fleet nodes
// perNode validators each, in fleet order, until genesis.validators are all
// assigned. It runs once, when creating a network; after that the map is
// edited by hand, so it refuses to replace one.
func runSplit(path string, perNode int) error {
	if perNode < 1 {
		return fmt.Errorf("-per-node must be at least 1")
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	n, err := spec.Parse(path, raw)
	if err != nil {
		return err
	}
	if n.Validators != nil {
		return fmt.Errorf("%s: already has a validators map; edit it by hand", path)
	}
	var doc yaml.Node
	if err := yaml.Unmarshal(raw, &doc); err != nil {
		return err
	}
	m := &yaml.Node{Kind: yaml.MappingNode}
	next, total, holders := 0, n.Genesis.Validators, 0
	for _, fn := range n.FleetNodes() {
		if fn.Entry.Builder {
			continue
		}
		holders++
		if next >= total {
			break
		}
		r := spec.Range{Start: next, End: min(next+perNode, total)}
		next = r.End
		m.Content = append(m.Content,
			&yaml.Node{Kind: yaml.ScalarNode, Value: fn.Name},
			&yaml.Node{Kind: yaml.SequenceNode, Style: yaml.FlowStyle, Content: []*yaml.Node{{Kind: yaml.ScalarNode, Value: r.String()}}})
	}
	if next < total {
		return fmt.Errorf("%d nodes at %d each hold %d of %d validators; raise -per-node or add nodes", holders, perNode, next, total)
	}
	root := doc.Content[0]
	root.Content = append(root.Content, &yaml.Node{Kind: yaml.ScalarNode, Value: "validators"}, m)
	var buf bytes.Buffer
	enc := yaml.NewEncoder(&buf)
	enc.SetIndent(2)
	if err := enc.Encode(&doc); err != nil {
		return err
	}
	if err := os.WriteFile(path, buf.Bytes(), 0o644); err != nil {
		return err
	}
	fmt.Printf("%s: %d validators over %d nodes\n", path, total, len(m.Content)/2)
	return nil
}
