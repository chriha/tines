package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/chriha/tines/internal/config"
	"github.com/chriha/tines/internal/endpoint"
	"github.com/chriha/tines/internal/engine"
	"github.com/chriha/tines/internal/runner"
	"github.com/chriha/tines/internal/state"
)

func human(b int64) string {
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

func newEnv() (*runner.Env, error) {
	p := config.Path()
	cfg, err := config.Load(p)
	if err != nil {
		return nil, err
	}
	st, err := state.Open()
	if err != nil {
		return nil, err
	}
	return &runner.Env{Cfg: cfg, CfgPath: p, State: st}, nil
}

// ctxSignal is cancelled by Ctrl+C, kill and a closing terminal, so that rclone
// is stopped before the stream lock is released.
func ctxSignal() (context.Context, context.CancelFunc) {
	sigs := []os.Signal{os.Interrupt, syscall.SIGTERM}
	if !signal.Ignored(syscall.SIGHUP) { // nohup: stays ignored
		sigs = append(sigs, syscall.SIGHUP)
	}
	return signal.NotifyContext(context.Background(), sigs...)
}

var errInterrupted = errors.New("interrupted, nothing was changed")

// ask prints prompt and reads the answer from stdin, or returns errInterrupted
// when ctx is cancelled first.
func ask(ctx context.Context, prompt string) (string, error) {
	fmt.Print(prompt)
	line := make(chan string, 1)
	// A read from stdin cannot be cancelled: on interrupt it stays blocked until
	// the process exits.
	go func(in io.Reader) { line <- readLine(in) }(os.Stdin)
	select {
	case s := <-line:
		if ctx.Err() == nil {
			return strings.TrimSpace(s), nil
		}
	case <-ctx.Done():
	}
	fmt.Println()
	return "", errInterrupted
}

// readLine reads up to the next newline and not a byte further, so that piped
// answers stay in r for later prompts. A read error ends the line.
func readLine(r io.Reader) string {
	var line []byte
	b := make([]byte, 1)
	for {
		n, err := r.Read(b)
		if n > 0 && b[0] != '\n' {
			line = append(line, b[0])
		}
		if err != nil || n > 0 && b[0] == '\n' {
			return string(line)
		}
	}
}

// cmdTargets lists registered targets: connection, type and capacity. Every
// connected target's capacity is re-read and stored as the last known value.
func cmdTargets(env *runner.Env) error {
	if len(env.Cfg.Targets) == 0 {
		fmt.Println("No targets yet. Run `tines` and press t, then a.")
		return nil
	}
	ctx, cancel := ctxSignal()
	defer cancel()
	fmt.Printf("%-18s %-10s %-11s %-11s %s\n", "NAME", "TYPE", "CAPACITY", "LEFT", "STATUS")
	for _, t := range env.Cfg.Targets {
		d, err := runner.Ping(ctx, t.Spec)
		up := err == nil || engine.Code(err) == engine.CodeDirNotFound
		if up {
			env.RefreshCapacity(ctx, t)
		}
		fmt.Printf("%-18s %-10s %s\n", t.Name, t.DisplayType(), capacityCols(env, t, up)+" "+connStr(d, err))
	}
	return nil
}

// capacityCols renders capacity and free space; for an unplugged target the
// last known values are shown with a trailing "*".
func capacityCols(env *runner.Env, t config.Target, up bool) string {
	dev := env.State.Device(t.ID)
	if !dev.KnownCapacity() {
		return fmt.Sprintf("%-11s %-11s", "-", "-")
	}
	mark := ""
	if !up {
		mark = "*"
	}
	return fmt.Sprintf("%-11s %-11s", human(dev.Total), human(dev.Free)+mark)
}

// listedTarget is one target of one stream in `tines list --json`. Times are
// Unix seconds and 0 if unknown; nothing here connects to the target.
type listedTarget struct {
	Stream      string       `json:"stream"`
	Mode        string       `json:"mode"` // mirror or fill
	Target      string       `json:"target"`
	Type        string       `json:"type"`
	LastRun     int64        `json:"last_run"`
	LastOK      int64        `json:"last_ok"`
	LastStatus  string       `json:"last_status"` // ok, failed, cancelled or "" if it never ran
	LastMessage string       `json:"last_message"`
	TotalBytes  int64        `json:"total_bytes"`
	FreeBytes   int64        `json:"free_bytes"`
	Sizes       []listedSize `json:"sizes"` // after each successful run, oldest first
}

type listedSize struct {
	At    int64 `json:"at"`
	Bytes int64 `json:"bytes"`
}

func listJSON(env *runner.Env) error {
	unix := func(t time.Time) int64 {
		if t.IsZero() {
			return 0
		}
		return t.Unix()
	}
	out := []listedTarget{}
	for _, s := range env.Cfg.Streams {
		for _, t := range s.Targets {
			ts, _ := env.State.Get(s.ID, t.ID)
			d := env.State.Device(t.ID)
			sizes := []listedSize{}
			for _, sz := range ts.Sizes {
				sizes = append(sizes, listedSize{unix(sz.At), sz.Bytes})
			}
			out = append(out, listedTarget{Stream: s.Name, Mode: s.Settings.Mode(), Target: t.Name, Type: t.DisplayType(),
				LastRun: unix(ts.LastRun), LastOK: unix(ts.LastOK), LastStatus: ts.LastStatus, LastMessage: ts.LastMessage,
				TotalBytes: d.Total, FreeBytes: d.Free, Sizes: sizes})
		}
	}
	return json.NewEncoder(os.Stdout).Encode(out)
}

func cmdList(env *runner.Env, args []string) error {
	if len(args) == 1 && args[0] == "--json" {
		return listJSON(env)
	}
	if len(env.Cfg.Streams) == 0 {
		fmt.Println("No streams yet. Run `tines` and press n, or `tines new`.")
		return nil
	}
	for _, s := range env.Cfg.Streams {
		fmt.Printf("%s  (%s)\n  source  %s\n", s.Name, s.Settings.Mode(), endpoint.Display(s.Source))
		for _, t := range s.Targets {
			ts, _ := env.State.Get(s.ID, t.ID)
			last := "never"
			if !ts.LastOK.IsZero() {
				last = ts.LastOK.Format("2006-01-02 15:04")
			}
			fmt.Printf("  target  %-14s %-10s %s   last ok: %s\n", t.Name, t.DisplayType(), endpoint.Display(t.Endpoint), last)
		}
	}
	return nil
}

func cmdRun(env *runner.Env, args []string) error {
	fs := flag.NewFlagSet("run", flag.ExitOnError)
	yes := fs.Bool("yes", false, "skip the final y/N prompt (never skips safety confirmations)")
	initT := fs.Bool("init-targets", false, "allow claiming empty/missing targets")
	mass := fs.Bool("allow-mass-delete", false, "allow plans that trash more than the stream's limit")
	dry := fs.Bool("dry-run", false, "show the plan and exit")
	only := fs.String("target", "", "only this target (name)")
	if err := fs.Parse(reorder(args)); err != nil || fs.NArg() != 1 {
		return fmt.Errorf("usage: tines run <stream> [--dry-run] [--yes] [--target name] [--init-targets] [--allow-mass-delete]")
	}
	st := env.Cfg.Find(fs.Arg(0))
	if st == nil {
		return fmt.Errorf("no stream named %q", fs.Arg(0))
	}
	if st.Settings.Fill && *only != "" {
		return fmt.Errorf("--target cannot be used with stream %q: in fill mode its targets hold one backup together", st.Name)
	}
	targets := st.Targets
	if *only != "" {
		targets = nil
		for _, t := range st.Targets {
			if strings.EqualFold(*only, t.Name) {
				targets = append(targets, t)
			}
		}
		if len(targets) == 0 {
			return fmt.Errorf("stream %q has no target named %q", st.Name, *only)
		}
	}
	ctx, cancel := ctxSignal()
	defer cancel()
	lock, err := state.LockStream(st.ID)
	if err != nil {
		return err
	}
	defer lock.Unlock()

	fmt.Printf("Stream %q: checking source %s ...\n", st.Name, endpoint.Display(st.Source))
	src := env.CheckSource(ctx, *st)
	if !src.OK {
		if !*dry && ctx.Err() == nil {
			for _, t := range targets {
				env.RecordBlocked(&runner.Prepared{Stream: *st, Target: t, Blocks: []string{"source: " + src.Err}})
			}
		}
		return fmt.Errorf("source: %s", src.Err)
	}
	fmt.Printf("  %d files, %s\n", src.Files, human(src.Bytes))
	fill := st.Settings.Fill
	var ps []*runner.Prepared
	if *only == "" {
		ps = env.PrepareAll(ctx, *st, src)
	} else {
		for _, t := range targets {
			ps = append(ps, env.Prepare(ctx, *st, t, src))
		}
	}
	var ready []*runner.Prepared
	blocked, skipped := 0, 0
	// refused is the error for targets that were not backed up, so that an
	// unattended run does not exit 0.
	refused := func() error {
		if blocked+skipped == 0 {
			return nil
		}
		return fmt.Errorf("%d target(s) blocked, %d skipped", blocked, skipped)
	}
	for _, p := range ps {
		t := p.Target
		fmt.Printf("\nTarget %q  %s\n", t.Name, endpoint.Display(t.Endpoint))
		for _, b := range p.Blocks {
			fmt.Println("  ✗ BLOCKED:", b)
		}
		if !p.Runnable() {
			blocked++
			if !*dry && ctx.Err() == nil {
				env.RecordBlocked(p)
			}
			continue
		}
		fmt.Printf("  plan: %d new, %d updated, %d to trash, %s to transfer\n", p.Plan.New(), p.Plan.Updated, p.Plan.Trashed, human(p.Plan.Bytes))
		for _, c := range p.Plan.Samples[:min(8, len(p.Plan.Samples))] {
			fmt.Printf("    %-5s %s\n", c.Op, c.Path)
		}
		for _, w := range p.Warnings {
			fmt.Println("  ! ", w)
		}
		ok := true
		for _, n := range p.Needs {
			fmt.Println("  ⚠ ", n.Prompt)
			switch {
			case n.Kind == runner.NeedInit && *initT, n.Kind == runner.NeedMassDelete && *mass:
				continue
			case *dry:
				continue
			}
			answer, err := ask(ctx, fmt.Sprintf("    type %q to confirm (anything else skips this target): ", n.Expect))
			if err != nil {
				return err
			}
			if answer != n.Expect {
				ok = false
				fmt.Println("    skipped.")
				p.Blocks = append(p.Blocks, "not confirmed: "+n.Prompt)
				break
			}
		}
		if ok {
			ready = append(ready, p)
			continue
		}
		skipped++
		if ctx.Err() == nil {
			env.RecordBlocked(p)
		}
		if fill {
			return fmt.Errorf("fill mode needs every target, but %q was not confirmed; nothing was changed", t.Name)
		}
	}
	if *dry || len(ready) == 0 {
		if *dry {
			fmt.Println("\n(dry run - nothing was changed)")
			return nil
		}
		return refused()
	}
	if !*yes {
		answer, err := ask(ctx, fmt.Sprintf("\nStart backup to %d target(s)? [y/N] ", len(ready)))
		if err != nil {
			return err
		}
		if !strings.EqualFold(answer, "y") {
			fmt.Println("Aborted.")
			return refused()
		}
	}
	failed := 0
	for _, p := range ready {
		fmt.Printf("\n→ %s\n", p.Target.Name)
		last := time.Now()
		res := env.Execute(ctx, p, func(pr engine.Progress) {
			if time.Since(last) < time.Second || !isTTY() {
				return
			}
			last = time.Now()
			pct := 0
			if pr.TotalBytes > 0 {
				pct = int(100 * pr.Bytes / pr.TotalBytes)
			}
			fmt.Printf("\r  %3d%%  %s/%s  %s/s  %s\033[K", pct, human(pr.Bytes), human(pr.TotalBytes), human(int64(pr.Speed)), pr.Current)
		})
		fmt.Print("\r\033[K")
		if res.OK {
			fmt.Println("  ✔", res.Message)
		} else {
			failed++
			fmt.Println("  ✗", res.Message)
		}
		for _, w := range res.Warnings {
			fmt.Println("  !", w)
		}
	}
	if fill && failed == 0 {
		if err := env.FinishFill(ctx, ready); err != nil {
			return fmt.Errorf("finishing the fill run: %w", err)
		}
	}
	if failed+blocked+skipped > 0 {
		return fmt.Errorf("%d target(s) failed, %d blocked, %d skipped", failed, blocked, skipped)
	}
	return nil
}

// cmdMode shows or sets what a stream does with several targets.
func cmdMode(env *runner.Env, args []string) error {
	if len(args) < 1 || len(args) > 2 {
		return fmt.Errorf("usage: tines mode <stream> [mirror|fill]")
	}
	st := env.Cfg.Find(args[0])
	if st == nil {
		return fmt.Errorf("no stream named %q", args[0])
	}
	if len(args) == 2 {
		switch args[1] {
		case "mirror", "fill":
			st.Settings.Fill = args[1] == "fill"
		default:
			return fmt.Errorf("unknown mode %q: use mirror (full copy on every target) or fill (next target when one is full)", args[1])
		}
		if err := env.Cfg.Save(env.CfgPath); err != nil {
			return err
		}
	}
	fmt.Println(st.Settings.Mode())
	return nil
}

func cmdVerify(env *runner.Env, args []string) error {
	if len(args) != 1 {
		return fmt.Errorf("usage: tines verify <stream>")
	}
	st := env.Cfg.Find(args[0])
	if st == nil {
		return fmt.Errorf("no stream named %q", args[0])
	}
	ctx, cancel := ctxSignal()
	defer cancel()
	bad := 0
	for _, t := range st.Targets {
		fmt.Printf("verifying %s ... ", t.Name)
		v, err := env.Verify(ctx, *st, t)
		switch {
		case err != nil:
			bad++
			fmt.Println("error:", err)
		case v.OK():
			fmt.Printf("✔ identical (%d files)\n", v.Same)
		default:
			bad++
			fmt.Printf("✗ %d differ, %d missing on target, %d extra on target, %d errors\n", v.Differ, v.MissingOnTarget, v.ExtraOnTarget, v.Errors)
			for _, s := range v.Samples {
				fmt.Println("    ", s)
			}
		}
	}
	if bad > 0 {
		return fmt.Errorf("%d target(s) not in sync", bad)
	}
	return nil
}

func cmdStatus(env *runner.Env, args []string) error {
	streams := env.Cfg.Streams
	if len(args) > 0 {
		st := env.Cfg.Find(args[0])
		if st == nil {
			return fmt.Errorf("no stream named %q", args[0])
		}
		streams = []config.Stream{*st}
	}
	ctx, cancel := ctxSignal()
	defer cancel()
	for _, s := range streams {
		d, err := runner.Ping(ctx, s.Source.Spec)
		fmt.Printf("%s  source %s\n", s.Name, connStr(d, err))
		for _, t := range s.Targets {
			d, err := runner.Ping(ctx, t.Spec)
			if err == nil || engine.Code(err) == engine.CodeDirNotFound {
				env.RefreshCapacity(ctx, t) // keep "capacity left" current
			}
			connected := err == nil || engine.Code(err) == engine.CodeDirNotFound
			var plan engine.Plan
			perr := fmt.Errorf("not connected")
			if connected {
				plan, perr = env.Check(ctx, s, t)
			}
			sync := "unknown"
			switch {
			case perr != nil:
			case plan.InSync():
				sync = "in sync"
			default:
				sync = fmt.Sprintf("behind: %d new/updated, %d to trash", plan.Copies, plan.Trashed)
			}
			left := ""
			if dev := env.State.Device(t.ID); dev.KnownCapacity() {
				left = "  " + human(dev.Free) + " left"
				if err != nil && engine.Code(err) != engine.CodeDirNotFound {
					left += " (last known)"
				}
			}
			fmt.Printf("  → %-14s %-26s %s%s\n", t.Name, connStr(d, err), sync, left)
		}
	}
	return nil
}

func connStr(d time.Duration, err error) string {
	if err == nil || engine.Code(err) == engine.CodeDirNotFound {
		if err != nil {
			return "● reachable (directory missing)"
		}
		return fmt.Sprintf("● connected %dms", d.Milliseconds())
	}
	return "○ unreachable"
}

// cronLine builds the crontab line for one stream. It names rclone because
// cron's PATH usually lacks the directory rclone is installed in. vars are
// further assignments for the command, their values already shell-quoted.
func cronLine(sched, rclone, exe, stream string, vars ...string) string {
	assigns := strings.Join(append([]string{"TINES_RCLONE=" + shellQuote(rclone)}, vars...), " ")
	cmd := fmt.Sprintf("%s %s run %s --yes", assigns, shellQuote(exe), shellQuote(stream))
	// cron reads "%" as a newline, even inside quotes, unless it is escaped
	return sched + " " + strings.ReplaceAll(cmd, "%", `\%`)
}

// shellQuote makes s one literal word for sh.
func shellQuote(s string) string { return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'" }

func cmdSchedule(env *runner.Env, args []string) error {
	if len(args) != 1 {
		return fmt.Errorf("usage: tines schedule <stream>")
	}
	st := env.Cfg.Find(args[0])
	if st == nil {
		return fmt.Errorf("no stream named %q", args[0])
	}
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	rclone, err := exec.LookPath(engine.Bin())
	if err != nil {
		return err
	}
	// TINES_RCLONE may be relative, and cron starts in the home directory
	if rclone, err = filepath.Abs(rclone); err != nil {
		return err
	}
	// cron does not see the shell's environment, so the line has to name these
	var vars []string
	for _, name := range []string{"TINES_CONFIG", "TINES_STATE_DIR"} {
		p := os.Getenv(name)
		if p == "" {
			continue
		}
		if p, err = filepath.Abs(p); err != nil {
			return err
		}
		vars = append(vars, name+"="+shellQuote(p))
	}
	sched := st.Settings.Schedule
	if sched == "" {
		sched = "0 3 * * *"
		fmt.Println("# no schedule set for this stream; example nightly at 03:00 (set `schedule:` in the config to change)")
	}
	fmt.Println("# Scheduled runs are unattended: safety confirmations cannot be given, so first-time target")
	fmt.Println("# initialisation or mass-delete plans will be skipped. Run once interactively first.")
	fmt.Println(cronLine(sched, rclone, exe, st.Name, vars...))
	return nil
}

func cmdDoctor() error {
	v, err := engine.Available()
	if err != nil {
		fmt.Println("✗", err)
		return err
	}
	fmt.Println("✔", v)
	fmt.Println("✔ config:", config.Path())
	fmt.Println("✔ state: ", state.Dir())
	return nil
}

func cmdExport(env *runner.Env, args []string) error {
	b, err := env.Cfg.Marshal()
	if err != nil {
		return err
	}
	if len(args) == 0 || args[0] == "-" {
		_, err = os.Stdout.Write(b)
		return err
	}
	return os.WriteFile(args[0], b, 0o600)
}

// import: from a file, or `--from <rclone spec>` (reads <spec>/.tines-meta/config.yaml).
func cmdImport(env *runner.Env, args []string) error {
	fs := flag.NewFlagSet("import", flag.ExitOnError)
	from := fs.String("from", "", "rclone path of a backup target to restore the config from")
	force := fs.Bool("force", false, "replace an existing non-empty config (a .bak is kept)")
	_ = fs.Parse(reorder(args))
	var data []byte
	var err error
	switch {
	case *from != "":
		data, err = engine.ReadFile(context.Background(), engine.Join(*from, engine.MetaDir+"/config.yaml"))
	case fs.NArg() == 1:
		data, err = os.ReadFile(fs.Arg(0))
	default:
		return fmt.Errorf("usage: tines import <file> | tines import --from <target-path> [--force]")
	}
	if err != nil {
		return err
	}
	c, err := config.Parse(data)
	if err != nil {
		return err
	}
	if (len(env.Cfg.Streams) > 0 || len(env.Cfg.Targets) > 0) && !*force {
		return fmt.Errorf("a config with %d stream(s) and %d target(s) already exists; use --force to replace it (the old one is kept as %s.bak)", len(env.Cfg.Streams), len(env.Cfg.Targets), env.CfgPath)
	}
	ctx, stop := ctxSignal()
	defer stop()
	if err := confirmNotify(ctx, c); err != nil {
		return err
	}
	c.Replaces(env.Cfg)
	if err := c.Save(env.CfgPath); err != nil {
		return err
	}
	fmt.Printf("imported %d stream(s) into %s\n", len(c.Streams), env.CfgPath)
	return nil
}

// confirmNotify asks before imported notify commands are kept, and drops them on
// anything but "y". They run through sh, and whoever can write to a target can
// edit the config mirrored there.
func confirmNotify(ctx context.Context, c *config.Config) error {
	settings := []*config.Settings{&c.Defaults}
	for i := range c.Streams {
		settings = append(settings, &c.Streams[i].Settings)
	}
	var commands []string
	for _, s := range settings {
		if s.NotifyCommand != "" && !slices.Contains(commands, s.NotifyCommand) {
			commands = append(commands, s.NotifyCommand)
		}
	}
	if len(commands) == 0 {
		return nil
	}
	fmt.Println("The imported config runs these commands when a backup fails:")
	for _, cmd := range commands {
		fmt.Printf("  %q\n", cmd)
	}
	answer, err := ask(ctx, "Keep them? [y/N] ")
	if err != nil {
		return err
	}
	if strings.EqualFold(answer, "y") {
		return nil
	}
	for _, s := range settings {
		s.NotifyCommand = ""
	}
	fmt.Println("Notify commands removed.")
	return nil
}

// reorder lets flags appear after the positional argument.
func reorder(args []string) []string {
	var flags, pos []string
	for i := 0; i < len(args); i++ {
		a := args[i]
		if strings.HasPrefix(a, "-") {
			flags = append(flags, a)
			if (a == "--target" || a == "-target" || a == "--from" || a == "-from") && i+1 < len(args) && !strings.Contains(a, "=") {
				i++
				flags = append(flags, args[i])
			}
		} else {
			pos = append(pos, a)
		}
	}
	return append(flags, pos...)
}

func isTTY() bool {
	fi, err := os.Stdout.Stat()
	return err == nil && fi.Mode()&os.ModeCharDevice != 0
}
