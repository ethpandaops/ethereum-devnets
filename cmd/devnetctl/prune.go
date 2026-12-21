package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"maps"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/ethpandaops/ethereum-devnets/internal/bundle"
	"github.com/ethpandaops/ethereum-devnets/internal/s3"
)

// pruneOpts are prune's flags.
type pruneOpts struct {
	// keep is how many of the newest complete revisions stay, besides the
	// ones the pointer names, applied lists and any newer than the pointer.
	keep    int
	applied map[string]bool
	// grace is how long an archived network's prefix stays after the
	// commit that archived it.
	grace  time.Duration
	dryRun bool
}

// fileMinAge protects validators files and applier builds a deploy has just
// uploaded: they belong to a revision whose manifest isn't there yet.
const fileMinAge = time.Hour

// runPrune deletes from the network's prefix the revisions no node needs
// and the validators files and applier builds no kept revision lists. It
// keeps the o.keep newest revisions that have a manifest, every revision the
// pointer names, every revision in o.applied, and every revision newer than
// the pointer's, which a deploy may be uploading. It never touches the
// pointer, keys/ or anything else under the prefix.
//
// It reads the pointer and manifests without checking their signatures:
// what they list only adds to what stays.
func runPrune(ctx context.Context, c *s3.Client, network string, o pruneOpts, now time.Time) error {
	raw, err := c.Get(ctx, bundle.PointerKey(network), 1<<20)
	if errors.Is(err, s3.ErrNotFound) {
		fmt.Printf("%s: no pointer, nothing to prune\n", network)
		return nil
	}
	if err != nil {
		return err
	}
	var p bundle.Pointer
	if err := unsealUnverified(raw, &p); err != nil || p.Network != network || p.Revision == "" {
		return fmt.Errorf("%s: the pointer doesn't name a revision of %s; pruning nothing", bundle.PointerKey(network), network)
	}

	revPrefix := network + "/revisions/"
	objs, err := c.List(ctx, revPrefix)
	if err != nil {
		return err
	}
	byRev := map[string][]string{}
	for _, obj := range objs {
		if rev, _, ok := strings.Cut(strings.TrimPrefix(obj.Key, revPrefix), "/"); ok && rev != "" {
			byRev[rev] = append(byRev[rev], obj.Key)
		}
	}
	revs := slices.Sorted(maps.Keys(byRev))
	pointed := append(slices.Collect(maps.Values(p.Nodes)), p.Revision)
	keep := map[string]bool{}
	for _, r := range pointed {
		keep[r] = true
	}
	for r := range o.applied {
		keep[r] = true
	}
	// Revision names start with their UTC time, so they sort by age.
	complete := 0
	for _, r := range slices.Backward(revs) {
		if r > p.Revision {
			keep[r] = true
		} else if complete < o.keep && slices.Contains(byRev[r], bundle.ManifestKey(network, r)) {
			keep[r] = true
			complete++
		}
	}

	// Every file a kept revision's manifest lists stays, wherever it is.
	// A kept revision without a readable manifest, such as one a deploy is
	// still uploading, could list any validators file or applier build, so
	// then none of those go.
	refs := map[string]bool{}
	filesSafe := true
	for r := range keep {
		if len(byRev[r]) == 0 && !slices.Contains(pointed, r) {
			continue // applied on a node, but no longer in the bucket
		}
		files, err := manifestFiles(ctx, c, network, r)
		if err != nil {
			fmt.Printf("%s: keeping every validators file and applier build: revision %s: %v\n", network, r, err)
			filesSafe = false
			continue
		}
		for _, k := range files {
			refs[k] = true
		}
	}

	// Manifests go first, so a prune cut short leaves revisions without
	// one, which the next prune removes as incomplete.
	var manifests, del, dropped []string
	for _, r := range revs {
		if keep[r] {
			continue
		}
		n := len(manifests) + len(del)
		for _, k := range byRev[r] {
			switch {
			case refs[k]:
			case k == bundle.ManifestKey(network, r):
				manifests = append(manifests, k)
			default:
				del = append(del, k)
			}
		}
		if len(manifests)+len(del) > n {
			dropped = append(dropped, r)
		}
	}
	counts := map[string]int{}
	if filesSafe {
		for _, kind := range []string{"validators", "applier"} {
			objs, err := c.List(ctx, network+"/"+kind+"/")
			if err != nil {
				return err
			}
			for _, obj := range objs {
				if !refs[obj.Key] && now.Sub(obj.LastModified) >= fileMinAge {
					del = append(del, obj.Key)
					counts[kind]++
				}
			}
		}
	}
	del = append(manifests, del...)

	verb := "removed"
	if o.dryRun {
		verb = "would remove"
	} else if err := c.Delete(ctx, del); err != nil {
		return err
	}
	fmt.Printf("%s: %s %d revisions, %d validators files, %d applier builds (%d objects); kept revisions %s\n",
		network, verb, len(dropped), counts["validators"], counts["applier"], len(del), strings.Join(slices.DeleteFunc(slices.Clone(revs), func(r string) bool { return !keep[r] }), ", "))
	if len(dropped) > 0 {
		fmt.Printf("%s: %s revisions %s to %s\n", network, verb, dropped[0], dropped[len(dropped)-1])
	}
	return checkPublished(ctx, c, network)
}

// manifestFiles returns the bucket keys revision rev's manifest lists, the
// manifest itself included.
func manifestFiles(ctx context.Context, c *s3.Client, network, rev string) ([]string, error) {
	key := bundle.ManifestKey(network, rev)
	raw, err := c.Get(ctx, key, 64<<20)
	if err != nil {
		return nil, err
	}
	var m bundle.Manifest
	if err := unsealUnverified(raw, &m); err != nil || m.Network != network || m.Revision != rev {
		return nil, fmt.Errorf("%s: not a manifest of %s revision %s", key, network, rev)
	}
	keys := []string{key, m.Playbook.Key, m.Config.Key}
	for _, group := range []map[string]bundle.File{m.Nodes, m.Validators, m.Applier} {
		for _, f := range group {
			keys = append(keys, f.Key)
		}
	}
	return keys, nil
}

// checkPublished fails unless the bucket holds every file the network's
// current pointer reaches. A deploy that ran during the prune and reused or
// rewrote a file the prune had just found unused could leave one missing.
// Prune runs it after deleting and sync push after publishing the pointer,
// so whichever of the two finishes last fails; deploying the network again
// uploads the file.
func checkPublished(ctx context.Context, c *s3.Client, network string) error {
	raw, err := c.Get(ctx, bundle.PointerKey(network), 1<<20)
	if err != nil {
		return err
	}
	var p bundle.Pointer
	if err := unsealUnverified(raw, &p); err != nil {
		return fmt.Errorf("%s: %w", bundle.PointerKey(network), err)
	}
	pointed := append(slices.Collect(maps.Values(p.Nodes)), p.Revision)
	have := map[string]bool{}
	prefixes := []string{network + "/validators/", network + "/applier/"}
	for _, r := range pointed {
		prefixes = append(prefixes, bundle.Prefix(network, r))
	}
	for _, prefix := range prefixes {
		objs, err := c.List(ctx, prefix)
		if err != nil {
			return err
		}
		for _, obj := range objs {
			have[obj.Key] = true
		}
	}
	for _, r := range pointed {
		files, err := manifestFiles(ctx, c, network, r)
		if err != nil {
			return fmt.Errorf("%s: the pointer names revision %s: %w", network, r, err)
		}
		for _, k := range files {
			if !have[k] {
				return fmt.Errorf("%s: revision %s lists %s, which the bucket lacks; deploy %s again", network, r, k, network)
			}
		}
	}
	return nil
}

// bucketName matches what a network's prefix can be named, and nothing
// with a slash, so a prefix never reaches past one network.
var bucketName = regexp.MustCompile(`^[a-z0-9]+(-[a-z0-9]+)+$`)

// runPruneArchived deletes the whole prefix of every network under
// networks-archive/ whose archiving commit is older than o.grace, unless a
// live network of the same name exists. It reads commit times with git, so
// it needs the repository's history.
func runPruneArchived(ctx context.Context, c *s3.Client, o pruneOpts, now time.Time) error {
	dirs, err := filepath.Glob(filepath.Join(archiveDir, "*", "*"))
	if err != nil {
		return err
	}
	for _, dir := range dirs {
		name := filepath.Base(filepath.Dir(dir)) + "-" + filepath.Base(dir)
		if !bucketName.MatchString(name) {
			continue
		}
		if exists(filepath.Join("networks", filepath.Base(filepath.Dir(dir)), filepath.Base(dir), "network.yaml")) {
			fmt.Printf("%s: archived, but a live network has its name; keeping its prefix\n", name)
			continue
		}
		out, err := exec.Command("git", "log", "-1", "--format=%ct", "--", dir).Output()
		sec, perr := strconv.ParseInt(strings.TrimSpace(string(out)), 10, 64)
		if err != nil || perr != nil {
			fmt.Printf("%s: no commit archived it in git history; keeping its prefix\n", name)
			continue
		}
		if until := time.Unix(sec, 0).Add(o.grace); now.Before(until) {
			fmt.Printf("%s: archived, prefix stays until %s\n", name, until.UTC().Format("2006-01-02"))
			continue
		}
		objs, err := c.List(ctx, name+"/")
		if err != nil {
			return err
		}
		if len(objs) == 0 {
			continue
		}
		keys := make([]string, len(objs))
		for i, obj := range objs {
			keys[i] = obj.Key
		}
		verb := "removed"
		if o.dryRun {
			verb = "would remove"
		} else if err := c.Delete(ctx, keys); err != nil {
			return err
		}
		fmt.Printf("%s: archived; %s its prefix, %d objects\n", name, verb, len(keys))
	}
	return nil
}

// pruneMain parses prune's arguments and runs it.
func pruneMain(args []string) error {
	fs := flag.NewFlagSet("prune", flag.ExitOnError)
	setUsage(fs, "prune")
	var networks networkList
	fs.Var(&networks, "network", "network name (such as pilot-devnet-1), directory or network.yaml")
	o := pruneOpts{applied: map[string]bool{}}
	fs.IntVar(&o.keep, "keep", 5, "newest revisions to keep")
	fs.Func("applied", "a revision a node reports as applied; repeat or separate with spaces or commas", func(v string) error {
		for _, r := range strings.FieldsFunc(v, func(c rune) bool { return c == ',' || c == ' ' }) {
			o.applied[r] = true
		}
		return nil
	})
	archived := fs.Bool("archived", false, "also delete the prefix of every network archived longer than -grace")
	fs.DurationVar(&o.grace, "grace", 30*24*time.Hour, "how long an archived network's prefix stays")
	fs.BoolVar(&o.dryRun, "dry-run", false, "print what would go, delete nothing")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() > 0 {
		return unexpected(fs.Args())
	}
	if len(networks) == 0 && !*archived {
		return errors.New("name networks with -network, or pass -archived")
	}
	if o.keep < 1 {
		return errors.New("-keep must be at least 1")
	}
	c, err := bucketFromEnv()
	if err != nil {
		return err
	}
	ctx, now := context.Background(), time.Now()
	var errs []error
	for _, arg := range networks {
		path, err := networkPath(arg)
		if err == nil {
			name := filepath.Base(filepath.Dir(filepath.Dir(path))) + "-" + filepath.Base(filepath.Dir(path))
			err = runPrune(ctx, c, name, o, now)
		}
		errs = append(errs, err)
	}
	if *archived {
		errs = append(errs, runPruneArchived(ctx, c, o, now))
	}
	return errors.Join(errs...)
}
