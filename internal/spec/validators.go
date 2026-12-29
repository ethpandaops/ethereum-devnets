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

// NodeRanges are the validator ranges node runs, sorted, as checked by Load.
func (n *Network) NodeRanges(node string) []Range {
	var out []Range
	for _, s := range n.Nodes[node].Validators {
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
	for _, nn := range n.NodeList() {
		if nn.Builder && len(nn.Validators) > 0 {
			add("nodes.%s: builder nodes hold no validators", nn.Name)
			continue
		}
		for _, s := range nn.Validators {
			use("nodes."+nn.Name, s, true)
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

// CredentialRange is a range of genesis validators whose withdrawal
// credentials start with Prefix, 0x00 or 0x01.
type CredentialRange struct {
	Range
	Prefix string
}

// CredentialRanges are genesis.credentials_0x00 and credentials_0x01, sorted,
// as checked by Load.
func (n *Network) CredentialRanges() []CredentialRange {
	return n.credentialRanges(func(string, ...any) {})
}

func (n *Network) credentialRanges(add func(string, ...any)) []CredentialRange {
	var out []CredentialRange
	parse := func(prefix string, ranges []string) {
		for _, s := range ranges {
			r, err := ParseRange(s)
			if err != nil {
				add("genesis.credentials_%s: %v", prefix, err)
				continue
			}
			out = append(out, CredentialRange{r, prefix})
		}
	}
	parse("0x00", n.Genesis.Credentials0x00)
	parse("0x01", n.Genesis.Credentials0x01)
	sort.Slice(out, func(i, j int) bool { return out[i].Start < out[j].Start })
	return out
}

// checkCredentials checks that the credential ranges are separate ranges of
// genesis validators. Balance tiers go past the 32 ETH that a 0x00 or 0x01
// validator can use.
func (n *Network) checkCredentials(add func(string, ...any)) {
	ranges := n.credentialRanges(add)
	if len(ranges) > 0 && n.Genesis.BalanceTiers != "" {
		add("genesis.credentials_0x00 and credentials_0x01 can't be combined with genesis.balance_tiers")
	}
	covered := 0
	for _, r := range ranges {
		if r.Start < covered {
			add("genesis.credentials_%s: %s overlaps another range", r.Prefix, r)
		}
		if r.End > n.Genesis.Validators {
			add("genesis.credentials_%s: %s is past genesis.validators (%d)", r.Prefix, r, n.Genesis.Validators)
		}
		covered = max(covered, r.End)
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
