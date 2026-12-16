package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// Task headers arrive split across writes and among other output; the
// status keeps only the name of the last task that started.
func TestTaskWriter(t *testing.T) {
	out, err := os.Create(filepath.Join(t.TempDir(), "out"))
	if err != nil {
		t.Fatal(err)
	}
	current = status{}
	w := &taskWriter{out: out}
	for _, chunk := range []string{
		"PLAY [Set up the node] ****\nTASK [ethpandaops.general.boot",
		"strap : Install common packages] ****\nchanged: [n]\n",
		"fatal: [n]: FAILED! => {\"msg\": \"TASK [not a header]\"}\n",
		"RUNNING HANDLER [docker : restart docker] ***\n",
	} {
		w.Write([]byte(chunk))
	}
	if current.Task != "docker : restart docker" {
		t.Errorf("task %q", current.Task)
	}
	w.Write([]byte("TASK [ethpandaops.general.lighthouse : Run [beacon] container] ***\n"))
	if current.Task != "ethpandaops.general.lighthouse : Run [beacon] container" {
		t.Errorf("task %q", current.Task)
	}
	// Two tasks and a handler started; the error line quoting "TASK [" didn't.
	if current.TaskNumber != 3 {
		t.Errorf("task number %d, want 3", current.TaskNumber)
	}
}

func TestMetrics(t *testing.T) {
	m := string(metrics(status{
		Network: "pilot-devnet-0", Node: "lighthouse-geth-4", Phase: phaseFailed, Desired: "b", Applied: "a", Task: `x "y"`, Attempt: 3,
		TaskNumber: 57, TaskTotal: 120, LastRunSeconds: 312, StartedAt: time.Unix(1797431842, 0),
	}))
	for _, want := range []string{
		`devnet_applier_task_number 57`,
		`devnet_applier_task_total 120`,
		`devnet_applier_last_run_duration_seconds 312`,
		`devnet_applier_run_started_timestamp_seconds 1.797431842e+09`,
		`devnet_applier_info{applied="a",desired="b",network="pilot-devnet-0",node="lighthouse-geth-4"} 1`,
		`devnet_applier_phase{phase="failed"} 1`,
		`devnet_applier_phase{phase="idle"} 0`,
		`devnet_applier_up_to_date 0`,
		`devnet_applier_attempt 3`,
		`devnet_applier_task_info{task="x \"y\""} 1`,
	} {
		if !strings.Contains(m, want+"\n") {
			t.Errorf("missing %s in:\n%s", want, m)
		}
	}
}

func TestJudgeStatus(t *testing.T) {
	now := time.Date(2026, 12, 16, 1, 0, 0, 0, time.UTC)
	fresh, stale := `"2026-12-16T00:59:00Z"`, `"2026-12-16T00:30:00Z"`
	justFresh := `"2026-12-16T00:30:01Z"`
	for _, tc := range []struct {
		name, file      string
		err             error
		busy, unhealthy string // "" means idle / healthy
	}{
		{"no file", "", os.ErrNotExist, "", ""},
		{"unreadable", "", os.ErrPermission, "devnet-applier state unknown", "devnet-applier state unknown"},
		{"not json", "{", nil, "devnet-applier state unknown", "devnet-applier state unknown"},
		{"no updated_at", `{"phase":"idle"}`, nil, "devnet-applier state unknown", "devnet-applier state unknown"},
		{"idle long ago", `{"phase":"idle","updated_at":` + stale + `}`, nil, "", ""},
		{"waiting", `{"phase":"waiting","updated_at":` + fresh + `}`, nil, "", ""},
		{"applying", `{"phase":"applying","desired":"r2","task":"bootstrap : Install common packages","updated_at":` + fresh + `}`, nil, "devnet-applier applying r2: bootstrap : Install common packages", ""},
		{"applying, 1s before stale", `{"phase":"applying","desired":"r2","updated_at":` + justFresh + `}`, nil, "devnet-applier applying r2", ""},
		{"applying, stale", `{"phase":"applying","desired":"r2","updated_at":` + stale + `}`, nil, "", "devnet-applier applying with no progress for 30 minutes"},
		{"rebooting", `{"phase":"rebooting","updated_at":` + fresh + `}`, nil, "devnet-applier rebooting", ""},
		{"failed", `{"phase":"failed","task":"apt update","attempt":3,"next_retry":"2026-12-16T01:08:00Z","updated_at":` + fresh + `}`, nil, "", `devnet-applier failed at "apt update", attempt 3, retry 2026-12-16T01:08:00Z`},
		{"unknown phase", `{"phase":"draining","updated_at":` + fresh + `}`, nil, `devnet-applier state unknown (phase "draining")`, `devnet-applier state unknown (phase "draining")`},
		{"unknown phase, stale", `{"phase":"draining","updated_at":` + stale + `}`, nil, "", `devnet-applier state unknown (phase "draining")`},
		{"no phase", `{"updated_at":` + fresh + `}`, nil, `devnet-applier state unknown (phase "")`, `devnet-applier state unknown (phase "")`},
	} {
		for kind, want := range map[string]string{"busy": tc.busy, "check": tc.unhealthy} {
			msg, bad := judgeStatus(kind, []byte(tc.file), tc.err, now)
			if bad != (want != "") || msg != want {
				t.Errorf("%s, %s: got %v %q, want %q", tc.name, kind, bad, msg, want)
			}
		}
	}
}
