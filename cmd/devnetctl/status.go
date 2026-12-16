package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"text/tabwriter"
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

// watchStatus redraws the status every o.interval until interrupted.
func watchStatus(paths []string, d *spec.Defaults, o statusOpts, w io.Writer) error {
	for {
		var b bytes.Buffer
		err := runStatus(paths, d, o, &b)
		// Clear the screen and draw the new table at once, so it doesn't flicker.
		fmt.Fprintf(w, "\033[H\033[2J%s  every %s, Ctrl-C to stop\n\n%s", time.Now().Format("15:04:05"), o.interval, b.String())
		if err != nil {
			fmt.Fprintln(w, err)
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
		raw, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		n, err := spec.Load(path, raw, d)
		if err != nil {
			return err
		}
		in, err := render.LoadInfra(filepath.Join(filepath.Dir(path), "config", "infra.json"))
		if errors.Is(err, fs.ErrNotExist) {
			in, err = &render.Infra{}, nil
		}
		if err != nil {
			return err
		}
		hosts := render.Hosts(n, d)
		if len(o.nodes) > 0 {
			var picked []render.Host
			for _, name := range o.nodes {
				i := slices.IndexFunc(hosts, func(h render.Host) bool { return h.Name == name })
				if i < 0 {
					return fmt.Errorf("%s: no node %s", n.Name, name)
				}
				picked = append(picked, hosts[i])
			}
			hosts = picked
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
		return fmt.Errorf("%d node(s) not idle on their network's newest revision", behind)
	}
	return nil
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
// task, and a row for each other node. o.all lists every node in rows;
// o.state lists only nodes in that state.
func printStatus(w io.Writer, network, latest, subject string, current int, nodes []nodeStatus, o statusOpts, now time.Time) {
	if latest == "" {
		fmt.Fprintf(w, "%s: %d of %d nodes idle, no revision yet\n", network, current, len(nodes))
	} else {
		fmt.Fprintf(w, "%s: %d of %d nodes idle on %s%s\n", network, current, len(nodes), latest, revisionAge(latest, now))
		if subject != "" {
			fmt.Fprintf(w, "  %s\n", subject)
		}
	}
	ok := func(s nodeStatus) bool { return s.State == "idle" && s.Applied == latest }
	counts := map[string]int{}
	for _, s := range nodes {
		state := s.State
		if s.State == "idle" && !ok(s) {
			state = "idle behind"
		}
		counts[state]++
	}
	var summary []string
	for _, state := range slices.Sorted(maps.Keys(counts)) {
		summary = append(summary, fmt.Sprintf("%s %d", state, counts[state]))
	}
	fmt.Fprintf(w, "  %s\n", strings.Join(summary, ", "))

	var rows []nodeStatus
	groups := map[string][]string{}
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
			groups[key] = append(groups[key], s.Node)
		case !ok(s):
			rows = append(rows, s)
		}
	}
	for _, task := range slices.Sorted(maps.Keys(groups)) {
		fmt.Fprintf(w, "  failed at %s (%d): %s\n", task, len(groups[task]), strings.Join(groups[task], ", "))
	}
	if len(rows) == 0 {
		return
	}
	sort.SliceStable(rows, func(i, j int) bool { return !ok(rows[i]) && ok(rows[j]) })
	fmt.Fprintln(w)
	tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	fmt.Fprintln(tw, "NODE\tSTATE\tAPPLIED\tDETAIL")
	for _, s := range rows {
		applied := s.Applied
		if applied == "" {
			applied = "-"
		} else if applied == latest {
			applied = "newest"
		}
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\n", s.Node, s.State, applied, statusDetail(s, latest, now))
	}
	tw.Flush()
}

// revisionAge is " (4m ago)" for a revision named <UTC time>-<commit>.
func revisionAge(rev string, now time.Time) string {
	t, err := time.Parse("20060102T150405Z", strings.SplitN(rev, "-", 2)[0])
	if err != nil {
		return ""
	}
	return " (" + now.Sub(t).Round(time.Second).String() + " ago)"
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

// statusDetail is what a person needs next about a node that isn't done.
func statusDetail(s nodeStatus, latest string, now time.Time) string {
	var parts []string
	switch s.State {
	case "unreachable":
		parts = append(parts, s.Error)
	case "bootstrapping":
		parts = append(parts, "up "+(time.Duration(s.UptimeSec)*time.Second).String()+", no status.json yet")
	case "silent":
		parts = append(parts, "last update "+time.Since(s.UpdatedAt).Round(time.Second).String()+" ago")
	}
	if s.State == "applying" && !s.StartedAt.IsZero() {
		parts = append(parts, "for "+now.Sub(s.StartedAt).Round(time.Second).String())
	}
	if s.Attempt > 0 {
		parts = append(parts, fmt.Sprintf("attempt %d", s.Attempt))
	}
	if s.Task != "" {
		parts = append(parts, taskProgress(s)+s.Task)
	}
	if s.Error != "" && s.State != "unreachable" {
		parts = append(parts, firstLine(s.Error))
	}
	if !s.NextRetry.IsZero() && s.State == "failed" {
		parts = append(parts, "retry in "+time.Until(s.NextRetry).Round(time.Second).String())
	}
	if s.State == "idle" && s.Applied != latest && s.Desired != latest {
		parts = append(parts, "its pointer names "+s.Desired)
	}
	return strings.Join(parts, "; ")
}

// taskProgress is "task 120/413: ", or "task 120: " when the node has no
// earlier successful run to estimate the total from, or this run went past it.
func taskProgress(s nodeStatus) string {
	switch {
	case s.TaskNum > 0 && s.TaskTotal >= s.TaskNum:
		return fmt.Sprintf("task %d/%d: ", s.TaskNum, s.TaskTotal)
	case s.TaskNum > 0:
		return fmt.Sprintf("task %d: ", s.TaskNum)
	}
	return "task: "
}

func firstLine(s string) string {
	line, _, _ := strings.Cut(strings.TrimSpace(s), "\n")
	return line
}
