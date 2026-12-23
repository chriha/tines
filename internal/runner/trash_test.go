package runner

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/chriha/tines/internal/config"
	"github.com/chriha/tines/internal/engine"
)

// fakeRclone puts a shell snippet in front of rclone; whatever it does not
// handle is passed through.
func fakeRclone(t *testing.T, snippet string) {
	t.Helper()
	rclone, err := exec.LookPath(engine.Bin())
	if err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(t.TempDir(), "rclone")
	script := fmt.Sprintf("#!/bin/sh\n%s\nexec \"$TINES_TEST_RCLONE\" \"$@\"\n", snippet)
	if err := os.WriteFile(p, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("TINES_TEST_RCLONE", rclone)
	t.Setenv("TINES_RCLONE", p)
}

// fullVolume makes every target report that it has no free space.
const fullVolume = `[ "$1" = about ] && { echo '{"total":0,"free":0}'; exit 0; }`

// trashRun creates a trash run folder of the given age holding size bytes.
func trashRun(t *testing.T, target string, ageDays, size int) string {
	t.Helper()
	name := time.Now().UTC().AddDate(0, 0, -ageDays).Format("20060102-150405")
	dir := filepath.Join(target, engine.TrashDir, name)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	write(t, filepath.Join(dir, "old.bin"), strings.Repeat("x", size))
	return dir
}

func TestExpiredTrashCountsAsFreeSpace(t *testing.T) {
	cases := []struct {
		name      string
		retention int
		age       int
		runnable  bool
	}{
		{name: "expired trash makes room", retention: 30, age: 60, runnable: true},
		{name: "trash within retention does not", retention: 30, age: 10},
		{name: "trash is kept forever", retention: 0, age: 60},
	}
	for _, mode := range []string{"mirror", "fill"} {
		for _, c := range cases {
			t.Run(mode+"/"+c.name, func(t *testing.T) {
				var (
					env      *Env
					st       config.Stream
					src, dst string
				)
				if mode == "fill" {
					env, st, src, dst, _ = fillSetup(t)
					st.Targets = st.Targets[:1]
				} else {
					env, st, src, dst = setup(t)
				}
				st.Settings.TrashRetentionDays = c.retention
				ctx := context.Background()
				write(t, filepath.Join(src, "a.txt"), "hello")
				old := trashRun(t, dst, c.age, 3*blockSize)
				fakeRclone(t, fullVolume)

				p := env.PrepareAll(ctx, st, env.CheckSource(ctx, st))[0]

				if p.Runnable() != c.runnable {
					t.Fatalf("runnable = %v, want %v (blocks: %v)", p.Runnable(), c.runnable, p.Blocks)
				}
				if !exists(old) {
					t.Fatal("preparing must not delete anything")
				}
				if !c.runnable {
					return
				}
				if res := env.Execute(ctx, p, nil); !res.OK {
					t.Fatal(res.Message)
				}
				if exists(old) || !exists(filepath.Join(dst, "a.txt")) {
					t.Fatalf("expired trash left = %v, file copied = %v", exists(old), exists(filepath.Join(dst, "a.txt")))
				}
			})
		}
	}
}

func TestExpiredTrashIsPrunedBeforeTheSync(t *testing.T) {
	env, st, src, dst := setup(t)
	st.Settings.TrashRetentionDays = 30
	ctx := context.Background()
	write(t, filepath.Join(src, "a.txt"), "A")
	expired, recent := trashRun(t, dst, 60, 1), trashRun(t, dst, 10, 1)
	p := env.Prepare(ctx, st, st.Targets[0], env.CheckSource(ctx, st))
	fakeRclone(t, `case "$1 $*" in *--dry-run*) ;; sync*) exit 1;; esac`)

	if res := env.Execute(ctx, p, nil); res.OK {
		t.Fatal("the sync was made to fail")
	}

	if exists(expired) || !exists(recent) {
		t.Fatalf("expired left = %v, recent left = %v", exists(expired), exists(recent))
	}
}

func TestUnmeasurableTrashDoesNotCountAsFreeSpace(t *testing.T) {
	env, st, src, dst := setup(t)
	st.Settings.TrashRetentionDays = 30
	ctx := context.Background()
	write(t, filepath.Join(src, "a.txt"), "hello")
	old := trashRun(t, dst, 60, 3*blockSize)
	// only the size of a trash folder fails, not that of the target
	fakeRclone(t, fullVolume+"\ncase \"$1 $*\" in size*"+engine.TrashDir+"*) exit 1;; esac")

	p := env.Prepare(ctx, st, st.Targets[0], env.CheckSource(ctx, st))

	if p.Runnable() || !exists(old) {
		t.Fatalf("runnable = %v, trash left = %v", p.Runnable(), exists(old))
	}
}
