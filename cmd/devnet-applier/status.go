package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"
)

// statusFile is what the applier is doing now, for anyone on the node: the
// upgradoor agent, node_exporter through metricsFile, or a person over SSH.
// It holds revisions, phases and Ansible task names, never task output,
// which could hold a secret.
const (
	statusFile  = stateDir + "/status.json"
	metricsFile = stateDir + "/metrics/devnet_applier.prom"
)

// Phases a node goes through. waiting is a node the current revision
// doesn't include yet, as when it boots before its bundle is published.
const (
	phaseStarting  = "starting"
	phaseWaiting   = "waiting"
	phaseApplying  = "applying"
	phaseRebooting = "rebooting"
	phaseFailed    = "failed"
	phaseIdle      = "idle"
)

var phases = []string{phaseStarting, phaseWaiting, phaseApplying, phaseRebooting, phaseFailed, phaseIdle}

// errNotInRevision is a revision without this node: it was created before
// the bundle that names it.
var errNotInRevision = errors.New("not in this revision")

type status struct {
	Network string `json:"network"`
	Node    string `json:"node"`
	Phase   string `json:"phase"`
	// Desired is the revision the pointer names for this node, Applied the
	// last one that completed here.
	Desired string `json:"desired,omitempty"`
	Applied string `json:"applied,omitempty"`
	// Task is the Ansible task running, or, once failed, the last one that
	// started, which is the one that failed.
	Task string `json:"task,omitempty"`
	// TaskNumber counts the tasks this run has started, Task included;
	// TaskTotal is how many the last successful run started, an estimate of
	// this run's total, since conditionals and loops vary it a little. Both
	// are zero when no run has its numbers.
	TaskNumber int `json:"task_number,omitempty"`
	TaskTotal  int `json:"task_total,omitempty"`
	// LastRunTasks is TaskTotal for the next run.
	LastRunTasks int `json:"last_run_tasks,omitempty"`
	// LastRunSeconds is how long the last run that ended took, from
	// StartedAt to its success or failure.
	LastRunSeconds int       `json:"last_run_seconds,omitempty"`
	Error          string    `json:"error,omitempty"`
	Attempt        int       `json:"attempt"`
	NextRetry      time.Time `json:"next_retry,omitzero"`
	StartedAt      time.Time `json:"started_at,omitzero"`
	LastSuccess    time.Time `json:"last_success,omitzero"`
	UpdatedAt      time.Time `json:"updated_at"`
}

var (
	statusMu sync.Mutex
	current  status
)

// initStatus starts from the last status written, so the last success and
// attempt survive a restart or reboot.
func initStatus(network, node string) {
	statusMu.Lock()
	if b, err := os.ReadFile(statusFile); err == nil {
		json.Unmarshal(b, &current)
	}
	current.Network, current.Node = network, node
	current.Applied = readState().Applied
	if current.Phase != phaseFailed && current.Phase != phaseRebooting {
		current.Phase = phaseStarting
	}
	statusMu.Unlock()
	updateStatus(func(*status) {})
}

// updateStatus changes the status and writes both files.
func updateStatus(f func(*status)) {
	statusMu.Lock()
	defer statusMu.Unlock()
	f(&current)
	current.UpdatedAt = time.Now().UTC().Truncate(time.Second)
	b, _ := json.MarshalIndent(current, "", "  ")
	if err := writeAtomic(statusFile, append(b, '\n'), 0o644); err != nil {
		log.Printf("saving status: %v", err)
	}
	if err := writeAtomic(metricsFile, metrics(current), 0o644); err != nil {
		log.Printf("saving metrics: %v", err)
	}
}

// metrics renders s in Prometheus' text format for node_exporter's
// textfile collector.
func metrics(s status) []byte {
	var b bytes.Buffer
	gauge := func(name, help string, v float64, labels ...string) {
		fmt.Fprintf(&b, "# HELP %s %s\n# TYPE %s gauge\n", name, help, name)
		fmt.Fprintf(&b, "%s%s %g\n", name, labelSet(labels...), v)
	}
	gauge("devnet_applier_info", "The node's network, desired and applied revision.", 1,
		"network", s.Network, "node", s.Node, "desired", s.Desired, "applied", s.Applied)
	upToDate := 0.0
	if s.Desired != "" && s.Desired == s.Applied && s.Phase == phaseIdle {
		upToDate = 1
	}
	gauge("devnet_applier_up_to_date", "1 when the node runs the revision the pointer names for it.", upToDate)
	fmt.Fprintf(&b, "# HELP devnet_applier_phase The applier's current phase.\n# TYPE devnet_applier_phase gauge\n")
	for _, p := range phases {
		v := 0
		if p == s.Phase {
			v = 1
		}
		fmt.Fprintf(&b, "devnet_applier_phase%s %d\n", labelSet("phase", p), v)
	}
	gauge("devnet_applier_attempt", "Failed attempts in a row at the desired revision.", float64(s.Attempt))
	if s.Task != "" {
		gauge("devnet_applier_task_info", "The Ansible task running, or the one that failed.", 1, "task", s.Task)
	}
	if s.TaskNumber > 0 {
		gauge("devnet_applier_task_number", "Tasks the running or failed run has started, the current one included.", float64(s.TaskNumber))
	}
	if s.TaskTotal > 0 {
		gauge("devnet_applier_task_total", "Tasks the last successful run started, an estimate of this run's total.", float64(s.TaskTotal))
	}
	if s.LastRunSeconds > 0 {
		gauge("devnet_applier_last_run_duration_seconds", "How long the last run that ended took, successful or not.", float64(s.LastRunSeconds))
	}
	for name, t := range map[string]time.Time{
		"devnet_applier_run_started_timestamp_seconds":  s.StartedAt,
		"devnet_applier_last_success_timestamp_seconds": s.LastSuccess,
		"devnet_applier_next_retry_timestamp_seconds":   s.NextRetry,
	} {
		if !t.IsZero() {
			gauge(name, "Unix time; see the metric name.", float64(t.Unix()))
		}
	}
	return b.Bytes()
}

func labelSet(kv ...string) string {
	type pair struct{ k, v string }
	var ps []pair
	for i := 0; i+1 < len(kv); i += 2 {
		ps = append(ps, pair{kv[i], kv[i+1]})
	}
	sort.Slice(ps, func(i, j int) bool { return ps[i].k < ps[j].k })
	parts := make([]string, len(ps))
	r := strings.NewReplacer(`\`, `\\`, `"`, `\"`, "\n", `\n`)
	for i, p := range ps {
		parts[i] = fmt.Sprintf(`%s="%s"`, p.k, r.Replace(p.v))
	}
	if len(parts) == 0 {
		return ""
	}
	return "{" + strings.Join(parts, ",") + "}"
}

// staleAfter is how long an applying or rebooting status may go unchanged
// before busy lets go of the host and check reports it stalled. The status
// changes at least every minute while the applier runs, so only a dead
// applier gets near it.
const staleAfter = 30 * time.Minute

// judgeStatus is the upgradoor agent's busy and health check of this node,
// from status.json's contents b (or the error reading it). It returns the
// one-line reason and true when the host is busy (kind "busy") or unhealthy
// (kind "check"). Without the file the node has no applier yet: idle and
// healthy. An unreadable file or a phase this build doesn't know is unknown,
// which holds the host; busy still lets go once the status is stale, so an
// applier that died mid-run can't hold it forever, and check reports it.
func judgeStatus(kind string, b []byte, err error, now time.Time) (string, bool) {
	if errors.Is(err, os.ErrNotExist) {
		return "", false
	}
	var s status
	if err == nil {
		err = json.Unmarshal(b, &s)
	}
	if err != nil || s.UpdatedAt.IsZero() {
		return "devnet-applier state unknown", true
	}
	stale := now.Sub(s.UpdatedAt) >= staleAfter
	known := slices.Contains(phases, s.Phase)
	if kind == "busy" {
		switch {
		case stale || s.Phase == phaseStarting || s.Phase == phaseWaiting || s.Phase == phaseIdle || s.Phase == phaseFailed:
			return "", false
		case !known:
			return fmt.Sprintf("devnet-applier state unknown (phase %q)", s.Phase), true
		case s.Phase == phaseRebooting:
			return "devnet-applier rebooting", true
		case s.Task != "":
			return fmt.Sprintf("devnet-applier applying %s: %s", s.Desired, s.Task), true
		}
		return "devnet-applier applying " + s.Desired, true
	}
	switch {
	case !known:
		return fmt.Sprintf("devnet-applier state unknown (phase %q)", s.Phase), true
	case s.Phase == phaseFailed:
		msg := "devnet-applier failed"
		if s.Task != "" {
			msg += fmt.Sprintf(" at %q", s.Task)
		}
		msg += fmt.Sprintf(", attempt %d", s.Attempt)
		if !s.NextRetry.IsZero() {
			msg += ", retry " + s.NextRetry.Format(time.RFC3339)
		}
		return msg, true
	case (s.Phase == phaseApplying || s.Phase == phaseRebooting) && stale:
		return fmt.Sprintf("devnet-applier %s with no progress for %d minutes", s.Phase, int(now.Sub(s.UpdatedAt).Minutes())), true
	}
	return "", false
}

// taskWriter passes Ansible's output through to the journal and records
// each task name as it starts. It never keeps anything else of the output.
type taskWriter struct {
	out  *os.File
	line []byte
}

func (w *taskWriter) Write(p []byte) (int, error) {
	w.line = append(w.line, p...)
	for {
		i := bytes.IndexByte(w.line, '\n')
		if i < 0 {
			break
		}
		if name, ok := taskName(string(w.line[:i])); ok {
			updateStatus(func(s *status) { s.Task, s.TaskNumber = name, s.TaskNumber+1 })
		}
		w.line = w.line[i+1:]
	}
	// A line without a newline this long isn't a task header.
	if len(w.line) > 4096 {
		w.line = w.line[:0]
	}
	return w.out.Write(p)
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + "…"
}

// taskName reads "TASK [role : name] ****" and "RUNNING HANDLER [...]".
func taskName(line string) (string, bool) {
	for _, prefix := range []string{"TASK [", "RUNNING HANDLER ["} {
		if rest, ok := strings.CutPrefix(line, prefix); ok {
			if i := strings.LastIndex(rest, "]"); i >= 0 {
				return rest[:i], true
			}
		}
	}
	return "", false
}
