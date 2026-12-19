package main

import (
	"bytes"
	"fmt"
	"io"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strings"

	devnets "github.com/ethpandaops/ethereum-devnets"
	"github.com/ethpandaops/ethereum-devnets/internal/render"
	"github.com/ethpandaops/ethereum-devnets/internal/spec"
	"gopkg.in/yaml.v3"
)

// sharedPrefixes are the paths whose changes reach every network's nodes or
// tooling on the next merge.
var sharedPrefixes = []string{"ansible/", "defaults/", "cmd/devnet-applier/"}

// netDiff is what merging a change does to one network: lines to read, and
// problems that should stop the merge.
type netDiff struct {
	lines, problems []string
}

func (nd *netDiff) line(format string, a ...any) {
	nd.lines = append(nd.lines, fmt.Sprintf(format, a...))
}
func (nd *netDiff) problem(format string, a ...any) {
	nd.problems = append(nd.problems, fmt.Sprintf(format, a...))
}

// runDiff prints, as Markdown, what the working tree changes in every network
// since its merge base with base, and fails when a change would break a
// network: genesis changed after launch, validators moved between nodes in
// one push, or infrastructure not applied.
func runDiff(base string, d *spec.Defaults, w io.Writer) error {
	mb, err := gitOut("merge-base", base, "HEAD")
	if err != nil {
		return err
	}
	mb = strings.TrimSpace(mb)
	out, err := gitOut("diff", "--name-only", mb, "--")
	if err != nil {
		return err
	}
	changed := strings.Fields(out)

	bd, err := spec.ParseDefaults(gitShowOr(mb, "defaults/images.yaml", devnets.DefaultImages), gitShowOr(mb, "defaults/clouds.yaml", devnets.DefaultClouds))
	if err != nil {
		return fmt.Errorf("%s: %w", mb[:7], err)
	}

	// Every network directory a changed file is in, plus every live
	// network when a shared file changed.
	dirs := map[string][]string{}
	var shared []string
	for _, f := range changed {
		parts := strings.Split(f, "/")
		switch {
		case len(parts) > 3 && (parts[0] == "networks" || parts[0] == "networks-archive"):
			dir := filepath.Join("networks", parts[1], parts[2])
			dirs[dir] = append(dirs[dir], strings.Join(parts[3:], "/"))
		case slices.ContainsFunc(sharedPrefixes, func(p string) bool { return strings.HasPrefix(f, p) }):
			shared = append(shared, f)
		}
	}
	if len(shared) > 0 {
		live, _ := filepath.Glob(filepath.Join("networks", "*", "*", "network.yaml"))
		for _, p := range live {
			if _, ok := dirs[filepath.Dir(p)]; !ok {
				dirs[filepath.Dir(p)] = nil
			}
		}
	}

	fmt.Fprintf(w, "Compared with `%s` (%s).\n\n", base, mb[:7])
	if len(shared) > 0 {
		fmt.Fprintf(w, "Shared files changed, which reach every network on merge: %s\n\n", summarizePaths(shared))
	}
	problems, shown := 0, 0
	for _, dir := range slices.Sorted(maps.Keys(dirs)) {
		name := filepath.Base(filepath.Dir(dir)) + "-" + filepath.Base(dir)
		nd := diffDir(dir, mb, dirs[dir], bd, d)
		if len(nd.lines)+len(nd.problems) == 0 {
			continue
		}
		fmt.Fprintf(w, "### %s\n\n", name)
		for _, p := range nd.problems {
			fmt.Fprintf(w, "- **Problem:** %s\n", p)
		}
		for _, l := range nd.lines {
			fmt.Fprintf(w, "- %s\n", l)
		}
		fmt.Fprintln(w)
		problems += len(nd.problems)
		shown++
	}
	if shown == 0 && len(shared) == 0 {
		fmt.Fprintln(w, "No network changes.")
	}
	if problems > 0 {
		return fmt.Errorf("%d problem(s); see above", problems)
	}
	return nil
}

// diffDir compares one network directory at the merge base with the working
// tree.
func diffDir(dir, mb string, files []string, bd, d *spec.Defaults) netDiff {
	path := filepath.Join(dir, "network.yaml")
	var base, head *spec.Network
	var nd netDiff
	if raw, err := gitShow(mb, path); err == nil {
		if base, err = spec.Parse(path, raw); err != nil {
			nd.line("Can't read the base network.yaml, so nothing is compared: %v", err)
			return nd
		}
	}
	if raw, err := os.ReadFile(path); err == nil {
		if head, err = spec.Load(path, raw, d); err != nil {
			nd.problem("%v", err)
			return nd
		}
	}
	archived := filepath.Join("networks-archive", strings.TrimPrefix(dir, "networks/"))
	switch {
	case base == nil && head == nil:
		return nd
	case head == nil && exists(filepath.Join(archived, "network.yaml")):
		nd.line("Taken down and archived to `%s`.", archived)
		return nd
	case head == nil:
		nd.line("Removed without `devnetctl down`; check its servers are gone.")
		return nd
	}

	launched := base != nil && gitShowExists(mb, filepath.Join(dir, "config", "network-config"))
	nd = diffNetwork(base, head, bd, d, launched)
	if launched && slices.ContainsFunc(files, func(f string) bool { return strings.HasPrefix(f, "config/network-config/") }) {
		if changes, ok := retentionOnly(dir, mb, files); ok {
			nd.line("Network config: %s. Beacon containers carry its hash, so the deploy recreates them to read it.", strings.Join(changes, ", "))
		} else {
			nd.problem("Regenerates genesis after launch, which forks the network off its own nodes.")
		}
	}

	// Infrastructure must be applied before merge, or the deploy ships an
	// inventory without the new hosts.
	in, err := render.LoadInfra(filepath.Join(dir, "config", "infra.json"))
	switch {
	case os.IsNotExist(err):
		nd.problem("No `config/infra.json`: run `devnetctl up -network %s` and commit before merging.", head.Name)
	case err != nil:
		nd.problem("%v", err)
	default:
		hosts := render.Hosts(head, d)
		var missing, extra []string
		names := map[string]bool{}
		for _, h := range hosts {
			names[h.Name] = true
			if _, ok := in.Hosts[h.Name]; !ok {
				missing = append(missing, h.Name)
			}
		}
		for name := range in.Hosts {
			if !names[name] {
				extra = append(extra, name)
			}
		}
		if len(missing)+len(extra) > 0 {
			slices.Sort(extra)
			var why []string
			if len(missing) > 0 {
				why = append(why, "no server yet for "+strings.Join(missing, ", "))
			}
			if len(extra) > 0 {
				why = append(why, "servers still running for removed "+strings.Join(extra, ", "))
			}
			nd.problem("Infrastructure isn't applied (%s): run `devnetctl up -network %s` and commit before merging.",
				strings.Join(why, "; "), head.Name)
		}
	}

	var other, rendered []string
	for _, f := range files {
		switch {
		case f == "network.yaml":
		case strings.HasPrefix(f, "config/") || (strings.HasPrefix(f, "kubernetes/") && strings.Count(f, "/") > 1):
			rendered = append(rendered, "`"+f+"`")
		default:
			other = append(other, "`"+f+"`")
		}
	}
	if len(other) > 0 {
		nd.line("Other files: %s", strings.Join(other, ", "))
	}
	// Rendered files that change on their own, such as inventory.yaml when
	// someone's SSH keys change, still change what the nodes get.
	if len(nd.lines)+len(nd.problems) == 0 && len(rendered) > 0 {
		nd.line("Only rendered files changed, such as SSH key lists: %s", strings.Join(rendered, ", "))
	}
	return nd
}

// diffNetwork compares two versions of a network's spec. base is nil for a
// new network; bd and d are the defaults each was written against. launched
// says genesis already exists, so changing it breaks the network.
func diffNetwork(base, head *spec.Network, bd, d *spec.Defaults, launched bool) netDiff {
	var nd netDiff
	if base == nil {
		hosts := render.Hosts(head, d)
		nd.line("New network: %d hosts, %d validators.", len(hosts), head.Genesis.Validators)
		base = &spec.Network{}
	}
	if launched && !reflect.DeepEqual(base.Genesis, head.Genesis) {
		nd.problem("Changes `genesis:` after launch; genesis is generated once and the nodes keep the old one.")
	}

	// Servers: what OpenTofu creates, destroys and replaces.
	bh, hh := hostMap(render.Hosts(base, bd)), hostMap(render.Hosts(head, d))
	var added, removed, replaced []string
	for _, name := range slices.Sorted(maps.Keys(hh)) {
		h := hh[name]
		b, ok := bh[name]
		switch {
		case !ok:
			added = append(added, fmt.Sprintf("%s (%s %s %s)", name, h.Cloud, h.Region, orDefault(h.Size)))
		case b.Cloud != h.Cloud || b.Region != h.Region || b.Size != h.Size || b.Arch != h.Arch:
			replaced = append(replaced, fmt.Sprintf("%s (%s %s %s %s → %s %s %s %s)", name,
				b.Cloud, b.Region, orDefault(b.Size), b.Arch, h.Cloud, h.Region, orDefault(h.Size), h.Arch))
		}
	}
	for _, name := range slices.Sorted(maps.Keys(bh)) {
		if _, ok := hh[name]; !ok {
			removed = append(removed, name)
		}
	}
	if len(added) > 0 && len(bh) > 0 {
		nd.line("Adds %d: %s", len(added), strings.Join(added, ", "))
	}
	if len(removed) > 0 {
		nd.line("Removes %d: %s", len(removed), strings.Join(removed, ", "))
	}
	if len(replaced) > 0 {
		nd.line("**Replaces** %d, losing their disks: %s", len(replaced), strings.Join(replaced, ", "))
	}

	// Validators: a range that leaves one node and lands on another in the
	// same push can run on both at once, which slashes.
	if len(bh) > 0 {
		var changes []string
		for _, name := range slices.Sorted(maps.Keys(hh)) {
			if b, ok := bh[name]; ok && b.Keyrange != hh[name].Keyrange {
				changes = append(changes, fmt.Sprintf("%s %s → %s", name, orNone1(b.Keyrange), orNone1(hh[name].Keyrange)))
			}
		}
		if len(changes) > 0 {
			nd.line("Validators: %s", strings.Join(changes, "; "))
		}
		for _, m := range directMoves(bh, hh) {
			nd.problem("Moves validators %s from %s to %s in one merge, so both may sign at once; take them off %s into `unassigned` first (docs/operating.md, Move validators).", m.r, m.from, m.to, m.from)
		}
	}

	// Images, as the nodes see them after defaults and overrides merge.
	bi, hi := effectiveImages(base, bd), effectiveImages(head, d)
	var images []string
	for _, k := range slices.Sorted(maps.Keys(hi)) {
		if bi[k] != hi[k] && bi[k] != "" {
			images = append(images, fmt.Sprintf("%s `%s` → `%s`", k, bi[k], hi[k]))
		}
	}
	if len(images) > 0 && len(bh) > 0 {
		nd.line("Images: %s", strings.Join(images, "; "))
	}

	if len(bh) > 0 {
		var tools []string
		for _, t := range head.Tooling {
			if !slices.Contains(base.Tooling, t) {
				tools = append(tools, "adds "+t)
			}
		}
		for _, t := range base.Tooling {
			if !slices.Contains(head.Tooling, t) {
				tools = append(tools, "removes "+t)
			}
		}
		if len(tools) > 0 {
			nd.line("Tooling: %s", strings.Join(tools, ", "))
		}
		var ship []string
		for _, s := range []struct {
			what       string
			before, on bool
		}{
			{"metrics", base.Shipping.MetricsOn(), head.Shipping.MetricsOn()},
			{"logs", base.Shipping.LogsOn(), head.Shipping.LogsOn()},
			{"xatu", base.Shipping.XatuOn(), head.Shipping.XatuOn()},
		} {
			if s.before != s.on {
				ship = append(ship, fmt.Sprintf("%s %s", s.what, map[bool]string{true: "on", false: "off"}[s.on]))
			}
		}
		if len(ship) > 0 {
			nd.line("Shipping: turns %s", strings.Join(ship, ", "))
		}
	}
	return nd
}

type move struct{ r, from, to string }

// directMoves lists validator ranges held by one node before and another
// after.
func directMoves(base, head map[string]render.Host) []move {
	owners := func(hosts map[string]render.Host) map[int]string {
		m := map[int]string{}
		for name, h := range hosts {
			for _, r := range h.Validators {
				for v := r.Start; v < r.End; v++ {
					m[v] = name
				}
			}
		}
		return m
	}
	bo, ho := owners(base), owners(head)
	var vs []int
	for v, from := range bo {
		if to, ok := ho[v]; ok && to != from {
			vs = append(vs, v)
		}
	}
	slices.Sort(vs)
	var out []move
	for i := 0; i < len(vs); {
		j := i + 1
		for j < len(vs) && vs[j] == vs[j-1]+1 && bo[vs[j]] == bo[vs[i]] && ho[vs[j]] == ho[vs[i]] {
			j++
		}
		out = append(out, move{spec.Range{Start: vs[i], End: vs[j-1] + 1}.String(), bo[vs[i]], ho[vs[i]]})
		i = j
	}
	return out
}

func effectiveImages(n *spec.Network, d *spec.Defaults) map[string]string {
	vars := render.NetworkVars(n, d)
	out := map[string]string{}
	for _, k := range []string{"default_ethereum_client_images", "default_tooling_images"} {
		maps.Copy(out, vars[k].(map[string]string))
	}
	return out
}

func hostMap(hosts []render.Host) map[string]render.Host {
	m := map[string]render.Host{}
	for _, h := range hosts {
		m[h.Name] = h
	}
	return m
}

// summarizePaths names changed files by their first two path segments.
func summarizePaths(files []string) string {
	seen := map[string]bool{}
	var out []string
	for _, f := range files {
		parts := strings.SplitN(f, "/", 3)
		p := f
		if len(parts) == 3 {
			p = parts[0] + "/" + parts[1] + "/"
		}
		if !seen[p] {
			seen[p] = true
			out = append(out, "`"+p+"`")
		}
	}
	return strings.Join(out, ", ")
}

func orNone1(s string) string {
	if s == "" {
		return "none"
	}
	return s
}

func orDefault(size string) string {
	if size == "" {
		return "default size"
	}
	return size
}

func gitOut(args ...string) (string, error) {
	var out, stderr bytes.Buffer
	cmd := exec.Command("git", args...)
	cmd.Stdout, cmd.Stderr = &out, &stderr
	if err := cmd.Run(); err != nil {
		return "", fmt.Errorf("git %s: %w: %s", strings.Join(args, " "), err, strings.TrimSpace(stderr.String()))
	}
	return out.String(), nil
}

func gitShow(rev, path string) ([]byte, error) {
	out, err := gitOut("show", rev+":"+filepath.ToSlash(path))
	return []byte(out), err
}

func gitShowOr(rev, path string, fallback []byte) []byte {
	if raw, err := gitShow(rev, path); err == nil {
		return raw
	}
	return fallback
}

// retentionKeys are network config values clients read only to decide how
// long to keep blobs and data columns. They are in neither the genesis state
// nor the fork digest, so a launched network may change them.
var retentionKeys = []string{"MIN_EPOCHS_FOR_BLOB_SIDECARS_REQUESTS", "MIN_EPOCHS_FOR_DATA_COLUMN_SIDECARS_REQUESTS"}

// retentionOnly reports whether the network config changes in files, which
// are relative to dir, touch nothing but retentionKeys in config.yaml, and
// lists what changed.
func retentionOnly(dir, mb string, files []string) (changes []string, ok bool) {
	const cfg = "config/network-config/config.yaml"
	for _, f := range files {
		if strings.HasPrefix(f, "config/network-config/") && f != cfg {
			return nil, false
		}
	}
	old, err := gitShow(mb, filepath.Join(dir, cfg))
	if err != nil {
		return nil, false
	}
	cur, err := os.ReadFile(filepath.Join(dir, cfg))
	if err != nil {
		return nil, false
	}
	var a, b map[string]any
	if yaml.Unmarshal(old, &a) != nil || yaml.Unmarshal(cur, &b) != nil {
		return nil, false
	}
	for _, k := range retentionKeys {
		if !reflect.DeepEqual(a[k], b[k]) {
			changes = append(changes, fmt.Sprintf("`%s` %v → %v", k, a[k], b[k]))
		}
		delete(a, k)
		delete(b, k)
	}
	return changes, len(changes) > 0 && reflect.DeepEqual(a, b)
}

func gitShowExists(rev, path string) bool {
	return exec.Command("git", "cat-file", "-e", rev+":"+filepath.ToSlash(path)).Run() == nil
}
