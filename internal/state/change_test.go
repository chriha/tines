package state

import (
	"bytes"
	"log"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// A store that cannot lock or re-read the file only holds an older copy, which
// must not replace what another tines process recorded since.
func TestFailedLockOrReloadKeepsNewerState(t *testing.T) {
	tests := []struct {
		name   string
		breaks func(path string) error
		repair func(path string) error
	}{
		{
			name: "lock cannot be taken",
			breaks: func(path string) error {
				if err := os.Remove(path + ".lock"); err != nil {
					return err
				}
				return os.Mkdir(path+".lock", 0o700)
			},
			repair: func(string) error { return nil },
		},
		{
			name:   "state cannot be re-read",
			breaks: func(path string) error { return os.Chmod(path, 0) },
			repair: func(path string) error { return os.Chmod(path, 0o600) },
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dir := t.TempDir()
			t.Setenv("TINES_STATE_DIR", dir)
			path := filepath.Join(dir, "state.json")
			stale, err := Open()
			if err != nil {
				t.Fatal(err)
			}
			other, err := Open()
			if err != nil {
				t.Fatal(err)
			}
			other.SetCapacity("other", 100, 50)
			want, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			if err := tt.breaks(path); err != nil {
				t.Fatal(err)
			}
			var logged bytes.Buffer
			out := log.Writer()
			log.SetOutput(&logged)
			t.Cleanup(func() { log.SetOutput(out) })

			stale.SetCapacity("stale", 200, 20)

			if err := tt.repair(path); err != nil {
				t.Fatal(err)
			}
			got, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			if !bytes.Equal(got, want) {
				t.Errorf("state file was overwritten:\n%s", got)
			}
			if !strings.Contains(logged.String(), "state not saved") {
				t.Errorf("failure was not logged, got %q", logged.String())
			}
		})
	}
}
