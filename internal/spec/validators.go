package spec

import (
	"fmt"
	"sort"
	"strconv"
	"strings"
)

// Range is a half-open range of validator indices, [Start, End), written
// "start-end" in network.yaml: 100-200 is validators 100 to 199.
type Range struct{ Start, End int }

func (r Range) String() string { return fmt.Sprintf("%d-%d", r.Start, r.End) }

// Len is the number of validators in r.
func (r Range) Len() int { return r.End - r.Start }

// ParseRange parses "start-end".
func ParseRange(s string) (Range, error) {
	a, b, ok := strings.Cut(strings.TrimSpace(s), "-")
	start, err1 := strconv.Atoi(a)
	end, err2 := strconv.Atoi(b)
	if !ok || err1 != nil || err2 != nil || start < 0 || end <= start {
		return Range{}, fmt.Errorf("%q is not a range start-end with start < end", s)
	}
	return Range{start, end}, nil
}

// Ranges joins rs as the validator_keys .keyrange marker writes them.
func Ranges(rs []Range) string {
	parts := make([]string, len(rs))
	for i, r := range rs {
		parts[i] = r.String()
	}
	return strings.Join(parts, ",")
}

// Count is the number of validators in rs.
func Count(rs []Range) int {
	n := 0
	for _, r := range rs {
		n += r.Len()
	}
	return n
}

// Unassigned is a range of genesis validators no node of ours runs: offline
// to simulate missing validators, or external, run by someone else.
type Unassigned struct {
	Range  string `yaml:"range"`
	Reason string `yaml:"reason"`
	Holder string `yaml:"holder"`
	Note   string `yaml:"note"`
}

// FleetNode is one node the fleet expands to, in order.
type FleetNode struct {
	Name  string
	Entry FleetEntry
}

// FleetNodes names every fleet node. Several entries may share a client
// pair; their nodes number on from where the previous entry stopped, like
// Terraform's start_index.
func (n *Network) FleetNodes() []FleetNode {
	next := map[string]int{}
	var out []FleetNode
	for _, f := range n.Fleet {
		for i := 0; i < f.Count; i++ {
			next[f.Group()]++
			out = append(out, FleetNode{Name: fmt.Sprintf("%s-%d", f.Group(), next[f.Group()]), Entry: f})
		}
	}
	return out
}

// NodeRanges are the validator ranges node runs, sorted, as checked by Load.
func (n *Network) NodeRanges(node string) []Range {
	var out []Range
	for _, s := range n.Validators[node] {
		if r, err := ParseRange(s); err == nil {
			out = append(out, r)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Start < out[j].Start })
	return out
}

// checkValidators checks that every genesis validator is on exactly one
// node or in one unassigned entry. Two nodes holding one key double sign, so
// an overlap fails unless allow_duplicate_validators says it's on purpose.
func (n *Network) checkValidators(add func(string, ...any)) {
	nodes := map[string]bool{}
	builders := map[string]bool{}
	for _, fn := range n.FleetNodes() {
		nodes[fn.Name] = true
		builders[fn.Name] = fn.Entry.Builder
	}
	var all []owned
	total := n.Genesis.Validators
	use := func(where, s string, ours bool) {
		r, err := ParseRange(s)
		if err != nil {
			add("%s: %v", where, err)
			return
		}
		if r.End > total {
			add("%s: %s is past genesis.validators (%d)", where, r, total)
			return
		}
		all = append(all, owned{r, where, ours})
	}
	names := make([]string, 0, len(n.Validators))
	for name := range n.Validators {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		if !nodes[name] {
			add("validators.%s: no such node in the fleet", name)
			continue
		}
		if builders[name] {
			add("validators.%s: builder nodes hold no validators", name)
			continue
		}
		for _, s := range n.Validators[name] {
			use("validators."+name, s, true)
		}
	}
	for i, u := range n.Unassigned {
		where := fmt.Sprintf("unassigned[%d] (%s", i, u.Reason)
		if u.Holder != "" {
			where += ", " + u.Holder
		}
		use(where+")", u.Range, false)
	}
	sort.SliceStable(all, func(i, j int) bool { return all[i].r.Start < all[j].r.Start })

	covered := 0
	var last owned
	for _, o := range all {
		if o.r.Start > covered {
			add("validators %d-%d are on no node and not in unassigned", covered, o.r.Start)
		}
		if o.r.Start < covered {
			dup := Range{o.r.Start, min(o.r.End, covered)}
			switch {
			// An external holder may still run its keys, so they never go
			// back to a node of ours while marked external.
			case (o.ours && !last.ours && strings.Contains(last.owner, "external")) || (last.ours && !o.ours && strings.Contains(o.owner, "external")):
				if !n.AllowDuplicateValidators {
					add("validators %s are external in %s and also on %s; mark them offline until the holder has stopped them", dup, ownerOf(last, o, false), ownerOf(last, o, true))
				}
			case !n.AllowDuplicateValidators:
				add("validators %s are in both %s and %s", dup, last.owner, o.owner)
			}
		}
		if o.r.End > covered {
			covered, last = o.r.End, o
		}
	}
	if covered < total {
		add("validators %d-%d are on no node and not in unassigned", covered, total)
	}
}

// owned is a range and who holds it, a node of ours or an unassigned entry.
type owned struct {
	r     Range
	owner string
	ours  bool
}

func ownerOf(a, b owned, ours bool) string {
	if a.ours == ours {
		return a.owner
	}
	return b.owner
}
