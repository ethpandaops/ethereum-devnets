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
		{Node: "a-1", State: "failed", Task: "bootstrap : Update cache", Applied: "old", Error: "apt failed", NextRetry: now.Add(2 * time.Minute)},
		{Node: "a-2", State: "failed", Task: "bootstrap : Update cache", Applied: "old", Error: "apt failed", NextRetry: now.Add(time.Minute)},
		{Node: "a-3", State: "failed", Task: "ethpandaops.general.docker : Install", Applied: "old"},
		{Node: "b-1", State: "applying", Applied: "old", StartedAt: now.Add(-90 * time.Second), Task: "x", TaskNum: 3, TaskTotal: 10},
		{Node: "c-1", State: "idle", Applied: latest},
		{Node: "c-2", State: "idle", Applied: "20261216T110000Z-0ld0000", Desired: "20261216T110000Z-0ld0000"},
		{Node: "d-1", State: "unreachable", Error: "devops@10.0.0.1: Permission denied (publickey)."},
	}
	var b bytes.Buffer
	printStatus(&b, "net", latest, "abc1234 fix", 1, nodes, statusOpts{}, now)
	out := b.String()
	for _, want := range []string{
		"net: 1 of 7 nodes idle on the newest revision\n",
		"  abc1234 fix (10m00s ago)\n",
		// Most urgent first.
		"  failed 3, unreachable 1, applying 1, idle behind 1, idle 1\n",
		"failed at bootstrap : Update cache (2): a-1, a-2\n    apt failed; retry in 1m00s\n",
		"failed at docker : Install (1): a-3\n",
		"applying     1m30s  3/10      x\n",
		"Permission denied (publickey).\n",
		"its pointer names 0ld0000",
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
	if strings.Index(out, "\nd-1 ") > strings.Index(out, "\nb-1 ") {
		t.Errorf("unreachable node should come before applying ones:\n%s", out)
	}
	if strings.Contains(out, "\033") {
		t.Errorf("plain output has terminal codes:\n%q", out)
	}
	b.Reset()
	printStatus(&b, "net", latest, "", 1, nodes, statusOpts{all: true}, now)
	if out := b.String(); strings.Contains(out, "failed at") || !strings.Contains(out, "\na-1 ") || !strings.Contains(out, "\nc-1 ") {
		t.Errorf("-all should list every node in rows:\n%s", out)
	}

	// Colors mustn't shift the columns: every row's DETAIL starts where its
	// header does once the codes are left out.
	b.Reset()
	printStatus(&b, "net", latest, "", 1, nodes, statusOpts{all: true, color: true}, now)
	lines := strings.Split(b.String(), "\n")
	col := -1
	for _, line := range lines {
		plain := []rune(stripCodes(line))
		if i := strings.Index(string(plain), "DETAIL"); i >= 0 {
			col = i // the header is ASCII, so bytes are columns
			continue
		}
		if col >= 0 && strings.HasPrefix(string(plain), "b-1 ") && !strings.HasPrefix(string(plain[col:]), "x") {
			t.Errorf("colored row misaligned: %q, DETAIL at %d", plain, col)
		}
	}
	if col < 0 || !strings.Contains(b.String(), "\033[") {
		t.Errorf("no colored table:\n%s", b.String())
	}
}

// fitWidth counts only what shows, and closes styles it cuts.
func TestFitWidth(t *testing.T) {
	p := painter(true)
	line := p.paint(red, "abcdef") + "gh"
	if got := fitWidth(line, 8); got != line {
		t.Errorf("fitWidth cut a line that fits: %q", got)
	}
	if got := stripCodes(fitWidth(line, 5)); got != "abcd…" {
		t.Errorf("fitWidth(_, 5) shows %q, want abcd…", got)
	}
	if got := fitWidth(line, 5); !strings.HasSuffix(got, reset) {
		t.Errorf("fitWidth left a style open: %q", got)
	}
}

func stripCodes(s string) string {
	var b strings.Builder
	esc := false
	for _, r := range s {
		switch {
		case r == '\033':
			esc = true
		case esc:
			esc = r != 'm'
		default:
			b.WriteRune(r)
		}
	}
	return b.String()
}
