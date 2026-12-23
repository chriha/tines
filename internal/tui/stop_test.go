package tui

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/chriha/tines/internal/engine"
	"github.com/chriha/tines/internal/state"
)

func TestExitWaitsForCancelledRuns(t *testing.T) {
	m, root := testModel(t)
	real, err := exec.LookPath(engine.Bin())
	if err != nil {
		t.Fatal(err)
	}
	// An rclone whose sync takes a moment to stop when interrupted.
	stopped := filepath.Join(root, "stopped")
	script := `#!/bin/sh
[ "$1" = sync ] || exec '` + real + `' "$@"
trap 'kill $pid; sleep 0.3; : > "` + stopped + `"; exit 1' INT
sleep 60 >/dev/null 2>&1 &
pid=$!
echo '{"level":"notice","msg":"","stats":{"bytes":0,"totalBytes":1}}' >&2
wait $pid
`
	fake := filepath.Join(root, "rclone")
	if err := os.WriteFile(fake, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	m.sel = 2 // "Online only"
	m.Update(m.startPrepare(*m.stream())())
	m.onKey(tea.KeyMsg{Type: tea.KeyEnter})
	if m.screen != scTyped {
		t.Fatalf("screen %d, want a confirmation: %s", m.screen, m.msg)
	}
	t.Setenv("TINES_RCLONE", fake)
	m.typ.in.SetValue(m.typ.expect)
	m.onKey(tea.KeyMsg{Type: tea.KeyEnter})
	if len(m.running) != 1 {
		t.Fatalf("no run started: %s", m.msg)
	}
	if msg, ok := (<-m.ch).(progMsg); !ok {
		t.Fatalf("got %#v, want progress of the sync", msg)
	}
	for len(m.ch) < cap(m.ch) { // the UI no longer reads what the runs report
		m.ch <- progMsg{}
	}

	m.stopRuns()

	if _, err := os.Stat(stopped); err != nil {
		t.Errorf("rclone was still running: %v", err)
	}
	if ts, _ := m.env.State.Get("s3", "tu"); ts.LastStatus != "cancelled" {
		t.Errorf("recorded %q %q, want cancelled", ts.LastStatus, ts.LastMessage)
	}
	lock, err := state.LockStream("s3")
	if err != nil {
		t.Fatalf("stream lock not released: %v", err)
	}
	lock.Unlock()
}
