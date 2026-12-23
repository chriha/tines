package main

import (
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/chriha/tines/internal/config"
	"github.com/chriha/tines/internal/runner"
)

// cronCommand returns what cron hands to the shell for a crontab command: an
// unescaped "%" ends the command (the rest is its stdin) and "\%" is a "%".
func cronCommand(t *testing.T, cmd string) string {
	t.Helper()
	var b strings.Builder
	escaped := false
	for _, r := range cmd {
		if escaped {
			if r != '%' {
				b.WriteRune('\\')
			}
		} else if r == '%' {
			t.Fatalf("unescaped %% in %q", cmd)
		}
		if escaped = r == '\\'; !escaped {
			b.WriteRune(r)
		}
	}
	if escaped {
		b.WriteRune('\\')
	}
	return b.String()
}

// shellWords returns the words sh sees in the command of a crontab line.
func shellWords(t *testing.T, line, sched string) []string {
	t.Helper()
	cmd, ok := strings.CutPrefix(line, sched+" ")
	if !ok {
		t.Fatalf("line %q does not start with the schedule %q", line, sched)
	}
	out, err := exec.Command("/bin/sh", "-c", `printf '%s\0' `+cronCommand(t, cmd)).Output()
	if err != nil {
		t.Fatalf("sh rejects %q: %v", cmd, err)
	}
	return strings.Split(strings.TrimSuffix(string(out), "\x00"), "\x00")
}

func TestCronLineKeepsValuesLiteral(t *testing.T) {
	tests := []struct{ name, value string }{
		{"plain", "Photos"},
		{"space", "My Photos"},
		{"variable", "$HOME"},
		{"command substitution", "a`id`$(id)"},
		{"percent", "100% %d"},
		{"backslash before percent", `a\%b`},
		{"quotes", `it's "here"`},
		{"trailing backslash", `a\`},
		{"shell operators", "a; b & c | d > e *"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			rclone, exe := "/r/"+tt.value+"/rclone", "/e/"+tt.value+"/tines"

			got := shellWords(t, cronLine("0 3 * * *", rclone, exe, tt.value), "0 3 * * *")

			want := []string{"TINES_RCLONE=" + rclone, exe, "run", tt.value, "--yes"}
			if !slices.Equal(got, want) {
				t.Errorf("words %q, want %q", got, want)
			}
		})
	}
}

// scheduleOutput returns what "tines schedule <stream>" prints.
func scheduleOutput(t *testing.T, cfg *config.Config, stream string) (string, error) {
	t.Helper()
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	old := os.Stdout
	os.Stdout = w
	defer func() { os.Stdout = old }()

	cmdErr := cmdSchedule(&runner.Env{Cfg: cfg}, []string{stream})

	w.Close()
	out, err := io.ReadAll(r)
	if err != nil {
		t.Fatal(err)
	}
	return string(out), cmdErr
}

// lastLine returns the crontab line, which follows the comments.
func lastLine(out string) string {
	lines := strings.Split(strings.TrimSpace(out), "\n")
	return lines[len(lines)-1]
}

func TestScheduleSetsTheRcloneItFound(t *testing.T) {
	dir := t.TempDir()
	rclone := filepath.Join(dir, "rclone")
	if err := os.WriteFile(rclone, []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	empty := t.TempDir()
	tests := []struct {
		name, env, path string
		wantErr         bool
	}{
		{name: "found in PATH", path: dir},
		{name: "TINES_RCLONE", env: rclone},
		{name: "relative TINES_RCLONE", env: "./rclone"},
		{name: "rclone not found", path: empty, wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Chdir(dir)
			t.Setenv("TINES_RCLONE", tt.env)
			t.Setenv("PATH", tt.path)
			t.Setenv("TINES_CONFIG", "")
			t.Setenv("TINES_STATE_DIR", "")
			cfg := config.New()
			cfg.Streams = []config.Stream{{ID: "s1", Name: "s", Settings: config.DefaultSettings()}}
			cfg.Streams[0].Settings.Schedule = "5 4 * * *"

			out, err := scheduleOutput(t, cfg, "s")

			if tt.wantErr {
				if err == nil || len(out) != 0 {
					t.Fatalf("error %v and output %q, want an error and no output", err, out)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			got := shellWords(t, lastLine(out), "5 4 * * *")
			want := []string{"TINES_RCLONE=" + rclone, exe, "run", "s", "--yes"}
			if !slices.Equal(got, want) {
				t.Errorf("words %q, want %q", got, want)
			}
		})
	}
}

func TestScheduleCarriesTheConfigAndStateDir(t *testing.T) {
	dir := t.TempDir()
	// stands in for tines and reports what it was started with
	fake := filepath.Join(dir, "fake-tines")
	script := "#!/bin/sh\nprintf '%s\\n' \"${TINES_CONFIG-unset}\" \"${TINES_STATE_DIR-unset}\"\n"
	if err := os.WriteFile(fake, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	tests := []struct {
		name, config, stateDir, wantConfig, wantStateDir string
	}{
		{name: "neither set", wantConfig: "unset", wantStateDir: "unset"},
		{
			name: "spaces", config: "/my cfg/config.yaml", stateDir: "/my state",
			wantConfig: "/my cfg/config.yaml", wantStateDir: "/my state",
		},
		{
			name: "quotes and percent", config: `/it's "here"/100%.yaml`, stateDir: "/$HOME `id`",
			wantConfig: `/it's "here"/100%.yaml`, wantStateDir: "/$HOME `id`",
		},
		{name: "only config", config: "/c.yaml", wantConfig: "/c.yaml", wantStateDir: "unset"},
		{name: "only state dir", stateDir: "/s", wantConfig: "unset", wantStateDir: "/s"},
		{
			name: "relative paths", config: "c.yaml", stateDir: "my state",
			wantConfig: filepath.Join(dir, "c.yaml"), wantStateDir: filepath.Join(dir, "my state"),
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Chdir(dir)
			t.Setenv("TINES_RCLONE", fake) // any executable will do
			t.Setenv("TINES_CONFIG", tt.config)
			t.Setenv("TINES_STATE_DIR", tt.stateDir)
			cfg := config.New()
			cfg.Streams = []config.Stream{{ID: "s1", Name: "s", Settings: config.DefaultSettings()}}
			cfg.Streams[0].Settings.Schedule = "5 4 * * *"
			out, err := scheduleOutput(t, cfg, "s")
			if err != nil {
				t.Fatal(err)
			}
			cmd, ok := strings.CutPrefix(lastLine(out), "5 4 * * * ")
			if !ok {
				t.Fatalf("no crontab line in %q", out)
			}
			cmd, real := cronCommand(t, cmd), " "+shellQuote(exe)+" "
			if !strings.Contains(cmd, real) {
				t.Fatalf("%q does not run %q", cmd, exe)
			}
			cmd = strings.Replace(cmd, real, " "+shellQuote(fake)+" ", 1)

			got, err := exec.Command("/usr/bin/env", "-i", "/bin/sh", "-c", cmd).Output()
			if err != nil {
				t.Fatalf("running %q: %v", cmd, err)
			}

			if want := tt.wantConfig + "\n" + tt.wantStateDir + "\n"; string(got) != want {
				t.Errorf("run got %q, want %q", got, want)
			}
		})
	}
}
