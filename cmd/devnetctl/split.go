package main

import (
	"fmt"
	"os"

	"gopkg.in/yaml.v3"

	"github.com/ethpandaops/ethereum-devnets/internal/spec"
)

// runSplit gives nodes perNode validators each, in name order, until
// genesis.validators are all assigned, writing each node's validators into
// network.yaml. It runs once, when creating a network; after that ranges are
// edited by hand, so it refuses when any node holds some.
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
	for _, nn := range n.NodeList() {
		if len(nn.Validators) > 0 {
			return fmt.Errorf("%s: nodes.%s already holds validators; edit them by hand", path, nn.Name)
		}
	}
	var doc yaml.Node
	if err := yaml.Unmarshal(raw, &doc); err != nil {
		return err
	}
	nodes := mapValue(doc.Content[0], "nodes")
	next, total, holders, given := 0, n.Genesis.Validators, 0, 0
	for _, nn := range n.NodeList() {
		if nn.Builder {
			continue
		}
		holders++
		if next >= total {
			break
		}
		r := spec.Range{Start: next, End: min(next+perNode, total)}
		next = r.End
		given++
		mapSet(mapValue(nodes, nn.Name), "validators", &yaml.Node{Kind: yaml.SequenceNode, Style: yaml.FlowStyle, Content: []*yaml.Node{{Kind: yaml.ScalarNode, Value: r.String()}}})
	}
	if next < total {
		return fmt.Errorf("%d nodes at %d each hold %d of %d validators; raise -per-node or add nodes", holders, perNode, next, total)
	}
	out, err := encodeYAML(&doc)
	if err != nil {
		return err
	}
	if err := os.WriteFile(path, out, 0o644); err != nil {
		return err
	}
	fmt.Printf("%s: %d validators over %d nodes\n", path, total, given)
	return nil
}
