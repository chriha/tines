package runner

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/chriha/tines/internal/config"
	"github.com/chriha/tines/internal/engine"
	"github.com/chriha/tines/internal/rclonetest"
	"github.com/chriha/tines/internal/state"
)

func setup(t *testing.T) (*Env, config.Stream, string, string) {
	t.Helper()
	_, rcloneErr := engine.Available()
	rclonetest.Require(t, rcloneErr)
	t.Setenv("TINES_STATE_DIR", t.TempDir())
	d := t.TempDir()
	src, dst := filepath.Join(d, "src"), filepath.Join(d, "dst")
	_ = os.MkdirAll(src, 0o755)
	_ = os.MkdirAll(dst, 0o755)
	st := config.Stream{ID: "s1", Name: "t", Source: config.Endpoint{Kind: "local", Spec: src},
		Targets:  []config.Target{{ID: "t1", Name: "one", Endpoint: config.Endpoint{Kind: "local", Spec: dst}}},
		Settings: config.DefaultSettings()}
	cfg := config.New()
	cfg.Streams = []config.Stream{st}
	ss, _ := state.Open()
	return &Env{Cfg: cfg, State: ss}, st, src, dst
}

func write(t *testing.T, p, s string) {
	t.Helper()
	if err := os.WriteFile(p, []byte(s), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestForeignTargetNeedsAdoptAndTrashKeepsFiles(t *testing.T) {
	env, st, src, dst := setup(t)
	ctx := context.Background()
	write(t, filepath.Join(src, "a.txt"), "A")
	write(t, filepath.Join(dst, "precious.txt"), "keep me")

	p := env.Prepare(ctx, st, st.Targets[0], env.CheckSource(ctx, st))
	if !p.Runnable() || len(p.Needs) == 0 || p.Needs[0].Kind != NeedAdopt {
		t.Fatalf("foreign dir must require adopt confirmation: %+v", p)
	}
	if res := env.Execute(ctx, p, nil); !res.OK {
		t.Fatal(res.Message)
	}
	// the foreign file must be in trash, not gone
	matches, _ := filepath.Glob(filepath.Join(dst, engine.TrashDir, "*", "precious.txt"))
	if len(matches) != 1 {
		t.Fatalf("precious.txt not preserved in trash: %v", matches)
	}
}

func TestMarkerBelongingToOtherStreamBlocks(t *testing.T) {
	env, st, src, dst := setup(t)
	ctx := context.Background()
	write(t, filepath.Join(src, "a.txt"), "A")
	write(t, filepath.Join(dst, engine.MarkerName), `{"tool":"tines","version":1,"stream_id":"OTHER","stream_name":"other","target_id":"x"}`)
	p := env.Prepare(ctx, st, st.Targets[0], env.CheckSource(ctx, st))
	if p.Runnable() {
		t.Fatal("target owned by another stream must be blocked")
	}
}

func TestMarkerOfReAddedStreamOrTargetOffersReclaim(t *testing.T) {
	tests := []struct {
		name                       string
		streamID, streamName, tgID string // what the marker on target "one" says
		reclaim                    bool
	}{
		{"target re-added", "s1", "t", "old", true},
		{"target re-added after the stream was renamed", "s1", "before", "old", true},
		{"stream recreated under the same name", "old", "T", "t1", true},
		{"stream and target recreated", "old", "t", "old", true},
		{"other stream", "old", "other", "t1", false},
		{"another target of this stream", "s1", "t", "t2", false},
		{"another configured stream of the same name", "s2", "t", "old", false},
		{"target of another configured stream", "old", "t", "t3", false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			env, st, src, dst := setup(t)
			ctx := context.Background()
			write(t, filepath.Join(src, "a.txt"), "A")
			local := func(id string) config.Target {
				return config.Target{ID: id, Name: id, Endpoint: config.Endpoint{Kind: "local", Spec: t.TempDir()}}
			}
			st.Targets = append(st.Targets, local("t2"))
			env.Cfg.Streams = []config.Stream{st, {ID: "s2", Name: "t", Targets: []config.Target{local("t3")}}}
			write(t, filepath.Join(dst, engine.MarkerName), fmt.Sprintf(`{"tool":"tines","version":1,"stream_id":%q,"stream_name":%q,"target_id":%q}`,
				tc.streamID, tc.streamName, tc.tgID))

			p := env.Prepare(ctx, st, st.Targets[0], env.CheckSource(ctx, st))

			if !tc.reclaim {
				if p.Runnable() || len(p.Needs) != 0 {
					t.Fatalf("want a block without confirmations, got blocks %v, needs %+v", p.Blocks, p.Needs)
				}
				return
			}
			if !p.Runnable() || len(p.Needs) != 1 || p.Needs[0].Expect != "reclaim" {
				t.Fatalf("want one reclaim confirmation, got blocks %v, needs %+v", p.Blocks, p.Needs)
			}
			for _, part := range []string{fmt.Sprintf("%q", tc.streamName), tc.tgID} {
				if !strings.Contains(p.Needs[0].Prompt, part) {
					t.Errorf("prompt does not name %s: %q", part, p.Needs[0].Prompt)
				}
			}
		})
	}
}

func TestReclaimedTargetBelongsToTheStreamAfterTheRun(t *testing.T) {
	env, st, src, dst := setup(t)
	ctx := context.Background()
	write(t, filepath.Join(src, "a.txt"), "A")
	write(t, filepath.Join(dst, engine.MarkerName), `{"tool":"tines","version":1,"stream_id":"s1","stream_name":"t","target_id":"old"}`)

	if res := env.Execute(ctx, env.Prepare(ctx, st, st.Targets[0], env.CheckSource(ctx, st)), nil); !res.OK {
		t.Fatal(res.Message)
	}

	p := env.Prepare(ctx, st, st.Targets[0], env.CheckSource(ctx, st))
	if !p.Runnable() || len(p.Needs) != 0 {
		t.Fatalf("want no confirmation left, got blocks %v, needs %+v", p.Blocks, p.Needs)
	}
}

func TestEmptySourceAndMassDeleteNeedConfirmation(t *testing.T) {
	env, st, src, dst := setup(t)
	ctx := context.Background()
	for i := 0; i < 30; i++ {
		write(t, filepath.Join(src, string(rune('a'+i%26))+string(rune('a'+i/26))+".txt"), "x")
	}
	p := env.Prepare(ctx, st, st.Targets[0], env.CheckSource(ctx, st))
	for _, n := range p.Needs {
		_ = n
	}
	if res := env.Execute(ctx, p, nil); !res.OK {
		t.Fatal(res.Message)
	}
	// wipe the source: everything on the target would be trashed
	_ = os.RemoveAll(src)
	_ = os.MkdirAll(src, 0o755)
	p = env.Prepare(ctx, st, st.Targets[0], env.CheckSource(ctx, st))
	kinds := map[NeedKind]bool{}
	for _, n := range p.Needs {
		kinds[n.Kind] = true
	}
	if !kinds[NeedEmptySource] || !kinds[NeedMassDelete] {
		t.Fatalf("expected empty-source and mass-delete confirmations, got %+v", p.Needs)
	}
	_ = dst
}

func TestMassDeleteTripwire(t *testing.T) {
	cases := []struct {
		name          string
		limit         int
		trashed, size int
		want          bool
	}{
		{name: "above the limit", limit: 20, trashed: 30, size: 100, want: true},
		{name: "at the limit", limit: 20, trashed: 20, size: 100},
		{name: "10 files never ask, even if they are the whole target", limit: 20, trashed: 10, size: 10},
		{name: "11 files ask", limit: 20, trashed: 11, size: 11, want: true},
		{name: "unknown size asks", limit: 20, trashed: 30, want: true},
		{name: "unknown size asks below the floor", limit: 20, trashed: 1, want: true},
		{name: "unknown size with nothing to trash", limit: 20},
		{name: "tripwire off", trashed: 30},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			p := &Prepared{DestSize: engine.SizeInfo{Count: int64(c.size)}}
			p.Stream.Settings.MaxDeletePercent = c.limit
			p.checkMassDelete(c.trashed)
			if got := len(p.Needs) == 1 && p.Needs[0].Kind == NeedMassDelete; got != c.want {
				t.Errorf("confirmation required = %v, want %v (needs %+v)", got, c.want, p.Needs)
			}
		})
	}
}

func TestUnreadableTargetSizeNeedsMassDeleteConfirmation(t *testing.T) {
	env, st, src, dst := setup(t)
	ctx := context.Background()
	write(t, filepath.Join(src, "a.txt"), "A")
	write(t, filepath.Join(dst, "old.txt"), "O")
	info := env.CheckSource(ctx, st)

	// an rclone that fails only for "size", as a slow share timing out would
	real, err := exec.LookPath(engine.Bin())
	if err != nil {
		t.Fatal(err)
	}
	fake := filepath.Join(t.TempDir(), "rclone")
	script := "#!/bin/sh\nif [ \"$1\" = size ]; then echo 'i/o timeout' >&2; exit 1; fi\nexec '" + real + "' \"$@\"\n"
	if err := os.WriteFile(fake, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("TINES_RCLONE", fake)

	p := env.Prepare(ctx, st, st.Targets[0], info)
	if !slices.ContainsFunc(p.Needs, func(n Need) bool { return n.Kind == NeedMassDelete }) {
		t.Fatalf("expected a mass-delete confirmation, got needs %+v, blocks %v", p.Needs, p.Blocks)
	}
	if !slices.ContainsFunc(p.Warnings, func(w string) bool { return strings.Contains(w, "i/o timeout") }) {
		t.Errorf("warnings must say why the size is unknown: %v", p.Warnings)
	}
}

func TestOverlapBlocked(t *testing.T) {
	env, st, src, _ := setup(t)
	write(t, filepath.Join(src, "a"), "1")
	st.Targets[0].Spec = filepath.Join(src, "inside")
	p := env.Prepare(context.Background(), st, st.Targets[0], env.CheckSource(context.Background(), st))
	if p.Runnable() {
		t.Fatal("nested target must be blocked")
	}
}

func TestNotEnoughSpaceBlocks(t *testing.T) {
	env, st, src, _ := setup(t)
	write(t, filepath.Join(src, "a.txt"), "hello")
	p := &Prepared{Stream: st, Target: st.Targets[0], Plan: engine.Plan{Copies: 1, Bytes: 1 << 60}}
	env.checkSpace(context.Background(), st.Targets[0], p)
	if p.Runnable() {
		t.Fatal("a plan larger than the free space must be blocked")
	}
	p = &Prepared{Stream: st, Target: st.Targets[0], Plan: engine.Plan{Copies: 1, Bytes: 5}}
	env.checkSpace(context.Background(), st.Targets[0], p)
	if !p.Runnable() {
		t.Fatalf("small plan must fit: %v", p.Blocks)
	}
}

func TestPreviewRowsMarkSyncedAndExcluded(t *testing.T) {
	env, st, src, dst := setup(t)
	st.Settings.Excludes = []string{"*.tmp"}
	write(t, filepath.Join(src, "a.txt"), "A")
	write(t, filepath.Join(src, "b.txt"), "B")
	write(t, filepath.Join(src, "skip.tmp"), "T")
	write(t, filepath.Join(src, ".DS_Store"), "S")
	write(t, filepath.Join(dst, "b.txt"), "B")
	write(t, filepath.Join(dst, "old.txt"), "O")
	if err := os.Chtimes(filepath.Join(dst, "b.txt"), fileTime(t, filepath.Join(src, "b.txt")), fileTime(t, filepath.Join(src, "b.txt"))); err != nil {
		t.Fatal(err)
	}

	pv := env.BuildPreview(context.Background(), st)
	if pv.SourceErr != "" || !pv.Targets[0].Compare {
		t.Fatalf("preview failed: %+v", pv)
	}
	got := map[string]RowState{}
	for _, r := range pv.Rows(0) {
		got[r.Path] = r.State
	}
	want := map[string]RowState{"a.txt": RowNew, "b.txt": RowSame, "old.txt": RowTrash, "skip.tmp": RowExclRule, ".DS_Store": RowExclSys}
	for p, w := range want {
		if got[p] != w {
			t.Errorf("%s: got %v want %v", p, got[p], w)
		}
	}
	if s := Summarize(pv.Rows(0)); s.New != 1 || s.Trash != 1 || s.Excluded != 2 {
		t.Errorf("bad summary %+v", s)
	}
}

func fileTime(t *testing.T, p string) time.Time {
	t.Helper()
	fi, err := os.Stat(p)
	if err != nil {
		t.Fatal(err)
	}
	return fi.ModTime()
}

func TestCheckOfUnpluggedVolumeStaysUnknown(t *testing.T) {
	env, st, src, _ := setup(t)
	write(t, filepath.Join(src, "a.txt"), "A")
	gone := config.Target{ID: "g", Name: "gone", Endpoint: config.Endpoint{Kind: "local", Spec: "/Volumes/tines-test-unplugged/bak"}}
	if _, err := env.Check(context.Background(), st, gone); err == nil {
		t.Fatal("check against an unmounted volume must fail instead of reporting files behind")
	}
	if ts, _ := env.State.Get(st.ID, "g"); ts.Behind != -1 || !ts.CheckedAt.IsZero() {
		t.Fatalf("sync state must stay unknown: %+v", ts)
	}
}

func TestVerifyOfUnpluggedVolumeStoresNoResult(t *testing.T) {
	tests := []struct {
		name string
		fill bool
	}{
		{"mirror", false},
		{"fill", true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			env, st, src, _ := setup(t)
			write(t, filepath.Join(src, "a.txt"), "A")
			gone := config.Target{ID: "g", Name: "gone", Endpoint: config.Endpoint{Kind: "local", Spec: "/Volumes/tines-test-unplugged/bak"}}
			st.Targets = []config.Target{gone}
			st.Settings.Fill = tc.fill

			_, err := env.Verify(context.Background(), st, gone)

			if err == nil || !strings.Contains(err.Error(), "is not mounted") {
				t.Fatalf("want a not mounted error, got %v", err)
			}
			if ts, _ := env.State.Get(st.ID, gone.ID); !ts.LastVerify.IsZero() {
				t.Fatalf("no verify result may be stored: %+v", ts)
			}
		})
	}
}

func TestASuccessfulRunRecordsTheBackupSize(t *testing.T) {
	env, st, src, _ := setup(t)
	ctx := context.Background()
	write(t, filepath.Join(src, "a.txt"), "12345")
	write(t, filepath.Join(src, "b.txt"), "678")

	p := env.Prepare(ctx, st, st.Targets[0], env.CheckSource(ctx, st))
	if res := env.Execute(ctx, p, nil); !res.OK {
		t.Fatal(res.Message)
	}
	ts, _ := env.State.Get(st.ID, st.Targets[0].ID)
	if len(ts.Sizes) != 1 || ts.Sizes[0].Bytes != 8 {
		t.Errorf("sizes %+v", ts.Sizes)
	}
}

func TestMarkerReadErrorDecidesWhetherTargetIsUnclaimed(t *testing.T) {
	tests := []struct {
		name    string
		code    int
		blocked bool
	}{
		{"generic error", 1, true},
		{"temporary error", 5, true},
		{"fatal error", 7, true},
		{"directory not found", engine.CodeDirNotFound, false},
		{"file not found", engine.CodeFileNotFound, false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			env, st, src, _ := setup(t)
			ctx := context.Background()
			write(t, filepath.Join(src, "a.txt"), "A")
			failMarkerRead(t, tc.code)

			p := env.Prepare(ctx, st, st.Targets[0], env.CheckSource(ctx, st))

			if p.Runnable() == tc.blocked {
				t.Fatalf("blocked = %v, want %v (blocks: %v)", !p.Runnable(), tc.blocked, p.Blocks)
			}
			if tc.blocked && len(p.Needs) != 0 {
				t.Fatalf("a blocked target must not offer init or adopt: %+v", p.Needs)
			}
		})
	}
}

// failMarkerRead fails every "cat" with the given exit code.
func failMarkerRead(t *testing.T, code int) {
	t.Helper()
	fakeRclone(t, fmt.Sprintf(`[ "$1" = cat ] && exit %d`, code))
}

func TestExecuteRefusesWhatChangedSinceThePlan(t *testing.T) {
	tests := []struct {
		name   string
		change func(t *testing.T, src, dst string)
		ok     bool
	}{
		{"nothing changed", func(*testing.T, string, string) {}, true},
		{"a planned file grew", func(t *testing.T, src, _ string) {
			write(t, filepath.Join(src, "new.txt"), "longer than planned")
		}, true},
		{"a file appeared in the source", func(t *testing.T, src, _ string) {
			write(t, filepath.Join(src, "later.txt"), "L")
		}, true},
		{"a file on the target would now be overwritten", func(t *testing.T, src, _ string) {
			write(t, filepath.Join(src, "a.txt"), "changed")
		}, false},
		{"drive swapped for an unclaimed one", func(t *testing.T, _, dst string) {
			if err := os.Remove(filepath.Join(dst, engine.MarkerName)); err != nil {
				t.Fatal(err)
			}
		}, false},
		{"drive swapped for another backup", func(t *testing.T, _, dst string) {
			write(t, filepath.Join(dst, engine.MarkerName), `{"tool":"tines","stream_id":"OTHER","stream_name":"other","target_id":"x"}`)
		}, false},
		{"a source file disappeared", func(t *testing.T, src, _ string) {
			if err := os.Remove(filepath.Join(src, "a.txt")); err != nil {
				t.Fatal(err)
			}
		}, false},
		{"a file appeared on the target", func(t *testing.T, _, dst string) {
			write(t, filepath.Join(dst, "foreign.txt"), "F")
		}, false},
		{"the source disappeared", func(t *testing.T, src, _ string) {
			if err := os.RemoveAll(src); err != nil {
				t.Fatal(err)
			}
		}, false},
	}
	for _, fill := range []bool{false, true} {
		for _, tc := range tests {
			t.Run(fmt.Sprintf("%s fill=%v", tc.name, fill), func(t *testing.T) {
				env, st, src, dst := setup(t)
				if fill {
					rclonetest.Require(t, engine.CheckFileLists())
				}
				st.Settings.Fill = fill
				ctx := context.Background()
				write(t, filepath.Join(src, "a.txt"), "A")
				first := env.PrepareAll(ctx, st, env.CheckSource(ctx, st))[0]
				if res := env.Execute(ctx, first, nil); !res.OK {
					t.Fatal(res.Message)
				}
				write(t, filepath.Join(src, "new.txt"), "N")
				p := env.PrepareAll(ctx, st, env.CheckSource(ctx, st))[0]
				tc.change(t, src, dst)

				res := env.Execute(ctx, p, nil)

				_, err := os.Stat(filepath.Join(dst, "new.txt"))
				if res.OK != tc.ok || (err == nil) != tc.ok {
					t.Fatalf("ok = %v (%s), synced = %v, want %v", res.OK, res.Message, err == nil, tc.ok)
				}
			})
		}
	}
}

func TestExecuteOfACancelledRunSaysSo(t *testing.T) {
	env, st, src, _ := setup(t)
	ctx, cancel := context.WithCancel(context.Background())
	write(t, filepath.Join(src, "a.txt"), "A")
	p := env.Prepare(ctx, st, st.Targets[0], env.CheckSource(ctx, st))
	cancel()

	if res := env.Execute(ctx, p, nil); res.OK || res.Message != "cancelled" {
		t.Fatalf("ok = %v, message = %q", res.OK, res.Message)
	}
}

func TestExecuteLeavesTheStateOfOtherTargetsAlone(t *testing.T) {
	env, st, src, _ := setup(t)
	rclonetest.Require(t, engine.CheckFileLists())
	st.Settings.Fill = true
	st.Targets = append(st.Targets, config.Target{ID: "t2", Name: "two", Endpoint: config.Endpoint{Kind: "local", Spec: t.TempDir()}})
	ctx := context.Background()
	write(t, filepath.Join(src, "a.txt"), "A")
	ps := env.PrepareAll(ctx, st, env.CheckSource(ctx, st))
	if res := env.Execute(ctx, ps[0], nil); !res.OK {
		t.Fatal(res.Message)
	}
	before, _ := env.State.Get(st.ID, "t1")

	if res := env.Execute(ctx, ps[1], nil); !res.OK {
		t.Fatal(res.Message)
	}

	if after, _ := env.State.Get(st.ID, "t1"); !after.CheckedAt.Equal(before.CheckedAt) {
		t.Fatalf("state of the first target changed: %v -> %v", before.CheckedAt, after.CheckedAt)
	}
}

func TestFailedCheckForgetsEarlierResult(t *testing.T) {
	for _, fill := range []bool{false, true} {
		t.Run(fmt.Sprintf("fill %v", fill), func(t *testing.T) {
			env, st, src, _ := setup(t)
			st.Settings.Fill = fill
			write(t, filepath.Join(src, "a.txt"), "A")
			if _, err := env.Check(context.Background(), st, st.Targets[0]); err != nil {
				t.Fatal(err)
			}
			if err := os.RemoveAll(src); err != nil {
				t.Fatal(err)
			}
			if _, err := env.Check(context.Background(), st, st.Targets[0]); err == nil {
				t.Fatal("check without a source must fail")
			}
			if ts, _ := env.State.Get(st.ID, st.Targets[0].ID); ts.Behind != -1 || !ts.CheckedAt.IsZero() || ts.BehindBytes != 0 {
				t.Errorf("sync state must be unknown: %+v", ts)
			}
		})
	}
}

func TestFailedPrepareForgetsEarlierResult(t *testing.T) {
	for _, fill := range []bool{false, true} {
		t.Run(fmt.Sprintf("fill %v", fill), func(t *testing.T) {
			env, st, src, dst := setup(t)
			st.Settings.Fill = fill
			ctx := context.Background()
			// Fill mode only dry runs files that are on both sides.
			write(t, filepath.Join(src, "a.txt"), "A")
			write(t, filepath.Join(dst, "a.txt"), "A")
			if _, err := env.Check(ctx, st, st.Targets[0]); err != nil {
				t.Fatal(err)
			}
			fakeRclone(t, `case " $* " in *" --dry-run "*) exit 1;; esac`)

			p := env.PrepareAll(ctx, st, env.CheckSource(ctx, st))[0]

			if p.Runnable() {
				t.Fatal("prepare with a failing dry run must be blocked")
			}
			if ts, _ := env.State.Get(st.ID, st.Targets[0].ID); ts.Behind != -1 || !ts.CheckedAt.IsZero() || ts.BehindBytes != 0 {
				t.Errorf("sync state must be unknown: %+v", ts)
			}
		})
	}
}
