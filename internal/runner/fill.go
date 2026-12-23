package runner

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"sync"
	"time"

	"github.com/chriha/tines/internal/config"
	"github.com/chriha/tines/internal/endpoint"
	"github.com/chriha/tines/internal/engine"
	"github.com/chriha/tines/internal/state"
)

// Fill mode stores every source file on one target and moves on to the next
// target when one is full. The targets themselves are the record of what is
// where: each plan starts from their listings, so files never wander between
// drives and nothing extra can get out of date. The price is that all targets
// have to be connected.

// share is one target's part of the source.
type share struct {
	files []string // what the sync works on: files kept here plus files the source lost
	evict []string // outdated copies whose new version goes to another target
	held  map[string]bool
	bytes int64 // size of held
	lost  int   // files the source no longer has
	plan  engine.Plan
	dest  engine.SizeInfo // what is there now
}

// drive is what the distribution needs to know about one target.
type drive struct {
	have  map[string]int64 // files on it now, with size
	stale map[string]bool  // of which differ from the source
	room  *int64           // bytes that may still be written; shared by targets on one volume, nil = unknown
}

// blockSize is what the smallest file is assumed to occupy.
// ponytail: exFAT clusters can be far larger, so masses of tiny files may still
// fill a drive mid-run. That run fails and the next one continues elsewhere.
const blockSize = 4096

// take reserves space for a file of size n if it fits.
func (d *drive) take(n int64) bool {
	if d.room == nil {
		return true
	}
	n = (max(n, 0) + blockSize - 1) / blockSize * blockSize
	if n > *d.room {
		return false
	}
	*d.room -= n
	return true
}

// distribute decides which target holds which file. Files stay where they are;
// new ones go to the first target with room. A changed file needs its full size
// again (the old version moves to trash) and goes elsewhere if that does not
// fit. left are the files that fit nowhere.
func distribute(src []engine.PreviewFile, drives []*drive) (shares []*share, left []engine.PreviewFile) {
	files := make([][]engine.Change, len(drives))
	for range drives {
		shares = append(shares, &share{files: []string{}, held: map[string]bool{}})
	}
	keep := func(i int, f engine.PreviewFile, op string) {
		s := shares[i]
		s.files = append(s.files, f.Path)
		s.held[f.Path] = true
		s.bytes += max(f.Size, 0)
		if op != "" {
			files[i] = append(files[i], engine.Change{Op: op, Path: f.Path, Size: f.Size})
		}
	}
	inSource := make(map[string]bool, len(src))
	var homeless []engine.PreviewFile
	for _, f := range src {
		inSource[f.Path] = true
		placed := false
		for i, d := range drives {
			if _, ok := d.have[f.Path]; ok && !d.stale[f.Path] {
				keep(i, f, "")
				placed = true
			}
		}
		for i, d := range drives {
			if _, ok := d.have[f.Path]; !placed && ok && d.take(f.Size) {
				keep(i, f, "update")
				placed = true
			}
		}
		if !placed {
			homeless = append(homeless, f)
		}
	}
	for _, f := range homeless {
		placed := false
		for i, d := range drives {
			// a target that holds the old version was already found too full
			if _, old := d.have[f.Path]; !old && d.take(f.Size) {
				keep(i, f, "new")
				placed = true
				break
			}
		}
		if !placed {
			left = append(left, f)
		}
	}
	unplaced := map[string]bool{}
	for _, f := range left {
		unplaced[f.Path] = true
	}
	for i, d := range drives {
		s := shares[i]
		for p, size := range d.have {
			switch {
			case !inSource[p]:
				s.files = append(s.files, p)
				s.lost++
			case !s.held[p] && !unplaced[p]:
				s.evict = append(s.evict, p)
			default:
				continue
			}
			files[i] = append(files[i], engine.Change{Op: "trash", Path: p, Size: size})
		}
		sort.Strings(s.files)
		sort.Strings(s.evict)
		s.plan = engine.NewPlan(files[i])
	}
	return shares, left
}

// planFill lists the source and all targets and distributes the files.
func (e *Env) planFill(ctx context.Context, st config.Stream) ([]*share, []engine.PreviewFile, error) {
	if err := engine.CheckFileLists(); err != nil {
		return nil, nil, err
	}
	if dir, bad := endpoint.UnmountedVolume(st.Source.Spec); bad {
		return nil, nil, fmt.Errorf("source volume %s is not mounted", dir)
	}
	src, err := engine.ListForFill(ctx, st.Source.Spec, st.Settings)
	if err != nil {
		return nil, nil, fmt.Errorf("cannot list source: %w", err)
	}
	inSource := make(map[string]bool, len(src))
	for _, f := range src {
		inSource[f.Path] = true
	}
	drives := make([]*drive, len(st.Targets))
	errs := make([]error, len(st.Targets))
	var wg sync.WaitGroup
	for i, t := range st.Targets {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if drives[i], errs[i] = inspectDrive(ctx, st, t, inSource); errs[i] != nil {
				errs[i] = fmt.Errorf("target %q: %w", t.Name, errs[i])
			}
		}()
	}
	wg.Wait()
	if err := errors.Join(errs...); err != nil {
		return nil, nil, err
	}
	shareRooms(st.Targets, drives)
	shares, left := distribute(src, drives)
	for i, d := range drives {
		shares[i].dest.Count = int64(len(d.have))
		for _, n := range d.have {
			shares[i].dest.Bytes += max(n, 0)
		}
	}
	return shares, left, nil
}

// shareRooms makes local targets on the same filesystem share its free space.
// ponytail: remotes, and APFS volumes of one container, still count it each;
// documented in the README.
func shareRooms(targets []config.Target, drives []*drive) {
	rooms := map[uint64]*int64{}
	for i, t := range targets {
		if disk, ok := endpoint.Disk(t.Spec); ok && drives[i].room != nil {
			if r := rooms[disk]; r != nil {
				drives[i].room = r
			}
			rooms[disk] = drives[i].room
		}
	}
}

// inspectDrive reads what a target holds, what of it is outdated and how much
// can still be written.
func inspectDrive(ctx context.Context, st config.Stream, t config.Target, inSource map[string]bool) (*drive, error) {
	d := &drive{stale: map[string]bool{}}
	var err error
	if d.have, err = targetFiles(ctx, st, t); err != nil {
		return nil, err
	}
	both := []string{}
	for p := range d.have {
		if inSource[p] {
			both = append(both, p)
		}
	}
	trash := engine.Join(t.Spec, engine.TrashDir+"/check")
	plan, err := engine.DryRun(ctx, st.Source.Spec, t.Spec, trash, st.Settings, both)
	if err != nil {
		return nil, err
	}
	for _, c := range plan.Files {
		d.stale[c.Path] = true
	}
	if c, ok := engine.About(ctx, t.Spec); ok {
		// Keep 1% (at most 1 GiB) free for the filesystem's own bookkeeping.
		// Expired trash is free too: Execute prunes it before it syncs.
		free := c.Free + expiredTrashSize(ctx, t.Spec, st.Settings.TrashRetentionDays)
		room := max(free-min(c.Total/100, 1<<30), 0)
		d.room = &room
	}
	return d, nil
}

// targetFiles lists what a connected target holds. A directory that does not
// exist yet holds nothing.
func targetFiles(ctx context.Context, st config.Stream, t config.Target) (map[string]int64, error) {
	if dir, bad := endpoint.UnmountedVolume(t.Spec); bad {
		return nil, fmt.Errorf("volume %s is not mounted", dir)
	}
	list, err := engine.ListForFill(ctx, t.Spec, st.Settings)
	if err != nil && engine.Code(err) != engine.CodeDirNotFound {
		return nil, err
	}
	have := make(map[string]int64, len(list))
	for _, f := range list {
		have[f.Path] = f.Size
	}
	return have, nil
}

func totalSize(files []engine.PreviewFile) (n int64) {
	for _, f := range files {
		n += max(f.Size, 0)
	}
	return n
}

// prepareFill is PrepareAll for fill mode. The targets depend on each other, so
// a problem with one blocks them all.
func (e *Env) prepareFill(ctx context.Context, st config.Stream, src SourceInfo) []*Prepared {
	ps := make([]*Prepared, len(st.Targets))
	var wg sync.WaitGroup
	for i, t := range st.Targets {
		wg.Add(1)
		go func() {
			defer wg.Done()
			ps[i] = e.preflight(ctx, st, t, src)
		}()
	}
	wg.Wait()
	blocked := ""
	for _, p := range ps {
		if !p.Runnable() {
			blocked = p.Target.Name
			break
		}
	}
	if blocked != "" {
		for _, p := range ps {
			if p.Runnable() {
				p.Blocks = append(p.Blocks, fmt.Sprintf("fill mode needs every target, but %q is blocked", blocked))
			}
		}
		return ps
	}
	shares, left, err := e.planFill(ctx, st)
	for i, p := range ps {
		if err != nil {
			e.recordUnknown(st, p.Target)
			p.Blocks = append(p.Blocks, "could not compute plan: "+err.Error())
			continue
		}
		s := shares[i]
		p.share, p.Plan, p.DestSize, p.SourceBytes = s, s.plan, s.dest, s.bytes
		if len(left) > 0 {
			p.Blocks = append(p.Blocks, fmt.Sprintf("all targets are full: %d file(s), %s, fit on none of them (first: %s). Free up space, add a target or add exclusions.",
				len(left), humanSize(totalSize(left)), left[0].Path))
			continue
		}
		p.checkMassDelete(s.lost)
		if _, ok := engine.Free(ctx, p.Target.Spec); !ok {
			p.Warnings = append(p.Warnings, "this target does not report its free space, so tines cannot tell when it is full; targets after it stay unused")
		}
		e.recordCheck(st, p.Target, p.Plan)
	}
	return ps
}

// FinishFill moves outdated copies to trash once their new version is stored on
// another target. Call it only after every target of the run succeeded; if it
// is missed, the next run catches up. A target whose copies could not be moved
// is stored as failed and notified, like a failed sync.
func (e *Env) FinishFill(ctx context.Context, ps []*Prepared) error {
	var errs []error
	for _, p := range ps {
		if p.share == nil {
			continue
		}
		trash := engine.Join(p.Target.Spec, engine.TrashDir+"/"+p.RunID)
		if err := engine.MoveToTrash(ctx, p.Target.Spec, trash, p.share.evict); err != nil {
			err = fmt.Errorf("could not move outdated copies to trash: %w", err)
			errs = append(errs, fmt.Errorf("%s: %w", p.Target.Name, err))
			status := "failed"
			if ctx.Err() != nil {
				status = "cancelled"
			}
			e.State.Update(p.Stream.ID, p.Target.ID, func(_ *state.StreamState, ts *state.TargetState) {
				ts.LastRun, ts.LastStatus, ts.LastMessage = time.Now(), status, err.Error()
			})
			if status == "failed" {
				Notify(p.Stream, status, p.Target.Name+": "+err.Error())
			}
		}
	}
	return errors.Join(errs...)
}

// checkFill returns one target's part of the plan. Files that fit nowhere count
// as missing on the last target.
// ponytail: plans the whole stream for each target asked about; share one plan
// if status checks of big streams get slow.
func (e *Env) checkFill(ctx context.Context, st config.Stream, t config.Target) (engine.Plan, error) {
	shares, left, err := e.planFill(ctx, st)
	if err != nil {
		return engine.Plan{}, err
	}
	for i, o := range st.Targets {
		if o.ID == t.ID {
			return planWithLeft(shares, left, i), nil
		}
	}
	return engine.Plan{}, fmt.Errorf("target %q is not part of stream %q", t.Name, st.Name)
}

func planWithLeft(shares []*share, left []engine.PreviewFile, i int) engine.Plan {
	files := shares[i].plan.Files
	if i == len(shares)-1 {
		for _, f := range left {
			files = append(files, engine.Change{Op: "new", Path: f.Path, Size: f.Size})
		}
	}
	return engine.NewPlan(files)
}

func (e *Env) previewFill(ctx context.Context, st config.Stream, pv *Preview) {
	shares, left, err := e.planFill(ctx, st)
	noRoom := make(map[string]bool, len(left))
	for _, f := range left {
		noRoom[f.Path] = true
	}
	for i, t := range st.Targets {
		tp := TargetPreview{Target: t}
		if err != nil {
			tp.Err = err.Error()
		} else {
			tp.setPlan(shares[i].plan)
			tp.noRoom = noRoom
			tp.mine = shares[i].held
			for p := range tp.changes {
				tp.mine[p] = true
			}
		}
		pv.Targets[i] = tp
	}
}

// verifyFill compares what a target holds with the source. Source files that
// are on no target are reported as missing on the last one.
func verifyFill(ctx context.Context, st config.Stream, t config.Target) (engine.VerifyResult, error) {
	if err := engine.CheckFileLists(); err != nil {
		return engine.VerifyResult{}, err
	}
	have, err := targetFiles(ctx, st, t)
	if err != nil {
		return engine.VerifyResult{}, err
	}
	only := []string{}
	for p := range have {
		only = append(only, p)
	}
	v, err := engine.Verify(ctx, st.Source.Spec, t.Spec, st.Settings, only)
	if err != nil || t.ID != st.Targets[len(st.Targets)-1].ID {
		return v, err
	}
	for _, o := range st.Targets[:len(st.Targets)-1] {
		more, err := targetFiles(ctx, st, o)
		if err != nil {
			return v, fmt.Errorf("cannot tell if files are missing, target %q: %w", o.Name, err)
		}
		for p := range more {
			have[p] = 0
		}
	}
	src, err := engine.ListForFill(ctx, st.Source.Spec, st.Settings)
	if err != nil {
		return v, fmt.Errorf("cannot list source: %w", err)
	}
	for _, f := range src {
		if _, ok := have[f.Path]; !ok {
			v.MissingOnTarget++
			if len(v.Samples) < 20 {
				v.Samples = append(v.Samples, "+ "+f.Path)
			}
		}
	}
	return v, nil
}
