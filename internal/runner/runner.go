// Package runner orchestrates safe backups: preflight checks, a dry-run plan,
// explicit confirmations, the sync itself, verification and bookkeeping.
// It is UI-agnostic; the CLI and the TUI both drive it.
package runner

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/chriha/tines/internal/config"
	"github.com/chriha/tines/internal/endpoint"
	"github.com/chriha/tines/internal/engine"
	"github.com/chriha/tines/internal/state"
)

type NeedKind string

const (
	NeedInit        NeedKind = "init"   // target dir missing/empty, will be claimed by this stream
	NeedAdopt       NeedKind = "adopt"  // target dir has foreign content
	NeedMassDelete  NeedKind = "delete" // plan trashes a suspicious share of the target
	NeedEmptySource NeedKind = "empty"  // source has no files
	// NeedReclaim: the marker carries the stream's ID or name, but is not this
	// stream's and target's, as after either was added again.
	NeedReclaim NeedKind = "reclaim"
)

// Need is an explicit, typed confirmation the user must give before a target may be written.
type Need struct {
	Kind   NeedKind
	Prompt string
	Expect string // text the user must type
}

type Marker struct {
	Tool       string    `json:"tool"`
	Version    int       `json:"version"`
	StreamID   string    `json:"stream_id"`
	StreamName string    `json:"stream_name"`
	TargetID   string    `json:"target_id"`
	Created    time.Time `json:"created"`
}

type SourceInfo struct {
	OK    bool
	Err   string
	Files int64
	Bytes int64
}

type Prepared struct {
	Stream      config.Stream
	Target      config.Target
	Plan        engine.Plan
	DestSize    engine.SizeInfo
	Free        int64 // free bytes on the target, valid if FreeKnown
	SourceBytes int64 // what the target holds once the run is done
	FreeKnown   bool
	Blocks      []string // hard stops, cannot be overridden
	Warnings    []string
	Needs       []Need
	RunID       string
	writeMarker bool
	share       *share // fill mode: this target's part of the source
	configCopy  []byte // set by SnapshotConfig
}

func (p *Prepared) Runnable() bool { return len(p.Blocks) == 0 }

type Env struct {
	Cfg     *config.Config
	CfgPath string
	State   *state.Store

	noRecord bool // planning must not overwrite the stored drift
}

func NewRunID() string { return time.Now().UTC().Format("20060102-150405") }

// CheckSource validates the source once per stream.
func (e *Env) CheckSource(ctx context.Context, st config.Stream) SourceInfo {
	if dir, bad := endpoint.UnmountedVolume(st.Source.Spec); bad {
		return SourceInfo{Err: fmt.Sprintf("source volume %s is not mounted", dir)}
	}
	ds, _, err := engine.Inspect(ctx, st.Source.Spec)
	switch {
	case err != nil:
		return SourceInfo{Err: "source unreachable: " + err.Error()}
	case ds == engine.DirMissing:
		return SourceInfo{Err: "source directory does not exist"}
	}
	sz, err := engine.Size(ctx, st.Source.Spec, st.Settings.Excludes)
	if err != nil {
		return SourceInfo{Err: "cannot read source: " + err.Error()}
	}
	return SourceInfo{OK: true, Files: sz.Count, Bytes: sz.Bytes}
}

// Classify inspects a target and returns its marker status without planning.
func (e *Env) classify(ctx context.Context, st config.Stream, t config.Target, p *Prepared) (reachable bool) {
	if dir, bad := endpoint.UnmountedVolume(t.Spec); bad {
		p.Blocks = append(p.Blocks, fmt.Sprintf("volume %s is not mounted (is the drive plugged in?)", dir))
		return false
	}
	ds, n, err := engine.Inspect(ctx, t.Spec)
	if err != nil {
		p.Blocks = append(p.Blocks, "target unreachable: "+err.Error())
		return false
	}
	var m *Marker
	if ds != engine.DirMissing {
		b, err := engine.ReadFile(ctx, engine.Join(t.Spec, engine.MarkerName))
		switch code := engine.Code(err); {
		case err == nil:
			m = &Marker{}
			if json.Unmarshal(b, m) != nil || m.Tool != "tines" {
				m = nil
				p.Blocks = append(p.Blocks, "target has an unreadable "+engine.MarkerName+"; refusing to touch it")
				return true
			}
		case code != engine.CodeDirNotFound && code != engine.CodeFileNotFound:
			p.Blocks = append(p.Blocks, "could not read "+engine.MarkerName+" on the target: "+err.Error())
			return true
		}
	}
	switch {
	case m != nil && m.StreamID == st.ID && m.TargetID == t.ID:
		// ours
	case m != nil && e.reclaimable(*m, st, t):
		p.writeMarker = true
		p.Needs = append(p.Needs, Need{NeedReclaim, fmt.Sprintf("Target is claimed by stream %q (target id %s), which looks like an earlier setup of this one. Reclaiming hands it to this stream; files the run does not keep there are moved to trash.", m.StreamName, m.TargetID), "reclaim"})
	case m != nil:
		p.Blocks = append(p.Blocks, fmt.Sprintf("target belongs to another backup (stream %q, target id %s). Refusing to write.", m.StreamName, m.TargetID))
	case ds == engine.DirMissing:
		p.writeMarker = true
		p.Needs = append(p.Needs, Need{NeedInit, fmt.Sprintf("Target directory does not exist and will be CREATED at %s", endpoint.Display(t.Endpoint)), "init"})
	case ds == engine.DirEmpty:
		p.writeMarker = true
		p.Needs = append(p.Needs, Need{NeedInit, "Target is empty and will be claimed by this stream (a " + engine.MarkerName + " file is written)", "init"})
	default:
		p.writeMarker = true
		p.Warnings = append(p.Warnings, fmt.Sprintf("target already contains %d item(s) not created by tines", n))
		p.Needs = append(p.Needs, Need{NeedAdopt, fmt.Sprintf("Target holds %d foreign item(s). Adopting makes it mirror the source; extra files are moved to trash, never deleted.", n), "adopt"})
	}
	return true
}

// reclaimable reports whether a marker that is not ours may be taken over: it
// names this stream by ID or name, and neither its stream nor its target is
// one that another part of the config still uses.
func (e *Env) reclaimable(m Marker, st config.Stream, t config.Target) bool {
	if m.StreamID != st.ID && !strings.EqualFold(m.StreamName, st.Name) {
		return false
	}
	for _, s := range e.Cfg.Streams {
		if s.ID != st.ID && s.ID == m.StreamID {
			return false
		}
		for _, o := range s.Targets {
			if o.ID != t.ID && o.ID == m.TargetID {
				return false
			}
		}
	}
	return true
}

// PrepareAll prepares every target of the stream, in order.
func (e *Env) PrepareAll(ctx context.Context, st config.Stream, src SourceInfo) []*Prepared {
	if st.Settings.Fill {
		return e.prepareFill(ctx, st, src)
	}
	ps := make([]*Prepared, len(st.Targets))
	var wg sync.WaitGroup
	for i, t := range st.Targets {
		wg.Add(1)
		go func() {
			defer wg.Done()
			ps[i] = e.Prepare(ctx, st, t, src)
		}()
	}
	wg.Wait()
	return ps
}

// preflight checks that a target may be written, without computing a plan.
func (e *Env) preflight(ctx context.Context, st config.Stream, t config.Target, src SourceInfo) *Prepared {
	p := &Prepared{Stream: st, Target: t, RunID: NewRunID(), SourceBytes: src.Bytes}
	if !src.OK {
		p.Blocks = append(p.Blocks, src.Err)
		return p
	}
	if endpoint.Overlap(st.Source.Spec, t.Spec) {
		p.Blocks = append(p.Blocks, "source and target overlap (one is inside the other)")
		return p
	}
	for _, o := range st.Targets {
		if o.ID != t.ID && endpoint.Overlap(o.Spec, t.Spec) {
			p.Blocks = append(p.Blocks, fmt.Sprintf("target overlaps with target %q", o.Name))
			return p
		}
	}
	if !e.classify(ctx, st, t, p) || len(p.Blocks) > 0 {
		return p
	}
	if src.Files == 0 {
		p.Needs = append(p.Needs, Need{NeedEmptySource, "SOURCE HAS NO FILES. Mirroring would move everything on the target to trash.", "empty"})
	}
	return p
}

// Prepare runs all preflight checks and computes the plan for one target that
// mirrors the source. Use PrepareAll for a whole stream.
func (e *Env) Prepare(ctx context.Context, st config.Stream, t config.Target, src SourceInfo) *Prepared {
	p := e.preflight(ctx, st, t, src)
	if !p.Runnable() {
		return p
	}
	trash := engine.Join(t.Spec, engine.TrashDir+"/"+p.RunID)
	plan, err := engine.DryRun(ctx, st.Source.Spec, t.Spec, trash, st.Settings, nil)
	if err != nil && !(engine.Code(err) == engine.CodeDirNotFound && p.writeMarker) {
		e.recordUnknown(st, t)
		p.Blocks = append(p.Blocks, "could not compute plan: "+err.Error())
		return p
	}
	p.Plan = plan
	sz, err := engine.Size(ctx, t.Spec, st.Settings.Excludes)
	if err != nil && plan.Trashed > 0 { // a target that does not exist yet fails too, but has nothing to lose
		p.Warnings = append(p.Warnings, "could not determine the size of the target: "+err.Error())
	}
	p.DestSize = sz // zero on error: unknown
	e.checkSpace(ctx, t, p)
	p.checkMassDelete(p.Plan.Trashed)
	e.recordCheck(st, t, p.Plan)
	return p
}

// checkMassDelete asks for confirmation when the source lost many files.
// Up to 10 files never ask, whatever share of the target they are. Without a
// target size (a count of 0) the share is unknown, so any removal asks.
func (p *Prepared) checkMassDelete(trashed int) {
	mp, total := p.Stream.Settings.MaxDeletePercent, int(p.DestSize.Count)
	if mp <= 0 || trashed <= 0 {
		return
	}
	var prompt string
	switch {
	case total == 0:
		prompt = fmt.Sprintf("%d file(s) on the target would be moved to trash. The target size is unknown, so the %d%% limit cannot be checked.", trashed, mp)
	case trashed > 10 && trashed*100 > mp*total:
		prompt = fmt.Sprintf("%d of %d files on the target (%d%% > limit %d%%) would be moved to trash.", trashed, total, trashed*100/total, mp)
	default:
		return
	}
	p.Needs = append(p.Needs, Need{NeedMassDelete, prompt, "delete"})
}

func (e *Env) recordCheck(st config.Stream, t config.Target, plan engine.Plan) {
	if e.noRecord {
		return
	}
	e.State.Update(st.ID, t.ID, func(_ *state.StreamState, ts *state.TargetState) {
		ts.CheckedAt, ts.Behind, ts.BehindBytes = time.Now(), plan.Changes(), plan.Bytes
	})
}

// recordUnknown forgets the result of an earlier check, which a failed one can
// no longer vouch for.
func (e *Env) recordUnknown(st config.Stream, t config.Target) {
	e.State.Update(st.ID, t.ID, func(_ *state.StreamState, ts *state.TargetState) {
		ts.CheckedAt, ts.Behind, ts.BehindBytes = time.Time{}, -1, 0
	})
}

// RecordBlocked stores a refused run as failed and notifies, so an unattended
// backup that could not start does not go unnoticed.
func (e *Env) RecordBlocked(p *Prepared) {
	msg := "blocked: " + strings.Join(p.Blocks, "; ")
	e.State.Update(p.Stream.ID, p.Target.ID, func(_ *state.StreamState, ts *state.TargetState) {
		ts.LastRun, ts.LastStatus, ts.LastMessage = time.Now(), "failed", msg
	})
	Notify(p.Stream, "failed", p.Target.Name+": "+msg)
}

// checkSpace blocks the run when the target cannot hold what the plan copies.
// Overwritten and removed files are moved to the target's trash, not freed, so
// the full size of everything copied has to fit. Expired trash counts as free:
// Execute prunes it before it syncs.
func (e *Env) checkSpace(ctx context.Context, t config.Target, p *Prepared) {
	need := p.Plan.Bytes
	if need == 0 {
		return
	}
	free, ok := engine.Free(ctx, t.Spec)
	if !ok {
		p.Warnings = append(p.Warnings, fmt.Sprintf("could not determine free space on the target; %s will be written", humanSize(need)))
		return
	}
	if need > free-free/10 { // only measure the trash when it matters
		free += expiredTrashSize(ctx, t.Spec, p.Stream.Settings.TrashRetentionDays)
	}
	p.Free, p.FreeKnown = free, true
	switch {
	case need > free:
		p.Blocks = append(p.Blocks, fmt.Sprintf("not enough space on the target: the backup needs %s but only %s is free (short by %s). Free up space or add exclusions.",
			humanSize(need), humanSize(free), humanSize(need-free)))
	case need > free-free/10: // would leave under 10% free
		p.Warnings = append(p.Warnings, fmt.Sprintf("target will be nearly full: %s needed, %s free", humanSize(need), humanSize(free)))
	}
}

func humanSize(b int64) string {
	const u = 1024
	if b < u {
		return fmt.Sprintf("%d B", b)
	}
	div, exp := int64(u), 0
	for n := b / u; n >= u; n /= u {
		div *= u
		exp++
	}
	return fmt.Sprintf("%.1f %ciB", float64(b)/float64(div), "KMGTPE"[exp])
}

type Result struct {
	OK       bool
	Message  string
	Verified *engine.VerifyResult
	Warnings []string
}

// recheck prepares p again, just before it is synced, and tells why the run
// the user confirmed may no longer be executed: a drive can be swapped or files
// can change while the plan is on screen. Empty means nothing changed.
func (e *Env) recheck(ctx context.Context, p *Prepared) string {
	// In fill mode this prepares every target, also those already synced.
	quiet := *e
	quiet.noRecord = true
	st, src := p.Stream, quiet.CheckSource(ctx, p.Stream)
	var now *Prepared
	if st.Settings.Fill { // the targets depend on each other
		for _, o := range quiet.PrepareAll(ctx, st, src) {
			if o.Target.ID == p.Target.ID {
				now = o
			}
		}
	} else {
		now = quiet.Prepare(ctx, st, p.Target, src)
	}
	switch {
	case now == nil:
		return "blocked: the target is no longer part of the stream"
	case !now.Runnable():
		return "blocked: " + strings.Join(now.Blocks, "; ")
	case !p.sameRun(now):
		return "source or target changed since the plan was shown; nothing was synced, run again"
	}
	return ""
}

// sameRun reports whether q needs the same confirmations as p and does the same
// to the files already on the target. New files may differ, as they touch
// nothing and an active source gains them while earlier targets are synced.
func (p *Prepared) sameRun(q *Prepared) bool {
	return p.writeMarker == q.writeMarker &&
		slices.EqualFunc(p.Needs, q.Needs, func(a, b Need) bool { return a.Kind == b.Kind }) &&
		slices.Equal(p.touched(), q.touched())
}

// touched lists the files the plan overwrites or moves to trash. Sizes are left
// out: a file that keeps growing must not stop every backup.
func (p *Prepared) touched() (out []engine.Change) {
	for _, c := range p.Plan.Files {
		if c.Op != "new" {
			out = append(out, engine.Change{Op: c.Op, Path: c.Path})
		}
	}
	return out
}

// Execute performs the sync for a prepared (and confirmed) target. It first
// prepares the target again and refuses if the run would differ.
// The caller must hold the stream lock and must have satisfied every Need.
func (e *Env) Execute(ctx context.Context, p *Prepared, on func(engine.Progress)) (res Result) {
	st, t := p.Stream, p.Target
	defer func() {
		status := "ok"
		if !res.OK {
			status = "failed"
			if ctx.Err() != nil {
				status = "cancelled"
			}
		}
		e.State.Update(st.ID, t.ID, func(ss *state.StreamState, ts *state.TargetState) {
			ts.LastRun, ts.LastStatus, ts.LastMessage = time.Now(), status, res.Message
			if res.OK {
				ts.LastOK, ts.Behind, ts.BehindBytes, ts.CheckedAt = time.Now(), 0, 0, time.Now()
				ts.RecordSize(time.Now(), p.SourceBytes)
				if res.Verified != nil {
					ts.LastVerify, ts.VerifyOK = time.Now(), res.Verified.OK()
				}
			}
		})
		if !res.OK && status == "failed" {
			Notify(st, status, t.Name+": "+res.Message)
		}
	}()
	if !p.Runnable() {
		return Result{Message: "blocked: " + strings.Join(p.Blocks, "; ")}
	}
	why := e.recheck(ctx, p)
	if ctx.Err() != nil {
		return Result{Message: "cancelled"}
	}
	if why != "" {
		return Result{Message: why}
	}
	if p.writeMarker {
		m := Marker{"tines", 1, st.ID, st.Name, t.ID, time.Now().UTC()}
		b, _ := json.MarshalIndent(m, "", "  ")
		if err := engine.WriteFile(ctx, engine.Join(t.Spec, engine.MarkerName), b); err != nil {
			return Result{Message: "could not write target marker: " + err.Error()}
		}
	}
	// Before the sync: the space check counted on this room.
	pruned := pruneTrash(ctx, t.Spec, st.Settings.TrashRetentionDays)
	var only []string // nil: the whole source
	if p.share != nil {
		only = p.share.files
	}
	trash := engine.Join(t.Spec, engine.TrashDir+"/"+p.RunID)
	if err := engine.Sync(ctx, st.Source.Spec, t.Spec, trash, st.Settings, only, on); err != nil {
		if ctx.Err() != nil {
			return Result{Message: "cancelled"}
		}
		return Result{Message: err.Error()}
	}
	res = Result{OK: true, Message: fmt.Sprintf("synced: %d copied, %d moved to trash", p.Plan.Copies, p.Plan.Trashed)}
	if st.Settings.VerifyAfter {
		v, err := engine.Verify(ctx, st.Source.Spec, t.Spec, st.Settings, only)
		if err != nil {
			res.OK, res.Message = false, "sync done but verification failed to run: "+err.Error()
			return res
		}
		res.Verified = &v
		if !v.OK() {
			res.OK = false
			res.Message = fmt.Sprintf("sync done but VERIFY FOUND PROBLEMS: %d differ, %d missing, %d extra, %d errors", v.Differ, v.MissingOnTarget, v.ExtraOnTarget, v.Errors)
			return res
		}
		res.Message += fmt.Sprintf(", verified %d files", v.Same)
	}
	if pruned > 0 {
		res.Message += fmt.Sprintf(", pruned %d old trash run(s)", pruned)
	}
	if st.Settings.MirrorConfig {
		if err := e.mirrorConfig(ctx, p); err != nil {
			res.Warnings = append(res.Warnings, "config mirror failed: "+err.Error())
		}
	}
	return res
}

// expiredTrash lists the trash run folders older than the retention period.
func expiredTrash(ctx context.Context, targetSpec string, days int) []string {
	if days <= 0 { // keep forever
		return nil
	}
	trash := engine.Join(targetSpec, engine.TrashDir)
	dirs, err := engine.ListDirs(ctx, trash)
	if err != nil {
		return nil
	}
	sort.Strings(dirs)
	cutoff := time.Now().UTC().AddDate(0, 0, -days)
	var old []string
	for _, d := range dirs {
		ts, err := time.Parse("20060102-150405", d) // only ever touch folders named by us
		if err == nil && ts.Before(cutoff) {
			old = append(old, engine.Join(trash, d))
		}
	}
	return old
}

// expiredTrashSize is the room pruneTrash is going to free. A folder that cannot
// be measured counts as empty, so the space check stays on the safe side.
func expiredTrashSize(ctx context.Context, targetSpec string, days int) (n int64) {
	for _, d := range expiredTrash(ctx, targetSpec, days) {
		if sz, err := engine.Size(ctx, d, nil); err == nil {
			n += sz.Bytes
		}
	}
	return n
}

// pruneTrash removes trash run folders older than the retention period.
func pruneTrash(ctx context.Context, targetSpec string, days int) int {
	n := 0
	for _, d := range expiredTrash(ctx, targetSpec, days) {
		if engine.Purge(ctx, d) == nil {
			n++
		}
	}
	return n
}

// SnapshotConfig marshals the config for the mirror copy of each prepared
// target. Call it on the goroutine that owns Cfg, before Execute runs elsewhere.
func (e *Env) SnapshotConfig(ps []*Prepared) error {
	b, err := e.Cfg.Marshal()
	if err != nil {
		return err
	}
	for _, p := range ps {
		p.configCopy = b
	}
	return nil
}

// mirrorConfig stores a copy of the whole config inside the target so a lost
// machine does not mean a lost setup. Restore with `tines import --from`.
// Without a snapshot it reads Cfg, so nothing may edit Cfg meanwhile.
func (e *Env) mirrorConfig(ctx context.Context, p *Prepared) error {
	b := p.configCopy
	if b == nil {
		var err error
		if b, err = e.Cfg.Marshal(); err != nil {
			return err
		}
	}
	return engine.WriteFile(ctx, engine.Join(p.Target.Spec, engine.MetaDir+"/config.yaml"), b)
}

// Notify runs the stream's notify_command on failure.
func Notify(st config.Stream, status, msg string) {
	if st.Settings.NotifyCommand == "" {
		return
	}
	c := exec.Command("sh", "-c", st.Settings.NotifyCommand)
	c.Env = append(os.Environ(), "TINES_STREAM="+st.Name, "TINES_STATUS="+status, "TINES_MESSAGE="+msg)
	_ = c.Start()
	go c.Wait()
}

// Check recomputes drift for a target (dry run) and stores it. A failed check
// marks the sync state unknown. An unmounted volume fails before the dry run
// (rclone would report an unplugged /Volumes path as "everything is missing").
func (e *Env) Check(ctx context.Context, st config.Stream, t config.Target) (engine.Plan, error) {
	if dir, bad := endpoint.UnmountedVolume(t.Spec); bad {
		e.recordUnknown(st, t)
		return engine.Plan{}, fmt.Errorf("volume %s is not mounted", dir)
	}
	var plan engine.Plan
	var err error
	if st.Settings.Fill {
		plan, err = e.checkFill(ctx, st, t)
	} else {
		trash := engine.Join(t.Spec, engine.TrashDir+"/check")
		plan, err = engine.DryRun(ctx, st.Source.Spec, t.Spec, trash, st.Settings, nil)
	}
	if err != nil {
		e.recordUnknown(st, t)
		return plan, err
	}
	e.recordCheck(st, t, plan)
	return plan, nil
}

// Verify compares content and stores the result. An unmounted volume fails
// first and stores nothing, as in Check.
func (e *Env) Verify(ctx context.Context, st config.Stream, t config.Target) (engine.VerifyResult, error) {
	if dir, bad := endpoint.UnmountedVolume(t.Spec); bad {
		return engine.VerifyResult{}, fmt.Errorf("volume %s is not mounted", dir)
	}
	var v engine.VerifyResult
	var err error
	if st.Settings.Fill {
		v, err = verifyFill(ctx, st, t)
	} else {
		v, err = engine.Verify(ctx, st.Source.Spec, t.Spec, st.Settings, nil)
	}
	if err == nil {
		e.State.Update(st.ID, t.ID, func(_ *state.StreamState, ts *state.TargetState) {
			ts.LastVerify, ts.VerifyOK = time.Now(), v.OK()
		})
	}
	return v, err
}

// Ping checks an endpoint's connection. Unmounted removable volumes are
// reported as unreachable instead of "directory missing".
func Ping(ctx context.Context, spec string) (time.Duration, error) {
	if dir, bad := endpoint.UnmountedVolume(spec); bad {
		return 0, fmt.Errorf("volume %s is not mounted", dir)
	}
	return engine.Ping(ctx, spec)
}
