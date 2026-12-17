package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"golang.org/x/term"
	"io"
	"io/fs"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/ethpandaops/ethereum-devnets/internal/render"
	"github.com/ethpandaops/ethereum-devnets/internal/spec"
)

// statusOpts are status's flags.
type statusOpts struct {
	user, identity string
	parallel       int
	json           bool
	watch          bool
	interval       time.Duration
	// all lists every node; by default only nodes that need attention get a
	// row, and failed ones are grouped by the task they failed at.
	all bool
	// nodes limits status to these nodes; state shows only nodes in it.
	nodes []string
	state string
	// wait, when set, makes status poll until every node is idle on
	// revision (default: the newest any node wants), see waitStatus.
	wait     time.Duration
	revision string
	// tty is set when stdout is a terminal, so -watch redraws in place;
	// color when it may also use colors (no NO_COLOR, TERM isn't dumb).
	tty, color bool
}

// setTerminal sets o.tty and o.color for f.
func (o *statusOpts) setTerminal(f *os.File) {
	o.tty = term.IsTerminal(int(f.Fd()))
	o.color = o.tty && os.Getenv("NO_COLOR") == "" && os.Getenv("TERM") != "dumb"
}

// notIdleError is runStatus's error when nodes aren't idle on their
// network's newest revision; the header already says so.
type notIdleError int

func (e notIdleError) Error() string {
	return fmt.Sprintf("%d node(s) not idle on their network's newest revision", int(e))
}

// nodeStatus is one node as status reports it: the applier's status.json,
// or why there is none.
type nodeStatus struct {
	Node string `json:"node"`
	IP   string `json:"ip,omitempty"`
	// State is the applier's phase, or not created (no host in infra.json),
	// unreachable (SSH failed), bootstrapping (no status.json yet) or silent
	// (status.json older than silentAfter: the applier isn't running).
	State     string    `json:"state"`
	StartedAt time.Time `json:"started_at,omitzero"`
	Applied   string    `json:"applied,omitempty"`
	Desired   string    `json:"desired,omitempty"`
	Attempt   int       `json:"attempt,omitempty"`
	Task      string    `json:"task,omitempty"`
	TaskNum   int       `json:"task_number,omitempty"`
	TaskTotal int       `json:"task_total,omitempty"`
	Error     string    `json:"error,omitempty"`
	NextRetry time.Time `json:"next_retry,omitzero"`
	UpdatedAt time.Time `json:"updated_at,omitzero"`
	UptimeSec int64     `json:"uptime_seconds,omitempty"`
}

// silentAfter is how old a status.json may get before its applier counts as
// stopped: it rewrites the file on every poll, every 30 seconds.
const silentAfter = 5 * time.Minute

// statusScript prints the node's uptime, then its status.json if it has one.
const statusScript = "cat /proc/uptime; cat /var/lib/devnet/status.json 2>/dev/null || true"

// watchStatus redraws the status every o.interval until interrupted. On a
// terminal it draws over the last frame in place, cut to the window, and
// says when it is reading the nodes; otherwise it prints one frame after
// another.
func watchStatus(paths []string, d *spec.Defaults, o statusOpts, f *os.File) error {
	p := painter(o.color)
	updated := ""
	for first := true; ; first = false {
		if o.tty {
			if first {
				fmt.Fprint(f, "\033[H\033[2J")
			}
			fmt.Fprintf(f, "\033[H%s\033[K", p.paint(dim, strings.TrimPrefix(updated+", refreshing…", ", ")))
		}
		var b bytes.Buffer
		err := runStatus(paths, d, o, &b)
		if err != nil && !errors.As(err, new(notIdleError)) {
			fmt.Fprintln(&b, p.paint(red, err.Error()))
		}
		updated = "updated " + time.Now().Format("15:04:05")
		frame := p.paint(dim, fmt.Sprintf("%s, every %s, Ctrl-C to stop", updated, o.interval)) + "\n\n" + b.String()
		if !o.tty {
			fmt.Fprintln(f, frame)
		} else {
			lines := strings.Split(strings.TrimRight(frame, "\n"), "\n")
			width, height, err := term.GetSize(int(f.Fd()))
			if err == nil && height > 2 && len(lines) > height {
				more := len(lines) - height + 1
				lines = append(lines[:height-1], p.paint(dim, fmt.Sprintf("… %d more lines; -state or -node narrows the list", more)))
			}
			for i, line := range lines {
				if err == nil {
					lines[i] = fitWidth(line, width)
				}
			}
			// Overwrite the last frame line by line and clear what's left of
			// it, so the screen never goes blank between frames.
			fmt.Fprint(f, "\033[H"+strings.Join(lines, "\033[K\n")+"\033[K\033[J")
		}
		time.Sleep(o.interval)
	}
}

// runStatus reports every node each network.yaml expects, read over SSH, so
// it works with metrics and logs shipping off. It fails unless every node is
// idle on its network's newest revision.
func runStatus(paths []string, d *spec.Defaults, o statusOpts, w io.Writer) error {
	var behind int
	var all []map[string]any
	for i, path := range paths {
		n, hosts, in, err := statusHosts(path, d, o)
		if err != nil {
			return err
		}
		nodes := readStatuses(hosts, in, o)
		latest := ""
		for _, s := range nodes {
			if s.Desired > latest {
				latest = s.Desired
			}
		}
		current := 0
		for _, s := range nodes {
			if s.State == "idle" && s.Applied == latest && latest != "" {
				current++
			}
		}
		behind += len(nodes) - current
		subject := revisionSubject(latest)
		if o.json {
			shown := nodes
			if o.state != "" {
				shown = slices.DeleteFunc(slices.Clone(nodes), func(s nodeStatus) bool { return s.State != o.state })
			}
			all = append(all, map[string]any{"network": n.Name, "revision": latest, "revision_subject": subject, "nodes": shown})
			continue
		}
		if i > 0 {
			fmt.Fprintln(w)
		}
		printStatus(w, n.Name, latest, subject, current, nodes, o, time.Now())
	}
	if o.json {
		enc := json.NewEncoder(w)
		enc.SetIndent("", "  ")
		if err := enc.Encode(all); err != nil {
			return err
		}
	}
	if behind > 0 {
		return notIdleError(behind)
	}
	return nil
}

// statusHosts loads the network at path and the hosts status reads: every
// host, or those o.nodes names.
func statusHosts(path string, d *spec.Defaults, o statusOpts) (*spec.Network, []render.Host, *render.Infra, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, nil, nil, err
	}
	n, err := spec.Load(path, raw, d)
	if err != nil {
		return nil, nil, nil, err
	}
	in, err := render.LoadInfra(filepath.Join(filepath.Dir(path), "config", "infra.json"))
	if errors.Is(err, fs.ErrNotExist) {
		in, err = &render.Infra{}, nil
	}
	if err != nil {
		return nil, nil, nil, err
	}
	hosts := render.Hosts(n, d)
	if len(o.nodes) > 0 {
		var picked []render.Host
		for _, name := range o.nodes {
			i := slices.IndexFunc(hosts, func(h render.Host) bool { return h.Name == name })
			if i < 0 {
				return nil, nil, nil, fmt.Errorf("%s: no node %s", n.Name, name)
			}
			picked = append(picked, hosts[i])
		}
		hosts = picked
	}
	return n, hosts, in, nil
}

// failFastAttempts is how many runs in a row a node may fail a revision
// before -wait gives up on it. The applier retries after 1, 2, 4… minutes,
// so one failure is often a flaky mirror; two are rarely.
const failFastAttempts = 2

// waitStatus reads every network's nodes every o.interval until each is idle
// on its target revision or a newer one: o.revision, or else the newest any
// node wants. It returns early when a node has failed the target
// failFastAttempts times in a row, and after o.wait with the nodes that
// never got there, including new nodes that never reported. Either way it
// prints each network's status as status does.
func waitStatus(paths []string, d *spec.Defaults, o statusOpts, w io.Writer) error {
	type network struct {
		n      *spec.Network
		hosts  []render.Host
		in     *render.Infra
		target string
		nodes  []nodeStatus
	}
	var nets []*network
	for _, path := range paths {
		n, hosts, in, err := statusHosts(path, d, o)
		if err != nil {
			return err
		}
		nets = append(nets, &network{n: n, hosts: hosts, in: in, target: o.revision})
	}
	deadline := time.Now().Add(o.wait)
	report := func() {
		for i, nw := range nets {
			if i > 0 {
				fmt.Fprintln(w)
			}
			current := 0
			for _, s := range nw.nodes {
				if reached(s, nw.target) {
					current++
				}
			}
			printStatus(w, nw.n.Name, nw.target, revisionSubject(nw.target), current, nw.nodes, o, time.Now())
		}
	}
	for {
		var pending, failed []string
		for _, nw := range nets {
			nw.nodes = readStatuses(nw.hosts, nw.in, o)
			if o.revision == "" {
				for _, s := range nw.nodes {
					nw.target = max(nw.target, s.Desired)
				}
			}
			for _, s := range nw.nodes {
				switch waitVerdict(s, nw.target) {
				case "failed":
					failed = append(failed, fmt.Sprintf("%s/%s", nw.n.Name, s.Node))
				case "pending":
					pending = append(pending, fmt.Sprintf("%s/%s (%s)", nw.n.Name, s.Node, s.State))
				}
			}
		}
		switch {
		case len(failed) > 0:
			report()
			return fmt.Errorf("failed %d times in a row: %s", failFastAttempts, strings.Join(failed, ", "))
		case len(pending) == 0:
			report()
			return nil
		case !time.Now().Add(o.interval).Before(deadline):
			report()
			n, more := len(pending), ""
			if n > 10 {
				pending, more = pending[:10], fmt.Sprintf(" and %d more", n-10)
			}
			return fmt.Errorf("%d node(s) not on the revision after %s: %s%s", n, o.wait, strings.Join(pending, ", "), more)
		}
		if !o.json {
			fmt.Fprintf(w, "%s: %d node(s) not there yet\n", time.Now().UTC().Format("15:04:05"), len(pending))
		}
		time.Sleep(o.interval)
	}
}

// reached says whether s is idle on target or a newer revision. Revisions
// start with their UTC time, so they sort by age.
func reached(s nodeStatus, target string) bool {
	return target != "" && s.State == "idle" && s.Applied >= target
}

// waitVerdict is done when s reached target, failed when it failed target
// (or a newer revision) failFastAttempts times in a row, and pending
// otherwise: applying, retrying, unreachable, or not created yet.
func waitVerdict(s nodeStatus, target string) string {
	switch {
	case reached(s, target):
		return "done"
	case target != "" && s.State == "failed" && s.Desired >= target && s.Attempt >= failFastAttempts:
		return "failed"
	}
	return "pending"
}

// readStatuses reads every host's status over SSH, o.parallel at a time.
func readStatuses(hosts []render.Host, in *render.Infra, o statusOpts) []nodeStatus {
	out := make([]nodeStatus, len(hosts))
	sem := make(chan struct{}, max(o.parallel, 1))
	var wg sync.WaitGroup
	for i, h := range hosts {
		ih, ok := in.Hosts[h.Name]
		if !ok || ih.IPv4 == "" {
			out[i] = nodeStatus{Node: h.Name, State: "not created"}
			continue
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()
			out[i] = readStatus(h.Name, ih.IPv4, o, time.Now())
		}()
	}
	wg.Wait()
	return out
}

func readStatus(node, ip string, o statusOpts, now time.Time) nodeStatus {
	s := nodeStatus{Node: node, IP: ip}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	// Nodes are recreated on reused IPs, so a pinned host key would refuse
	// them. Nothing secret crosses this connection: it reads a status file.
	args := []string{"-o", "BatchMode=yes", "-o", "ConnectTimeout=10", "-o", "StrictHostKeyChecking=no",
		"-o", "UserKnownHostsFile=/dev/null", "-o", "LogLevel=ERROR"}
	if o.identity != "" {
		args = append(args, "-i", o.identity, "-o", "IdentitiesOnly=yes")
	}
	args = append(args, o.user+"@"+ip, statusScript)
	var stdout, stderr bytes.Buffer
	cmd := exec.CommandContext(ctx, "ssh", args...)
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil {
		s.State = "unreachable"
		s.Error = strings.TrimSpace(firstLine(stderr.String()))
		if s.Error == "" {
			s.Error = err.Error()
		}
		return s
	}
	uptime, rest, _ := strings.Cut(stdout.String(), "\n")
	if f := strings.Fields(uptime); len(f) > 0 {
		if sec, err := strconv.ParseFloat(f[0], 64); err == nil {
			s.UptimeSec = int64(sec)
		}
	}
	if strings.TrimSpace(rest) == "" {
		s.State = "bootstrapping"
		return s
	}
	var st struct {
		Phase     string    `json:"phase"`
		Desired   string    `json:"desired"`
		Applied   string    `json:"applied"`
		Task      string    `json:"task"`
		TaskNum   int       `json:"task_number"`
		TaskTotal int       `json:"task_total"`
		Error     string    `json:"error"`
		Attempt   int       `json:"attempt"`
		NextRetry time.Time `json:"next_retry"`
		StartedAt time.Time `json:"started_at"`
		UpdatedAt time.Time `json:"updated_at"`
	}
	if err := json.Unmarshal([]byte(rest), &st); err != nil {
		s.State, s.Error = "unreachable", "status.json: "+err.Error()
		return s
	}
	s.State, s.Desired, s.Applied, s.Task, s.Error = st.Phase, st.Desired, st.Applied, st.Task, st.Error
	s.Attempt, s.NextRetry, s.UpdatedAt = st.Attempt, st.NextRetry, st.UpdatedAt
	s.TaskNum, s.TaskTotal, s.StartedAt = st.TaskNum, st.TaskTotal, st.StartedAt
	if now.Sub(st.UpdatedAt) > silentAfter {
		s.State = "silent"
	}
	return s
}

// printStatus prints a summary of the network, then the nodes that need
// attention: failed nodes grouped by the task they failed at, one line per
// task, and a row for each other node, most urgent first. o.all lists every
// node in rows; o.state lists only nodes in that state.
func printStatus(w io.Writer, network, latest, subject string, current int, nodes []nodeStatus, o statusOpts, now time.Time) {
	p := painter(o.color)
	switch {
	case latest == "":
		fmt.Fprintf(w, "%s: %d of %d nodes idle, no revision yet\n", p.paint(bold, network), current, len(nodes))
	case current == len(nodes):
		fmt.Fprintf(w, "%s: %s\n", p.paint(bold, network), p.paint(green, fmt.Sprintf("all %d nodes idle on the newest revision", len(nodes))))
	default:
		fmt.Fprintf(w, "%s: %d of %d nodes idle on the newest revision\n", p.paint(bold, network), current, len(nodes))
	}
	if latest != "" {
		sha, rest := shortRev(latest), ""
		if subject != "" {
			sha, rest, _ = strings.Cut(subject, " ")
			rest = " " + rest
		}
		fmt.Fprintf(w, "  %s%s%s\n", p.paint(yellow, sha), rest, p.paint(dim, revisionAge(latest, now)))
	}

	counts := map[string]int{}
	for _, s := range nodes {
		counts[displayState(s, latest)]++
	}
	states := slices.SortedFunc(maps.Keys(counts), byUrgency)
	var summary []string
	for _, state := range states {
		summary = append(summary, p.paint(stateStyle(state), fmt.Sprintf("%s %d", state, counts[state])))
	}
	bar := ""
	if o.color {
		bar = stateBar(states, counts, len(nodes)) + "  "
	}
	fmt.Fprintf(w, "  %s%s\n", bar, strings.Join(summary, ", "))

	var rows []nodeStatus
	groups := map[string][]nodeStatus{}
	for _, s := range nodes {
		switch {
		case o.state != "":
			if s.State == o.state {
				rows = append(rows, s)
			}
		case o.all:
			rows = append(rows, s)
		case s.State == "failed":
			key := s.Task
			if key == "" {
				key = firstLine(s.Error)
			}
			groups[key] = append(groups[key], s)
		case displayState(s, latest) != "idle":
			rows = append(rows, s)
		}
	}
	if len(groups) > 0 {
		fmt.Fprintln(w)
	}
	for _, key := range slices.Sorted(maps.Keys(groups)) {
		printFailedGroup(w, p, key, groups[key], now)
	}
	if len(rows) == 0 {
		return
	}
	slices.SortStableFunc(rows, func(a, b nodeStatus) int {
		return byUrgency(displayState(a, latest), displayState(b, latest))
	})
	table := [][]string{{"NODE", "STATE", "FOR", "PROGRESS", "DETAIL"}}
	for _, s := range rows {
		state := displayState(s, latest)
		table = append(table, []string{s.Node, p.paint(stateStyle(state), state), elapsed(s, now), progress(s, p), statusDetail(s, latest, now, p)})
	}
	fmt.Fprintln(w)
	writeTable(w, p, table)
}

// printFailedGroup prints the nodes that failed at one task, with the first
// one's error and the soonest retry.
func printFailedGroup(w io.Writer, p painter, key string, g []nodeStatus, now time.Time) {
	var names []string
	var retry time.Time
	sameError := true
	for _, s := range g {
		names = append(names, s.Node)
		if !s.NextRetry.IsZero() && (retry.IsZero() || s.NextRetry.Before(retry)) {
			retry = s.NextRetry
		}
		sameError = sameError && firstLine(s.Error) == firstLine(g[0].Error)
	}
	fmt.Fprintf(w, "  %s at %s (%d): %s\n", p.paint(red, "failed"), shortTask(key), len(g), strings.Join(names, ", "))
	var parts []string
	// A group without a task is keyed by its error, so it's printed already.
	if g[0].Task != "" && g[0].Error != "" {
		e := firstLine(g[0].Error)
		if !sameError {
			e = g[0].Node + ": " + e
		}
		parts = append(parts, p.paint(red, e))
	}
	if !retry.IsZero() {
		parts = append(parts, p.paint(dim, retryIn(retry, now)))
	}
	if len(parts) > 0 {
		fmt.Fprintf(w, "    %s\n", strings.Join(parts, "; "))
	}
}

// urgency orders the states nodes show in, most in need of a person first.
var urgency = []string{"failed", "unreachable", "silent", "not created", "bootstrapping",
	"starting", "waiting", "rebooting", "applying", "idle behind", "idle"}

// byUrgency compares two states by urgency, then by name for states the
// applier may add later.
func byUrgency(a, b string) int {
	rank := func(s string) int {
		if i := slices.Index(urgency, s); i >= 0 {
			return i
		}
		return len(urgency)
	}
	if c := rank(a) - rank(b); c != 0 {
		return c
	}
	return strings.Compare(a, b)
}

// displayState is s.State, or "idle behind" for a node idle on an older
// revision than its network's newest.
func displayState(s nodeStatus, latest string) string {
	if s.State == "idle" && s.Applied != latest {
		return "idle behind"
	}
	return s.State
}

func stateStyle(state string) string {
	switch state {
	case "failed", "unreachable", "silent":
		return red
	case "idle behind":
		return yellow
	case "idle":
		return green
	case "not created":
		return dim
	}
	return cyan
}

// stateBar is a bar of the network's nodes, one color per state.
func stateBar(states []string, counts map[string]int, total int) string {
	const width = 24
	cells := make([]int, len(states))
	sum, largest := 0, 0
	for i, state := range states {
		// Every state present gets a cell, so one failed node shows.
		cells[i] = max(1, (counts[state]*width+total/2)/total)
		sum += cells[i]
		if cells[i] > cells[largest] {
			largest = i
		}
	}
	cells[largest] += width - sum
	var b strings.Builder
	for i, state := range states {
		b.WriteString(painter(true).paint(stateStyle(state), strings.Repeat("━", max(cells[i], 0))))
	}
	return b.String()
}

// elapsed is how long a node has been in its state, where it knows.
func elapsed(s nodeStatus, now time.Time) string {
	switch {
	case s.State == "applying" && !s.StartedAt.IsZero():
		return duration(now.Sub(s.StartedAt))
	case s.State == "silent":
		return duration(now.Sub(s.UpdatedAt))
	case s.State == "bootstrapping":
		return duration(time.Duration(s.UptimeSec) * time.Second)
	}
	return ""
}

// progress is "120/413", with a bar on a terminal, or "120" when the node
// has no earlier successful run to estimate the total from, or this run went
// past it.
func progress(s nodeStatus, p painter) string {
	switch {
	case s.TaskNum > 0 && s.TaskTotal >= s.TaskNum:
		n := fmt.Sprintf("%d/%d", s.TaskNum, s.TaskTotal)
		if !p {
			return n
		}
		const width = 12
		done := s.TaskNum * width / s.TaskTotal
		return p.paint(cyan, strings.Repeat("━", done)) + p.paint(dim, strings.Repeat("─", width-done)) + " " + n
	case s.TaskNum > 0:
		return strconv.Itoa(s.TaskNum)
	}
	return ""
}

// statusDetail is what a person needs next about a node that isn't done.
func statusDetail(s nodeStatus, latest string, now time.Time, p painter) string {
	var parts []string
	switch s.State {
	case "unreachable":
		parts = append(parts, p.paint(red, sshError(s.Error)))
	case "bootstrapping":
		parts = append(parts, "booted, no status.json yet")
	case "silent":
		parts = append(parts, "status.json not updated: the applier isn't running")
	}
	if s.Attempt > 0 {
		parts = append(parts, fmt.Sprintf("attempt %d", s.Attempt))
	}
	if s.Task != "" {
		parts = append(parts, shortTask(s.Task))
	}
	if s.Error != "" && s.State != "unreachable" {
		parts = append(parts, p.paint(red, firstLine(s.Error)))
	}
	if !s.NextRetry.IsZero() && s.State == "failed" {
		parts = append(parts, p.paint(dim, retryIn(s.NextRetry, now)))
	}
	switch {
	case s.State == "idle" && s.Applied != latest && s.Desired != latest:
		parts = append(parts, "its pointer names "+shortRev(s.Desired))
	case s.State == "idle" && s.Applied != latest:
		parts = append(parts, "on "+shortRev(s.Applied))
	case s.State != "idle" && s.Desired != "" && s.Desired != latest:
		parts = append(parts, p.paint(yellow, "on older revision "+shortRev(s.Desired)))
	}
	return strings.Join(parts, "; ")
}

// shortTask drops the collection from a task's role, so
// "ethpandaops.general.geth : Run geth" is "geth : Run geth".
func shortTask(task string) string {
	role, name, ok := strings.Cut(task, " : ")
	if !ok || strings.Count(role, ".") < 2 {
		return task
	}
	return role[strings.LastIndex(role, ".")+1:] + " : " + name
}

// sshError drops ssh's "user@host: " prefix, since the row names the node.
func sshError(e string) string {
	at, colon := strings.Index(e, "@"), strings.Index(e, ": ")
	if at > 0 && colon > at && !strings.Contains(e[:colon], " ") {
		return e[colon+2:]
	}
	return e
}

// shortRev is the commit of a revision named <UTC time>-<commit>.
func shortRev(rev string) string {
	if _, sha, ok := strings.Cut(rev, "-"); ok && sha != "" {
		return sha
	}
	return rev
}

// revisionAge is " (4m00s ago)" for a revision named <UTC time>-<commit>.
func revisionAge(rev string, now time.Time) string {
	t, err := time.Parse("20060102T150405Z", strings.SplitN(rev, "-", 2)[0])
	if err != nil {
		return ""
	}
	return " (" + duration(now.Sub(t)) + " ago)"
}

func retryIn(t, now time.Time) string {
	if !t.After(now) {
		return "retrying now"
	}
	return "retry in " + duration(t.Sub(now))
}

// duration is d in at most two units, such as 42s, 6m07s, 3h12m or 2d04h.
func duration(d time.Duration) string {
	sec := int(max(d, 0).Round(time.Second) / time.Second)
	switch {
	case sec < 60:
		return fmt.Sprintf("%ds", sec)
	case sec < 3600:
		return fmt.Sprintf("%dm%02ds", sec/60, sec%60)
	case sec < 86400:
		return fmt.Sprintf("%dh%02dm", sec/3600, sec%3600/60)
	}
	return fmt.Sprintf("%dd%02dh", sec/86400, sec%86400/3600)
}

// revisionSubject is the subject of the commit a revision was built from, if
// the local checkout has it.
func revisionSubject(rev string) string {
	_, sha, ok := strings.Cut(rev, "-")
	if !ok || sha == "" {
		return ""
	}
	out, err := exec.Command("git", "log", "-1", "--format=%h %s", sha, "--").Output()
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(out))
}

// writeTable writes rows as aligned columns under a dimmed header row,
// leaving out columns no row fills.
func writeTable(w io.Writer, p painter, rows [][]string) {
	widths := make([]int, len(rows[0]))
	filled := make([]bool, len(rows[0]))
	for i, row := range rows {
		for j, cell := range row {
			widths[j] = max(widths[j], visibleLen(cell))
			filled[j] = filled[j] || i > 0 && cell != ""
		}
	}
	for i, row := range rows {
		var b strings.Builder
		for j, cell := range row {
			if !filled[j] {
				continue
			}
			if b.Len() > 0 {
				b.WriteString("  ")
			}
			if i == 0 {
				cell = p.paint(dim, cell)
			}
			b.WriteString(cell)
			b.WriteString(strings.Repeat(" ", max(widths[j]-visibleLen(cell), 0)))
		}
		fmt.Fprintln(w, strings.TrimRight(b.String(), " "))
	}
}

// Terminal styles, applied only when stdout is a terminal.
const (
	bold   = "\033[1m"
	dim    = "\033[2m"
	red    = "\033[31m"
	green  = "\033[32m"
	yellow = "\033[33m"
	cyan   = "\033[36m"
	reset  = "\033[0m"
)

// painter styles text when it is true.
type painter bool

func (p painter) paint(style, s string) string {
	if !p || s == "" {
		return s
	}
	return style + s + reset
}

// visibleLen is how many columns s takes, leaving out terminal styles.
func visibleLen(s string) int {
	n, esc := 0, false
	for _, r := range s {
		switch {
		case r == '\033':
			esc = true
		case esc:
			esc = r != 'm'
		default:
			n++
		}
	}
	return n
}

// fitWidth cuts line to width columns, ending it with "…" when it's longer.
func fitWidth(line string, width int) string {
	if width <= 0 || visibleLen(line) <= width {
		return line
	}
	var b strings.Builder
	n, esc := 0, false
	for _, r := range line {
		switch {
		case r == '\033':
			esc = true
		case esc:
			esc = r != 'm'
		case n == width-1:
			b.WriteString("…" + reset)
			return b.String()
		default:
			n++
		}
		b.WriteRune(r)
	}
	return b.String()
}

func firstLine(s string) string {
	line, _, _ := strings.Cut(strings.TrimSpace(s), "\n")
	return line
}
