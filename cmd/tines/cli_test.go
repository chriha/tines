package main

import (
	"bufio"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/chriha/tines/internal/config"
	"github.com/chriha/tines/internal/engine"
	"github.com/chriha/tines/internal/rclonetest"
	"github.com/chriha/tines/internal/runner"
	"github.com/chriha/tines/internal/state"
)

// notifications returns a notify_command and a reader for the messages it
// sends. A FIFO lets the test wait for the detached command without polling.
func notifications(t *testing.T) (string, func(n int) []string) {
	t.Helper()
	fifo := filepath.Join(t.TempDir(), "notify")
	if err := syscall.Mkfifo(fifo, 0o600); err != nil {
		t.Fatal(err)
	}
	f, err := os.OpenFile(fifo, os.O_RDWR, 0) // read-write: never blocks, never EOF
	if err != nil {
		t.Fatal(err)
	}
	const stop = "stop"
	lines, done := make(chan string, 16), make(chan struct{})
	go func() {
		defer close(done)
		for s := bufio.NewScanner(f); s.Scan() && s.Text() != stop; {
			lines <- s.Text()
		}
	}()
	// Close does not interrupt a FIFO read on macOS, so end the reader by a line.
	t.Cleanup(func() {
		if _, err := f.WriteString(stop + "\n"); err != nil {
			t.Error(err)
		} else {
			<-done
		}
		f.Close()
	})
	next := func(n int) []string {
		t.Helper()
		var got []string
		for len(got) < n {
			select {
			case l := <-lines:
				got = append(got, l)
			case <-time.After(10 * time.Second): // only reached when the test fails
				t.Fatalf("got %d of %d notifications: %q", len(got), n, got)
			}
		}
		return got
	}
	return `echo "$TINES_STATUS $TINES_MESSAGE" > '` + fifo + `'`, next
}

// noInput answers every prompt with end of file, as under cron.
func noInput(t *testing.T) {
	t.Helper()
	f, err := os.Open(os.DevNull)
	if err != nil {
		t.Fatal(err)
	}
	old := os.Stdin
	os.Stdin = f
	t.Cleanup(func() { os.Stdin = old; f.Close() })
}

func TestUnattendedRunThatCannotBackUpIsRecordedAndNotified(t *testing.T) {
	_, rcloneErr := engine.Available()
	rclonetest.Require(t, rcloneErr)
	const (
		unconfirmed = "blocked: not confirmed: "
		noSource    = "blocked: source: "
	)
	tests := []struct {
		name          string
		args          []string
		fill          bool
		missingSource bool
		claimed       bool // target one is already this stream's and is backed up
		wantErr       string
		recorded      map[string]string // target id to message prefix
	}{
		{name: "skipped targets", args: []string{"--yes"}, wantErr: "2 skipped",
			recorded: map[string]string{"t1": unconfirmed, "t2": unconfirmed}},
		{name: "one target skipped, one backed up", args: []string{"--yes"}, claimed: true, wantErr: "1 skipped",
			recorded: map[string]string{"t2": unconfirmed}},
		{name: "skipped target in fill mode", args: []string{"--yes"}, fill: true, wantErr: "was not confirmed",
			recorded: map[string]string{"t1": unconfirmed}},
		{name: "source unavailable", args: []string{"--yes"}, missingSource: true, wantErr: "source: ",
			recorded: map[string]string{"t1": noSource, "t2": noSource}},
		{name: "source unavailable, one target selected", args: []string{"--yes", "--target", "two"}, missingSource: true, wantErr: "source: ",
			recorded: map[string]string{"t2": noSource}},
		{name: "source unavailable in a dry run", args: []string{"--dry-run"}, missingSource: true, wantErr: "source: "},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Setenv("TINES_STATE_DIR", t.TempDir())
			noInput(t)
			notify, next := notifications(t)
			d := t.TempDir()
			local := func(name string) config.Endpoint {
				p := filepath.Join(d, name)
				if err := os.MkdirAll(p, 0o755); err != nil {
					t.Fatal(err)
				}
				return config.Endpoint{Kind: "local", Spec: p}
			}
			st := config.Stream{ID: "s1", Name: "s", Source: local("src"), Settings: config.DefaultSettings(),
				Targets: []config.Target{{ID: "t1", Name: "one", Endpoint: local("one")}, {ID: "t2", Name: "two", Endpoint: local("two")}}}
			st.Settings.Fill, st.Settings.NotifyCommand = tt.fill, notify
			if tt.missingSource {
				st.Source.Spec = filepath.Join(d, "gone")
			} else if err := os.WriteFile(filepath.Join(st.Source.Spec, "a.txt"), []byte("A"), 0o644); err != nil {
				t.Fatal(err)
			}
			if tt.claimed {
				marker := `{"tool":"tines","version":1,"stream_id":"s1","target_id":"t1"}`
				if err := os.WriteFile(filepath.Join(st.Targets[0].Spec, engine.MarkerName), []byte(marker), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			cfg := config.New()
			cfg.Streams = []config.Stream{st}
			store, err := state.Open()
			if err != nil {
				t.Fatal(err)
			}
			env := &runner.Env{Cfg: cfg, State: store}

			err = cmdRun(env, append([]string{"s"}, tt.args...))
			if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
				t.Fatalf("error %v, want one containing %q", err, tt.wantErr)
			}
			for _, tg := range st.Targets {
				ts, _ := store.Get(st.ID, tg.ID)
				want, ok := tt.recorded[tg.ID]
				switch {
				case tt.claimed && tg.ID == "t1":
					if ts.LastStatus != "ok" {
						t.Errorf("%s: recorded %q %q, want ok", tg.Name, ts.LastStatus, ts.LastMessage)
					}
				case !ok && ts.LastStatus != "":
					t.Errorf("%s: recorded %q %q, want nothing", tg.Name, ts.LastStatus, ts.LastMessage)
				case ok && (ts.LastStatus != "failed" || !strings.HasPrefix(ts.LastMessage, want)):
					t.Errorf("%s: recorded %q %q, want failed %q...", tg.Name, ts.LastStatus, ts.LastMessage, want)
				}
			}
			got := strings.Join(next(len(tt.recorded)), "\n")
			for _, tg := range st.Targets {
				if want, ok := tt.recorded[tg.ID]; ok && !strings.Contains(got, "failed "+tg.Name+": "+want) {
					t.Errorf("no notification for %s in %q", tg.Name, got)
				}
			}
		})
	}
}

func TestUnattendedRunNeverReclaimsATarget(t *testing.T) {
	_, rcloneErr := engine.Available()
	rclonetest.Require(t, rcloneErr)
	t.Setenv("TINES_STATE_DIR", t.TempDir())
	noInput(t)
	src, dst := t.TempDir(), t.TempDir()
	marker := `{"tool":"tines","version":1,"stream_id":"s1","stream_name":"s","target_id":"old"}`
	if err := os.WriteFile(filepath.Join(src, "a.txt"), []byte("A"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dst, engine.MarkerName), []byte(marker), 0o644); err != nil {
		t.Fatal(err)
	}
	cfg := config.New()
	cfg.Streams = []config.Stream{{ID: "s1", Name: "s", Source: config.Endpoint{Kind: "local", Spec: src}, Settings: config.DefaultSettings(),
		Targets: []config.Target{{ID: "t1", Name: "one", Endpoint: config.Endpoint{Kind: "local", Spec: dst}}}}}
	store, err := state.Open()
	if err != nil {
		t.Fatal(err)
	}

	err = cmdRun(&runner.Env{Cfg: cfg, State: store}, []string{"s", "--yes", "--init-targets", "--allow-mass-delete"})

	if err == nil || !strings.Contains(err.Error(), "1 skipped") {
		t.Fatalf("error %v, want the target to be skipped", err)
	}
	if b, err := os.ReadFile(filepath.Join(dst, engine.MarkerName)); err != nil || string(b) != marker {
		t.Errorf("marker changed: %q, %v", b, err)
	}
	if _, err := os.Stat(filepath.Join(dst, "a.txt")); !os.IsNotExist(err) {
		t.Errorf("file was written to the target: %v", err)
	}
	if ts, _ := store.Get("s1", "t1"); !strings.HasPrefix(ts.LastMessage, "blocked: not confirmed: ") {
		t.Errorf("recorded %q %q", ts.LastStatus, ts.LastMessage)
	}
}

func TestUnattendedFillRunThatCannotTrashOutdatedCopiesFails(t *testing.T) {
	_, rcloneErr := engine.Available()
	rclonetest.Require(t, rcloneErr)
	t.Setenv("TINES_STATE_DIR", t.TempDir())
	noInput(t)
	notify, next := notifications(t)
	src, one, two := t.TempDir(), t.TempDir(), t.TempDir()
	write := func(path, content string) {
		t.Helper()
		if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	// two holds the current version, so the outdated copy on one is moved to trash
	write(filepath.Join(src, "a.txt"), "current")
	write(filepath.Join(two, "a.txt"), "current")
	write(filepath.Join(one, "a.txt"), "old")
	mtime := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	for _, dir := range []string{src, two} {
		if err := os.Chtimes(filepath.Join(dir, "a.txt"), mtime, mtime); err != nil {
			t.Fatal(err)
		}
	}
	write(filepath.Join(one, engine.MarkerName), `{"tool":"tines","version":1,"stream_id":"s1","target_id":"t1"}`)
	write(filepath.Join(two, engine.MarkerName), `{"tool":"tines","version":1,"stream_id":"s1","target_id":"t2"}`)
	write(filepath.Join(one, engine.TrashDir), "a file where the trash folder belongs")

	local := func(p string) config.Endpoint { return config.Endpoint{Kind: "local", Spec: p} }
	st := config.Stream{ID: "s1", Name: "s", Source: local(src), Settings: config.DefaultSettings(),
		Targets: []config.Target{{ID: "t1", Name: "one", Endpoint: local(one)}, {ID: "t2", Name: "two", Endpoint: local(two)}}}
	st.Settings.Fill, st.Settings.NotifyCommand = true, notify
	cfg := config.New()
	cfg.Streams = []config.Stream{st}
	store, err := state.Open()
	if err != nil {
		t.Fatal(err)
	}

	err = cmdRun(&runner.Env{Cfg: cfg, State: store}, []string{"s", "--yes"})

	const want = "could not move outdated copies to trash"
	if err == nil || !strings.Contains(err.Error(), want) {
		t.Fatalf("error %v, want one containing %q", err, want)
	}
	if ts, _ := store.Get("s1", "t1"); ts.LastStatus != "failed" || !strings.HasPrefix(ts.LastMessage, want) {
		t.Errorf("one: recorded %q %q, want failed %q...", ts.LastStatus, ts.LastMessage, want)
	}
	if ts, _ := store.Get("s1", "t2"); ts.LastStatus != "ok" {
		t.Errorf("two: recorded %q %q, want ok", ts.LastStatus, ts.LastMessage)
	}
	if got := next(1)[0]; !strings.HasPrefix(got, "failed one: "+want) {
		t.Errorf("notification %q, want failed one: %q...", got, want)
	}
}

func TestImportDoesNotReplaceConfigData(t *testing.T) {
	registered := func(name string) *config.Config {
		c := config.New()
		c.Targets = []config.Target{{ID: name, Name: name, Endpoint: config.Endpoint{Kind: "local", Spec: "/" + name}}}
		return c
	}
	tests := []struct {
		name      string
		args      []string
		meanwhile bool // another process saves after tines has loaded the config
		wantErr   string
		want      string // target registered afterwards
	}{
		{name: "targets but no streams", wantErr: "use --force", want: "old"},
		{name: "targets but no streams, forced", args: []string{"--force"}, want: "new"},
		{name: "changed while importing", args: []string{"--force"}, meanwhile: true, wantErr: "changed on disk", want: "other"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			d := t.TempDir()
			path, src := filepath.Join(d, "config.yaml"), filepath.Join(d, "import.yaml")
			if err := registered("old").Save(path); err != nil {
				t.Fatal(err)
			}
			if err := registered("new").Save(src); err != nil {
				t.Fatal(err)
			}
			cfg, err := config.Load(path)
			if err != nil {
				t.Fatal(err)
			}
			if tt.meanwhile {
				if err := registered("other").Save(path); err != nil {
					t.Fatal(err)
				}
			}
			err = cmdImport(&runner.Env{Cfg: cfg, CfgPath: path}, append([]string{src}, tt.args...))
			if tt.wantErr == "" && err != nil {
				t.Fatal(err)
			}
			if tt.wantErr != "" && (err == nil || !strings.Contains(err.Error(), tt.wantErr)) {
				t.Fatalf("import = %v, want an error containing %q", err, tt.wantErr)
			}
			got, err := config.Load(path)
			if err != nil {
				t.Fatal(err)
			}
			if len(got.Targets) != 1 || got.Targets[0].Name != tt.want {
				t.Fatalf("targets = %+v, want %q", got.Targets, tt.want)
			}
		})
	}
}

func TestImportNotifyCommands(t *testing.T) {
	const imported = `version: 1
defaults:
  notify_command: echo default
targets:
  - {id: t1, name: disk, kind: local, spec: /nowhere/target}
streams:
  - {id: s1, name: photos, source: {kind: local, spec: /nowhere/source}, targets: [t1], settings: {notify_command: echo stream}}
`
	tests := []struct {
		name, answer        string
		wantDefault, wantSt string
	}{
		{name: "confirmed", answer: "y\n", wantDefault: "echo default", wantSt: "echo stream"},
		{name: "declined", answer: "n\n"},
		{name: "enter declines", answer: "\n"},
		{name: "no input declines", answer: ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dir := t.TempDir()
			file := filepath.Join(dir, "in.yaml")
			if err := os.WriteFile(file, []byte(imported), 0o600); err != nil {
				t.Fatal(err)
			}
			env := &runner.Env{Cfg: config.New(), CfgPath: filepath.Join(dir, "config.yaml")}
			out := withStdio(t, tt.answer, func() {
				if err := cmdImport(env, []string{file}); err != nil {
					t.Error(err)
				}
			})
			for _, cmd := range []string{`"echo default"`, `"echo stream"`} {
				if !strings.Contains(out, cmd) {
					t.Errorf("%s not shown in %q", cmd, out)
				}
			}
			c, err := config.Load(env.CfgPath)
			if err != nil {
				t.Fatal(err)
			}
			if got := c.Defaults.NotifyCommand; got != tt.wantDefault {
				t.Errorf("default notify_command = %q, want %q", got, tt.wantDefault)
			}
			if got := c.Streams[0].Settings.NotifyCommand; got != tt.wantSt {
				t.Errorf("stream notify_command = %q, want %q", got, tt.wantSt)
			}
		})
	}
}

// withStdio runs f with input as stdin and returns what it printed.
func withStdio(t *testing.T, input string, f func()) string {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "in"), []byte(input), 0o600); err != nil {
		t.Fatal(err)
	}
	in, err := os.Open(filepath.Join(dir, "in"))
	if err != nil {
		t.Fatal(err)
	}
	defer in.Close()
	out, err := os.Create(filepath.Join(dir, "out"))
	if err != nil {
		t.Fatal(err)
	}
	defer out.Close()
	stdin, stdout := os.Stdin, os.Stdout
	defer func() { os.Stdin, os.Stdout = stdin, stdout }()
	os.Stdin, os.Stdout = in, out
	f()
	b, err := os.ReadFile(out.Name())
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}
