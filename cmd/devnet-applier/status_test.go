package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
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
}

func TestMetrics(t *testing.T) {
	m := string(metrics(status{Network: "pilot-devnet-0", Node: "lighthouse-geth-4", Phase: phaseFailed, Desired: "b", Applied: "a", Task: `x "y"`, Attempt: 3}))
	for _, want := range []string{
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
