package main

import (
	"os"
	"os/signal"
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

// promptEnv is a stream "s" with two unclaimed targets, so that a run asks for
// a confirmation per target and a final one.
func promptEnv(t *testing.T) *runner.Env {
	t.Helper()
	_, rcloneErr := engine.Available()
	rclonetest.Require(t, rcloneErr)
	t.Setenv("TINES_STATE_DIR", t.TempDir())
	d := t.TempDir()
	local := func(name string) config.Endpoint {
		p := filepath.Join(d, name)
		if err := os.MkdirAll(p, 0o755); err != nil {
			t.Fatal(err)
		}
		return config.Endpoint{Kind: "local", Spec: p}
	}
	cfg := config.New()
	cfg.Streams = []config.Stream{{ID: "s1", Name: "s", Source: local("src"), Settings: config.DefaultSettings(),
		Targets: []config.Target{{ID: "t1", Name: "one", Endpoint: local("one")}, {ID: "t2", Name: "two", Endpoint: local("two")}}}}
	if err := os.WriteFile(filepath.Join(cfg.Streams[0].Source.Spec, "a.txt"), []byte("A"), 0o644); err != nil {
		t.Fatal(err)
	}
	store, err := state.Open()
	if err != nil {
		t.Fatal(err)
	}
	return &runner.Env{Cfg: cfg, State: store}
}

// pipeStdin replaces stdin with a pipe and returns its writing end.
func pipeStdin(t *testing.T) *os.File {
	t.Helper()
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	old := os.Stdin
	os.Stdin = r
	t.Cleanup(func() { os.Stdin = old; w.Close(); r.Close() })
	return w
}

func TestRunReadsPipedAnswersToEveryPrompt(t *testing.T) {
	env := promptEnv(t)
	in := pipeStdin(t)
	if _, err := in.WriteString("init\ninit\ny\n"); err != nil {
		t.Fatal(err)
	}
	in.Close()

	if err := cmdRun(env, []string{"s"}); err != nil {
		t.Fatal(err)
	}

	for _, tg := range env.Cfg.Streams[0].Targets {
		if _, err := os.Stat(filepath.Join(tg.Spec, "a.txt")); err != nil {
			t.Errorf("%s was not backed up: %v", tg.Name, err)
		}
	}
}

func TestSignalAtAPromptEndsTheRun(t *testing.T) {
	tests := []struct {
		name string
		sig  syscall.Signal
	}{
		{"ctrl+c", syscall.SIGINT},
		{"kill", syscall.SIGTERM},
		{"terminal closed", syscall.SIGHUP},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if signal.Ignored(tt.sig) {
				t.Skip("signal is ignored in this environment")
			}
			// a signal the command does not handle must not kill the tests
			guard := make(chan os.Signal, 1)
			signal.Notify(guard, tt.sig)
			t.Cleanup(func() { signal.Stop(guard) })
			env := promptEnv(t)
			in := pipeStdin(t)
			r, w, err := os.Pipe()
			if err != nil {
				t.Fatal(err)
			}
			old := os.Stdout
			os.Stdout = w
			t.Cleanup(func() { os.Stdout = old; w.Close(); r.Close() })
			prompted := make(chan struct{})
			go func() {
				var out strings.Builder
				buf, seen := make([]byte, 256), false
				for {
					n, err := r.Read(buf)
					out.Write(buf[:n])
					if !seen && strings.Contains(out.String(), "to confirm") {
						seen = true
						close(prompted)
					}
					if err != nil {
						return
					}
				}
			}()
			result := make(chan error, 1)
			go func() { result <- cmdRun(env, []string{"s"}) }()
			select {
			case <-prompted:
			case err := <-result:
				t.Fatalf("run ended before a prompt: %v", err)
			}

			if err := syscall.Kill(os.Getpid(), tt.sig); err != nil {
				t.Fatal(err)
			}

			select {
			case err := <-result:
				if err == nil || !strings.Contains(err.Error(), "interrupted") {
					t.Errorf("error %v, want interrupted", err)
				}
			case <-time.After(10 * time.Second): // only reached when the test fails
				in.Close() // end of input answers the prompts that are left
				<-result
				t.Fatal("the prompt did not react to the signal")
			}
			for _, tg := range env.Cfg.Streams[0].Targets {
				if ts, _ := env.State.Get("s1", tg.ID); ts.LastStatus != "" {
					t.Errorf("%s: recorded %q %q, want nothing", tg.Name, ts.LastStatus, ts.LastMessage)
				}
			}
		})
	}
}

func TestStatusRejectsAnUnknownStream(t *testing.T) {
	cfg := config.New()
	cfg.Streams = []config.Stream{{ID: "s1", Name: "Photos"}}

	err := cmdStatus(&runner.Env{Cfg: cfg}, []string{"Phtos"})

	if err == nil || !strings.Contains(err.Error(), `no stream named "Phtos"`) {
		t.Errorf("error %v, want no stream named", err)
	}
}
