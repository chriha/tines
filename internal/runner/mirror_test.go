package runner

import (
	"context"
	"path/filepath"
	"sync"
	"testing"

	"github.com/chriha/tines/internal/config"
	"github.com/chriha/tines/internal/engine"
)

// twoTargets prepares a stream that mirrors its config into two targets.
func twoTargets(t *testing.T) (*Env, []*Prepared) {
	t.Helper()
	env, st, src, _ := setup(t)
	write(t, filepath.Join(src, "a.txt"), "A")
	st.Targets = append(st.Targets, config.Target{ID: "t2", Name: "two", Endpoint: config.Endpoint{Kind: "local", Spec: t.TempDir()}})
	st.Settings.MirrorConfig = true
	env.Cfg.Streams[0] = st
	env.Cfg.Normalize()
	ctx := context.Background()
	return env, env.PrepareAll(ctx, st, env.CheckSource(ctx, st))
}

func executeAll(t *testing.T, env *Env, ps []*Prepared) {
	t.Helper()
	var wg sync.WaitGroup
	for _, p := range ps {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if res := env.Execute(context.Background(), p, nil); !res.OK || len(res.Warnings) > 0 {
				t.Errorf("%s: %s %v", p.Target.Name, res.Message, res.Warnings)
			}
		}()
	}
	wg.Wait()
}

func mirrored(t *testing.T, target config.Target) *config.Config {
	t.Helper()
	b, err := engine.ReadFile(context.Background(), engine.Join(target.Spec, engine.MetaDir+"/config.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	c, err := config.Parse(b)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

// Meaningful under -race: both runs mirror the same config at once.
func TestTwoTargetsMirrorTheConfigConcurrently(t *testing.T) {
	env, ps := twoTargets(t)
	executeAll(t, env, ps)
	for _, p := range ps {
		if got := mirrored(t, p.Target); len(got.Targets) != 2 {
			t.Errorf("%s: mirrored targets: %+v", p.Target.Name, got.Targets)
		}
	}
}

func TestConfigMirrorIsTheSnapshotTakenBeforeTheRun(t *testing.T) {
	env, ps := twoTargets(t)
	if err := env.SnapshotConfig(ps); err != nil {
		t.Fatal(err)
	}
	edited := make(chan struct{})
	go func() { // the UI edits the config while the targets sync
		defer close(edited)
		env.Cfg.Targets[0].Name = "renamed"
		env.Cfg.Resolve()
	}()
	executeAll(t, env, ps)
	<-edited
	for _, p := range ps {
		if got := mirrored(t, p.Target).Targets[0].Name; got != "one" {
			t.Errorf("%s: mirrored name %q, want the one from before the run", p.Target.Name, got)
		}
	}
}
