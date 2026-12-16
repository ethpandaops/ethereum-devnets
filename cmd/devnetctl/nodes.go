package main

import (
	"bytes"
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"gopkg.in/yaml.v3"

	"github.com/ethpandaops/ethereum-devnets/internal/render"
	"github.com/ethpandaops/ethereum-devnets/internal/spec"
)

// runNodes edits nodes in network.yaml:
//
//	nodes add -network <network> [-count n] [-cloud c] [-builder] <cl>-<el>
//	nodes remove -network <network> <name>...
//
// add names new nodes one past the highest number their group has in
// network.yaml or config/infra.json, so a new host never takes the name of
// one that still runs. A builder also gets the next builder_index. remove
// refuses nodes that hold validators: move their ranges first.
func runNodes(args []string, d *spec.Defaults) error {
	if len(args) == 0 {
		return errors.New(usage)
	}
	switch args[0] {
	case "add":
		fs := flag.NewFlagSet("nodes add", flag.ExitOnError)
		setUsage(fs, "nodes")
		count := fs.Int("count", 1, "nodes to add")
		cloud := fs.String("cloud", "", "cloud (default: node_defaults.cloud)")
		builder := fs.Bool("builder", false, "ePBS builders, named buildoor-<cl>-<el>-<n>")
		paths, rest, err := parseNetworkArgs(fs, args[1:], false)
		if err != nil {
			return err
		}
		if len(rest) != 1 {
			return errors.New(usage)
		}
		return addNodes(paths[0], rest[0], *count, *cloud, *builder, d)
	case "remove":
		fs := flag.NewFlagSet("nodes remove", flag.ExitOnError)
		setUsage(fs, "nodes")
		paths, rest, err := parseNetworkArgs(fs, args[1:], false)
		if err != nil {
			return err
		}
		if len(rest) == 0 {
			return errors.New(usage)
		}
		return removeNodes(paths[0], rest, d)
	}
	return errors.New(usage)
}

func addNodes(path, pair string, count int, cloud string, builder bool, d *spec.Defaults) error {
	if count < 1 {
		return errors.New("-count must be at least 1")
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	n, err := spec.Load(path, raw, d)
	if err != nil {
		return err
	}
	group := pair
	if builder {
		group = "buildoor-" + pair
	}
	if _, ok := spec.ParseNodeName(group + "-1"); !ok {
		return fmt.Errorf("%q is not <consensus>-<execution>, such as lighthouse-geth", pair)
	}
	// Numbers still running count too: a node removed from network.yaml
	// keeps its host until the next infra apply.
	used := map[string]bool{}
	for name := range n.Nodes {
		used[name] = true
	}
	if in, err := render.LoadInfra(filepath.Join(filepath.Dir(path), "config", "infra.json")); err == nil {
		for name := range in.Hosts {
			used[name] = true
		}
	}
	next := 1
	for name := range used {
		if nn, ok := spec.ParseNodeName(name); ok && nn.Group == group && nn.Number >= next {
			next = nn.Number + 1
		}
	}
	nextIndex := 0
	for _, nn := range n.NodeList() {
		if nn.BuilderIndex != nil && *nn.BuilderIndex >= nextIndex {
			nextIndex = *nn.BuilderIndex + 1
		}
	}

	var doc yaml.Node
	if err := yaml.Unmarshal(raw, &doc); err != nil {
		return err
	}
	nodes := mapValue(doc.Content[0], "nodes")
	// Insert after the group's last node, so the file stays grouped.
	at := len(nodes.Content)
	for i := 0; i+1 < len(nodes.Content); i += 2 {
		if nn, ok := spec.ParseNodeName(nodes.Content[i].Value); ok && nn.Group == group {
			at = i + 2
		}
	}
	var added []string
	var add []*yaml.Node
	for i := 0; i < count; i++ {
		name := fmt.Sprintf("%s-%d", group, next+i)
		v := &yaml.Node{Kind: yaml.MappingNode, Style: yaml.FlowStyle}
		if cloud != "" {
			mapSet(v, "cloud", &yaml.Node{Kind: yaml.ScalarNode, Value: cloud})
		}
		if builder {
			mapSet(v, "builder_index", &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!int", Value: strconv.Itoa(nextIndex + i)})
		}
		add = append(add, &yaml.Node{Kind: yaml.ScalarNode, Value: name}, v)
		added = append(added, name)
	}
	nodes.Content = append(nodes.Content[:at], append(add, nodes.Content[at:]...)...)
	if err := writeChecked(path, &doc, d); err != nil {
		return err
	}
	fmt.Printf("%s: added %s\n", path, strings.Join(added, ", "))
	return nil
}

func removeNodes(path string, names []string, d *spec.Defaults) error {
	raw, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	n, err := spec.Load(path, raw, d)
	if err != nil {
		return err
	}
	for _, name := range names {
		node, ok := n.Nodes[name]
		if !ok {
			return fmt.Errorf("%s: no node %s", path, name)
		}
		if len(node.Validators) > 0 {
			return fmt.Errorf("%s: %s holds validators %s; move them to another node or to unassigned first", path, name, strings.Join(node.Validators, ", "))
		}
	}
	var doc yaml.Node
	if err := yaml.Unmarshal(raw, &doc); err != nil {
		return err
	}
	nodes := mapValue(doc.Content[0], "nodes")
	for _, name := range names {
		mapDelete(nodes, name)
	}
	if err := writeChecked(path, &doc, d); err != nil {
		return err
	}
	fmt.Printf("%s: removed %s; devnetctl up destroys their hosts\n", path, strings.Join(names, ", "))
	return nil
}

// networkPath finds network.yaml from its path, its directory, or the
// network's name, matched against every networks/*/*/network.yaml.
func networkPath(arg string) (string, error) {
	if strings.HasSuffix(arg, ".yaml") {
		return arg, nil
	}
	if p := filepath.Join(arg, "network.yaml"); exists(p) {
		return p, nil
	}
	all, _ := filepath.Glob(filepath.Join("networks", "*", "*", "network.yaml"))
	for _, p := range all {
		dir := filepath.Dir(p)
		if filepath.Base(filepath.Dir(dir))+"-"+filepath.Base(dir) == arg {
			return p, nil
		}
	}
	return "", fmt.Errorf("no network %s: give its network.yaml, its directory, or its name, from the repository root", arg)
}

// writeChecked writes doc to path if it still passes validate.
func writeChecked(path string, doc *yaml.Node, d *spec.Defaults) error {
	out, err := encodeYAML(doc)
	if err != nil {
		return err
	}
	if _, err := spec.Load(path, out, d); err != nil {
		return err
	}
	return os.WriteFile(path, out, 0o644)
}

// mapValue is the value of key in the YAML mapping m, or nil.
func mapValue(m *yaml.Node, key string) *yaml.Node {
	if m == nil {
		return nil
	}
	for i := 0; i+1 < len(m.Content); i += 2 {
		if m.Content[i].Value == key {
			return m.Content[i+1]
		}
	}
	return nil
}

// mapSet sets key in the YAML mapping m to v, appending it if missing.
func mapSet(m *yaml.Node, key string, v *yaml.Node) {
	for i := 0; i+1 < len(m.Content); i += 2 {
		if m.Content[i].Value == key {
			m.Content[i+1] = v
			return
		}
	}
	m.Content = append(m.Content, &yaml.Node{Kind: yaml.ScalarNode, Value: key}, v)
}

func mapDelete(m *yaml.Node, key string) {
	for i := 0; i+1 < len(m.Content); i += 2 {
		if m.Content[i].Value == key {
			m.Content = append(m.Content[:i], m.Content[i+2:]...)
			return
		}
	}
}

func encodeYAML(doc *yaml.Node) ([]byte, error) {
	var buf bytes.Buffer
	enc := yaml.NewEncoder(&buf)
	enc.SetIndent(2)
	if err := enc.Encode(doc); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}
