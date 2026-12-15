package main

import (
	"bytes"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"gopkg.in/yaml.v3"

	"github.com/ethpandaops/ethereum-devnets/internal/genesis"
	"github.com/ethpandaops/ethereum-devnets/internal/secrets"
	"github.com/ethpandaops/ethereum-devnets/internal/spec"
)

// runNew creates a network from an existing one, asking for what differs:
// network.yaml with its fleet, images and tooling, the network's ansible/ and
// kubernetes/*.yaml overrides, infra/main.tf, and its three SOPS files. The
// shared service credentials come from the source network's secrets; the
// mnemonic, seeds and passwords only this network uses are always new. It
// then offers to run devnetctl up. On any error it removes what it wrote.
func runNew(envFile string, d *spec.Defaults, delay time.Duration) (err error) {
	if !exists(".sops.yaml") || !exists("networks") {
		return errors.New("run devnetctl new from the repository root")
	}
	p, err := newPrompter()
	if err != nil {
		return err
	}
	srcs, _ := filepath.Glob(filepath.Join("networks", "*", "*", "network.yaml"))
	if len(srcs) == 0 {
		return errors.New("no network to start from in networks/")
	}
	sort.Slice(srcs, func(i, j int) bool {
		a, an := networkKey(srcs[i])
		b, bn := networkKey(srcs[j])
		return a < b || a == b && an < bn
	})
	fmt.Fprintln(p.tty, "Networks:")
	for _, s := range srcs {
		fmt.Fprintln(p.tty, "  "+filepath.Dir(s))
	}
	srcDir, err := p.ask("Start from", filepath.Dir(srcs[len(srcs)-1]))
	if err != nil {
		return err
	}
	srcDir = strings.TrimSuffix(filepath.Clean(srcDir), string(filepath.Separator)+"network.yaml")
	srcPath := filepath.Join(srcDir, "network.yaml")
	srcRaw, err := os.ReadFile(srcPath)
	if err != nil {
		return err
	}
	src, err := spec.Load(srcPath, srcRaw, d)
	if err != nil {
		return err
	}

	// Ask until the name passes every naming rule, such as the pattern the
	// ArgoCD project admits and the app name limit.
	var name, destDir, destPath string
	for {
		family, err := p.ask("Family", filepath.Base(filepath.Dir(srcDir)))
		if err != nil {
			return err
		}
		short, err := p.ask("Network", nextDevnet(family))
		if err != nil {
			return err
		}
		name, destDir = family+"-"+short, filepath.Join("networks", family, short)
		destPath = filepath.Join(destDir, "network.yaml")
		raw, err := newSpec(srcRaw, name, src.Name, src.Genesis.Validators, src.Genesis.Forks, false)
		if err == nil {
			_, err = spec.Load(destPath, raw, d)
		}
		if err == nil && exists(destDir) {
			err = fmt.Errorf("%s already exists", destDir)
		}
		if err == nil {
			break
		}
		fmt.Fprintln(p.tty, err)
	}

	a, err := p.ask("Genesis validators", strconv.Itoa(src.Genesis.Validators))
	if err != nil {
		return err
	}
	validators, err := strconv.Atoi(a)
	if err != nil || validators < 1 {
		return fmt.Errorf("%q is not a validator count", a)
	}
	a, err = p.ask("Forks, as name:epoch", formatForks(src.Genesis.Forks))
	if err != nil {
		return err
	}
	forks, err := parseForks(a)
	if err != nil {
		return err
	}
	resplit := validators != src.Genesis.Validators
	raw, err := newSpec(srcRaw, name, src.Name, validators, forks, resplit)
	if err != nil {
		return err
	}

	if err := os.MkdirAll(destDir, 0o755); err != nil {
		return err
	}
	defer func() {
		if err != nil {
			os.RemoveAll(destDir)
			fmt.Fprintf(os.Stderr, "%s: removed\n", destDir)
		}
	}()
	if err := os.WriteFile(destPath, raw, 0o644); err != nil {
		return err
	}
	if resplit {
		// The source's ranges cover its own count; spread the new count over
		// the same nodes, as evenly as whole numbers allow.
		n, err := spec.Parse(destPath, raw)
		if err != nil {
			return err
		}
		holders := 0
		for _, fn := range n.FleetNodes() {
			if !fn.Entry.Builder {
				holders++
			}
		}
		if holders == 0 {
			return errors.New("the fleet has no node that can hold validators")
		}
		if err := runSplit(destPath, (validators+holders-1)/holders); err != nil {
			return err
		}
	}
	if err := copyOverrides(srcDir, destDir); err != nil {
		return err
	}
	tf, err := os.ReadFile(filepath.Join(srcDir, "infra", "main.tf"))
	if err != nil {
		return err
	}
	tf = []byte(strings.ReplaceAll(strings.ReplaceAll(string(tf), filepath.ToSlash(srcDir), filepath.ToSlash(destDir)), src.Name, name))
	if err := os.MkdirAll(filepath.Join(destDir, "infra"), 0o755); err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(destDir, "infra", "main.tf"), tf, 0o644); err != nil {
		return err
	}
	raw, err = os.ReadFile(destPath)
	if err != nil {
		return err
	}
	n, err := spec.Load(destPath, raw, d)
	if err != nil {
		return err
	}
	if err := checkOverrides(n, d, destPath); err != nil {
		return err
	}
	shared, err := secrets.LoadNetwork(srcDir)
	if err != nil {
		return fmt.Errorf("your age key (SOPS_AGE_KEY_FILE) can't open %s's secrets: %w", src.Name, err)
	}
	if err := runSecretsInit(destPath, shared, srcDir); err != nil {
		return err
	}

	fmt.Printf("\n%s: created from %s. Edit its fleet, images or tooling now if they should differ.\n", destDir, src.Name)
	if extra, _ := filepath.Glob(filepath.Join(srcDir, "infra", "*.tf")); len(extra) > 1 {
		fmt.Printf("Only infra/main.tf was copied; %s's other .tf files are its own.\n", src.Name)
	}
	ok, err := p.confirm("Run devnetctl up now?")
	if err != nil || !ok {
		fmt.Printf("Next: devnetctl up %s\n", destPath)
		return nil
	}
	return runUp(destPath, envFile, d, delay)
}

// newSpec is the source network.yaml with the new name, validator count and
// forks. dropRanges removes the validators map and unassigned list, which
// only fit the source's count.
func newSpec(raw []byte, name, from string, validators int, forks map[string]int, dropRanges bool) ([]byte, error) {
	var doc yaml.Node
	if err := yaml.Unmarshal(raw, &doc); err != nil {
		return nil, err
	}
	root := doc.Content[0]
	find := func(m *yaml.Node, key string) int {
		for i := 0; i+1 < len(m.Content); i += 2 {
			if m.Content[i].Value == key {
				return i
			}
		}
		return -1
	}
	set := func(m *yaml.Node, key string, v *yaml.Node) {
		if i := find(m, key); i >= 0 {
			m.Content[i+1] = v
		} else {
			m.Content = append(m.Content, &yaml.Node{Kind: yaml.ScalarNode, Value: key}, v)
		}
	}
	// The source's opening comment describes the source.
	doc.HeadComment, root.HeadComment = "", ""
	if len(root.Content) > 0 {
		root.Content[0].HeadComment = ""
	}
	doc.HeadComment = fmt.Sprintf("%s, created with devnetctl new from %s.", name, from)
	set(root, "name", &yaml.Node{Kind: yaml.ScalarNode, Value: name})
	g := find(root, "genesis")
	if g < 0 {
		return nil, errors.New("network.yaml has no genesis")
	}
	set(root.Content[g+1], "validators", &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!int", Value: strconv.Itoa(validators)})
	fm := &yaml.Node{Kind: yaml.MappingNode, Style: yaml.FlowStyle}
	for _, f := range genesis.Forks {
		if e, ok := forks[f.Name]; ok {
			fm.Content = append(fm.Content, &yaml.Node{Kind: yaml.ScalarNode, Value: f.Name}, &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!int", Value: strconv.Itoa(e)})
		}
	}
	set(root.Content[g+1], "forks", fm)
	if dropRanges {
		for _, k := range []string{"validators", "unassigned"} {
			if i := find(root, k); i >= 0 {
				root.Content = append(root.Content[:i], root.Content[i+2:]...)
			}
		}
	}
	var buf bytes.Buffer
	enc := yaml.NewEncoder(&buf)
	enc.SetIndent(2)
	if err := enc.Encode(&doc); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

func formatForks(forks map[string]int) string {
	var out []string
	for _, f := range genesis.Forks {
		if e, ok := forks[f.Name]; ok {
			out = append(out, fmt.Sprintf("%s:%d", f.Name, e))
		}
	}
	return strings.Join(out, ", ")
}

func parseForks(s string) (map[string]int, error) {
	known := map[string]bool{}
	for _, f := range genesis.Forks {
		known[f.Name] = true
	}
	out := map[string]int{}
	for _, part := range strings.Split(s, ",") {
		k, v, ok := strings.Cut(strings.TrimSpace(part), ":")
		e, err := strconv.Atoi(strings.TrimSpace(v))
		if !ok || err != nil || e < 0 || !known[strings.TrimSpace(k)] {
			return nil, fmt.Errorf("%q is not fork:epoch for a known fork", strings.TrimSpace(part))
		}
		out[strings.TrimSpace(k)] = e
	}
	return out, nil
}

// networkKey sorts networks by family and name, numbers numerically, so
// devnet-10 comes after devnet-9.
func networkKey(path string) (string, int) {
	dir := filepath.Dir(path)
	short := filepath.Base(dir)
	i := strings.LastIndexFunc(short, func(r rune) bool { return r < '0' || r > '9' })
	num, _ := strconv.Atoi(short[i+1:])
	return filepath.Join(filepath.Dir(dir), short[:i+1]), num
}

// nextDevnet is devnet-<n> one past the family's highest.
func nextDevnet(family string) string {
	next := 0
	dirs, _ := filepath.Glob(filepath.Join("networks", family, "devnet-*", "network.yaml"))
	for _, d := range dirs {
		if _, num := networkKey(d); num+1 > next {
			next = num + 1
		}
	}
	return fmt.Sprintf("devnet-%d", next)
}

// copyOverrides copies the network's own ansible/ overrides and its
// kubernetes/<tool>.yaml value overrides; rendered charts are not copied.
func copyOverrides(srcDir, destDir string) error {
	copyFile := func(src, dest string) error {
		b, err := os.ReadFile(src)
		if err != nil {
			return err
		}
		if err := os.MkdirAll(filepath.Dir(dest), 0o755); err != nil {
			return err
		}
		return os.WriteFile(dest, b, 0o644)
	}
	ansible := filepath.Join(srcDir, "ansible")
	if exists(ansible) {
		err := filepath.WalkDir(ansible, func(p string, e fs.DirEntry, err error) error {
			if err != nil || e.IsDir() {
				return err
			}
			rel, _ := filepath.Rel(srcDir, p)
			return copyFile(p, filepath.Join(destDir, rel))
		})
		if err != nil {
			return err
		}
	}
	kube, _ := filepath.Glob(filepath.Join(srcDir, "kubernetes", "*.yaml"))
	for _, k := range kube {
		if err := copyFile(k, filepath.Join(destDir, "kubernetes", filepath.Base(k))); err != nil {
			return err
		}
	}
	return nil
}
