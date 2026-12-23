package runner

import (
	"context"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"testing"

	"github.com/chriha/tines/internal/config"
	"github.com/chriha/tines/internal/engine"
	"github.com/chriha/tines/internal/rclonetest"
)

func TestDistribute(t *testing.T) {
	const k = blockSize
	type d struct {
		have, stale []string
		room        int64 // in blocks, -1 = unknown
	}
	cases := []struct {
		name   string
		src    []string
		drives []d
		held   [][]string
		evict  [][]string
		lost   []int
		left   []string
	}{
		{name: "all fits on the first", src: []string{"a", "b"}, drives: []d{{room: 5}, {room: 5}},
			held: [][]string{{"a", "b"}, nil}, evict: [][]string{nil, nil}, lost: []int{0, 0}},
		{name: "rest goes to the next", src: []string{"a", "b", "c"}, drives: []d{{room: 2}, {room: 5}},
			held: [][]string{{"a", "b"}, {"c"}}, evict: [][]string{nil, nil}, lost: []int{0, 0}},
		{name: "stored files stay put", src: []string{"a", "b"}, drives: []d{{room: 5}, {have: []string{"b"}, room: 5}},
			held: [][]string{{"a"}, {"b"}}, evict: [][]string{nil, nil}, lost: []int{0, 0}},
		{name: "changed file that no longer fits moves on", src: []string{"a"}, drives: []d{{have: []string{"a"}, stale: []string{"a"}, room: 0}, {room: 5}},
			held: [][]string{nil, {"a"}}, evict: [][]string{{"a"}, nil}, lost: []int{0, 0}},
		{name: "identical copies are kept", src: []string{"a"}, drives: []d{{have: []string{"a"}}, {have: []string{"a"}}},
			held: [][]string{{"a"}, {"a"}}, evict: [][]string{nil, nil}, lost: []int{0, 0}},
		{name: "outdated copy goes when another is current", src: []string{"a"}, drives: []d{{have: []string{"a"}, stale: []string{"a"}, room: 5}, {have: []string{"a"}}},
			held: [][]string{nil, {"a"}}, evict: [][]string{{"a"}, nil}, lost: []int{0, 0}},
		{name: "deleted in the source", src: []string{"a"}, drives: []d{{have: []string{"a", "x"}}, {have: []string{"y"}}},
			held: [][]string{{"a"}, nil}, evict: [][]string{nil, nil}, lost: []int{1, 1}},
		{name: "all full keeps the old version", src: []string{"a", "b"}, drives: []d{{have: []string{"a"}, stale: []string{"a"}}, {}},
			held: [][]string{nil, nil}, evict: [][]string{nil, nil}, lost: []int{0, 0}, left: []string{"a", "b"}},
		{name: "unknown free space takes everything", src: []string{"a", "b"}, drives: []d{{room: -1}, {room: 5}},
			held: [][]string{{"a", "b"}, nil}, evict: [][]string{nil, nil}, lost: []int{0, 0}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			var src []engine.PreviewFile
			for _, p := range c.src {
				src = append(src, engine.PreviewFile{Path: p, Size: k})
			}
			var drives []*drive
			for _, x := range c.drives {
				dr := &drive{have: map[string]int64{}, stale: map[string]bool{}}
				for _, p := range x.have {
					dr.have[p] = k
				}
				for _, p := range x.stale {
					dr.stale[p] = true
				}
				if x.room >= 0 {
					room := x.room * k
					dr.room = &room
				}
				drives = append(drives, dr)
			}
			shares, left := distribute(src, drives)
			for i, s := range shares {
				var held []string
				for p := range s.held {
					held = append(held, p)
				}
				sort.Strings(held)
				if !reflect.DeepEqual(held, c.held[i]) || !reflect.DeepEqual(s.evict, c.evict[i]) || s.lost != c.lost[i] {
					t.Errorf("target %d: held %v evict %v lost %d", i, held, s.evict, s.lost)
				}
			}
			var l []string
			for _, f := range left {
				l = append(l, f.Path)
			}
			if !reflect.DeepEqual(l, c.left) {
				t.Errorf("left %v, want %v", l, c.left)
			}
		})
	}
}

func TestDistributeSharesTheRoomOfOneVolume(t *testing.T) {
	room := int64(blockSize)
	a, b := &drive{room: &room}, &drive{room: &room}
	_, left := distribute([]engine.PreviewFile{{Path: "a", Size: 1}, {Path: "b", Size: 1}}, []*drive{a, b})
	if len(left) != 1 {
		t.Fatalf("the volume has room for one file only, left %v", left)
	}
}

func TestShareRooms(t *testing.T) {
	dir := t.TempDir()
	local := func(p string) config.Endpoint { return config.Endpoint{Kind: "local", Spec: p} }
	cases := []struct {
		name   string
		a, b   string
		shared bool
	}{
		{name: "folders on one disk", a: filepath.Join(dir, "a"), b: filepath.Join(dir, "b"), shared: true},
		{name: "folder that does not exist yet", a: dir, b: filepath.Join(dir, "new", "sub"), shared: true},
		{name: "local and remote", a: dir, b: ":sftp,host='h':/x"},
		{name: "remotes are not detected", a: ":sftp,host='h':/a", b: ":sftp,host='h':/b"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			ra, rb := int64(1), int64(1)
			drives := []*drive{{room: &ra}, {room: &rb}}
			shareRooms([]config.Target{{Endpoint: local(c.a)}, {Endpoint: local(c.b)}}, drives)
			if got := drives[0].room == drives[1].room; got != c.shared {
				t.Errorf("shared = %v, want %v", got, c.shared)
			}
		})
	}
}

func TestPreviewMarksFilesThatFitOnNoTarget(t *testing.T) {
	env, st, src, a, _ := fillSetup(t)
	write(t, filepath.Join(src, "small.txt"), "S")
	write(t, filepath.Join(src, "huge.bin"), "v2")
	write(t, filepath.Join(a, "huge.bin"), "v1") // an outdated copy that cannot be updated
	// sparse: larger than any test disk, but takes no space
	if err := os.Truncate(filepath.Join(src, "huge.bin"), 1<<43); err != nil {
		t.Fatal(err)
	}

	pv := env.BuildPreview(context.Background(), st)

	for i, want := range []map[string]RowState{
		{"huge.bin": RowNoRoom, "small.txt": RowNew},
		{"huge.bin": RowNoRoom, "small.txt": RowElsewhere},
	} {
		rows := pv.Rows(i)
		got := map[string]RowState{}
		for _, r := range rows {
			got[r.Path] = r.State
		}
		if !reflect.DeepEqual(got, want) {
			t.Errorf("target %d: rows %v, want %v (%s)", i, got, want, pv.Targets[i].Err)
		}
		if s := Summarize(rows); s.NoRoom != 1 || s.Bytes >= 1<<43 {
			t.Errorf("target %d: summary %+v", i, s)
		}
	}
}

// fillSetup is a fill stream with two empty local targets.
func fillSetup(t *testing.T) (env *Env, st config.Stream, src, a, b string) {
	t.Helper()
	env, st, src, a = setup(t)
	rclonetest.Require(t, engine.CheckFileLists())
	b = filepath.Join(filepath.Dir(a), "dst2")
	st.Settings.Fill = true
	st.Targets = append(st.Targets, config.Target{ID: "t2", Name: "two", Endpoint: config.Endpoint{Kind: "local", Spec: b}})
	return env, st, src, a, b
}

func runFill(t *testing.T, env *Env, st config.Stream) {
	t.Helper()
	ctx := context.Background()
	ps := env.PrepareAll(ctx, st, env.CheckSource(ctx, st))
	for _, p := range ps {
		if res := env.Execute(ctx, p, nil); !res.OK {
			t.Fatal(p.Target.Name, res.Message)
		}
	}
	if err := env.FinishFill(ctx, ps); err != nil {
		t.Fatal(err)
	}
}

func exists(p string) bool { _, err := os.Stat(p); return err == nil }

func TestFillKeepsFilesWhereTheyAreAndTrashesOutdatedCopies(t *testing.T) {
	env, st, src, a, b := fillSetup(t)
	st.Settings.VerifyAfter = true
	ctx := context.Background()
	_ = os.MkdirAll(b, 0o755)
	odd := "Icon\r"
	write(t, filepath.Join(src, "new.txt"), "N")
	write(t, filepath.Join(src, odd), "I")
	write(t, filepath.Join(src, "moved.txt"), "version 2")
	write(t, filepath.Join(a, "moved.txt"), "v1") // outdated here, current on b
	write(t, filepath.Join(b, "moved.txt"), "version 2")
	write(t, filepath.Join(b, "gone.txt"), "G")
	ft := fileTime(t, filepath.Join(src, "moved.txt"))
	if err := os.Chtimes(filepath.Join(b, "moved.txt"), ft, ft); err != nil {
		t.Fatal(err)
	}

	runFill(t, env, st)

	for p, want := range map[string]bool{
		filepath.Join(a, "new.txt"): true, filepath.Join(b, "new.txt"): false, filepath.Join(a, odd): true,
		filepath.Join(a, "moved.txt"): false, filepath.Join(b, "moved.txt"): true, filepath.Join(b, "gone.txt"): false,
	} {
		if exists(p) != want {
			t.Errorf("%q exists = %v, want %v", p, !want, want)
		}
	}
	for _, pat := range []string{filepath.Join(a, engine.TrashDir, "*", "moved.txt"), filepath.Join(b, engine.TrashDir, "*", "gone.txt")} {
		if m, _ := filepath.Glob(pat); len(m) != 1 {
			t.Errorf("%s: want one file in trash, got %v", pat, m)
		}
	}
	for _, tg := range st.Targets {
		if plan, err := env.Check(ctx, st, tg); err != nil || !plan.InSync() {
			t.Errorf("%s: not in sync after the run: %+v %v", tg.Name, plan.Files, err)
		}
		if v, err := env.Verify(ctx, st, tg); err != nil || !v.OK() {
			t.Errorf("%s: verify %+v %v", tg.Name, v, err)
		}
	}
	pv := env.BuildPreview(ctx, st)
	for _, r := range pv.Rows(1) {
		if r.Path == "new.txt" && r.State != RowElsewhere {
			t.Errorf("new.txt is on the first target, row state %v", r.State)
		}
	}

	_ = os.Remove(filepath.Join(a, "new.txt"))
	if v, err := env.Verify(ctx, st, st.Targets[1]); err != nil || v.MissingOnTarget != 1 {
		t.Errorf("a file on no target must be reported missing: %+v %v", v, err)
	}
}

func TestFillBlocksEveryTargetWhenOneIsUnavailable(t *testing.T) {
	env, st, src, _, _ := fillSetup(t)
	write(t, filepath.Join(src, "a.txt"), "A")
	st.Targets[1].Spec = "/Volumes/tines-test-unplugged/bak"
	ctx := context.Background()
	for _, p := range env.PrepareAll(ctx, st, env.CheckSource(ctx, st)) {
		if p.Runnable() {
			t.Errorf("%s must be blocked", p.Target.Name)
		}
	}
}

func TestFillWithMissingSourceNeverPlansToTrash(t *testing.T) {
	env, st, src, a, _ := fillSetup(t)
	write(t, filepath.Join(a, "a.txt"), "A")
	_ = os.RemoveAll(src)
	if plan, err := env.Check(context.Background(), st, st.Targets[0]); err == nil {
		t.Fatalf("a missing source must be an error, got plan %+v", plan)
	}
}

func TestBlockedRunIsRecordedAsFailed(t *testing.T) {
	env, st, _, _ := setup(t)
	env.RecordBlocked(&Prepared{Stream: st, Target: st.Targets[0], Blocks: []string{"full"}})
	if ts, _ := env.State.Get(st.ID, st.Targets[0].ID); ts.LastStatus != "failed" || ts.LastMessage != "blocked: full" {
		t.Fatalf("state %+v", ts)
	}
}
