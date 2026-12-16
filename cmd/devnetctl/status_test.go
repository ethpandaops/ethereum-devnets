package main

import (
	"bytes"
	"strings"
	"testing"
	"time"
)

// By default failed nodes collapse into one line per failing task and idle
// nodes on the newest revision get no row; -all lists every node in rows.
func TestPrintStatus(t *testing.T) {
	now := time.Date(2026, 12, 16, 12, 10, 0, 0, time.UTC)
	latest := "20261216T120000Z-abc1234"
	nodes := []nodeStatus{
		{Node: "a-1", State: "failed", Task: "bootstrap : Update cache", Applied: "old"},
		{Node: "a-2", State: "failed", Task: "bootstrap : Update cache", Applied: "old"},
		{Node: "a-3", State: "failed", Task: "docker : Install", Applied: "old"},
		{Node: "b-1", State: "applying", Applied: "old", StartedAt: now.Add(-90 * time.Second), Task: "x", TaskNum: 3, TaskTotal: 10},
		{Node: "c-1", State: "idle", Applied: latest},
		{Node: "c-2", State: "idle", Applied: "old", Desired: "old"},
	}
	var b bytes.Buffer
	printStatus(&b, "net", latest, "abc1234 fix", 1, nodes, statusOpts{}, now)
	out := b.String()
	for _, want := range []string{
		"net: 1 of 6 nodes idle on " + latest + " (10m0s ago)",
		"abc1234 fix",
		"applying 1, failed 3, idle 1, idle behind 1",
		"failed at bootstrap : Update cache (2): a-1, a-2",
		"failed at docker : Install (1): a-3",
		"for 1m30s; task 3/10: x",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in\n%s", want, out)
		}
	}
	for _, row := range []string{"\na-1 ", "\nc-1 "} {
		if strings.Contains(out, row) {
			t.Errorf("unexpected row %q in\n%s", row, out)
		}
	}
	if !strings.Contains(out, "\nc-2 ") {
		t.Errorf("idle node behind the newest revision has no row:\n%s", out)
	}
	b.Reset()
	printStatus(&b, "net", latest, "", 1, nodes, statusOpts{all: true}, now)
	if out := b.String(); strings.Contains(out, "failed at") || !strings.Contains(out, "\na-1 ") || !strings.Contains(out, "\nc-1 ") {
		t.Errorf("-all should list every node in rows:\n%s", out)
	}
}
