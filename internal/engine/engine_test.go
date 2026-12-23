package engine

import (
	"os"
	"path/filepath"

	"context"
	"github.com/chriha/tines/internal/config"
	"strings"
	"testing"

	"github.com/chriha/tines/internal/rclonetest"
	"github.com/chriha/tines/internal/secret"
)

// envMap turns a command environment into a map; later entries win.
func envMap(env []string) map[string]string {
	m := map[string]string{}
	for _, e := range env {
		k, v, _ := strings.Cut(e, "=")
		m[k] = v
	}
	return m
}

func TestCommandPassesPasswordsByEnvironment(t *testing.T) {
	_, rcloneErr := Available()
	rclonetest.Require(t, rcloneErr)
	t.Setenv("TINES_CONFIG", t.TempDir()+"/config.yaml")
	t.Setenv("TINES_NO_KEYCHAIN", "1")
	encrypt := func(p string) string {
		enc, err := secret.Encrypt(p)
		if err != nil {
			t.Fatal(err)
		}
		return enc
	}
	one, two := encrypt("first"), encrypt("second")
	src := ":smb,host='h',user='u',pass='" + one + "':share"
	dst := ":smb,host='i',pass='" + two + "',domain='d':backup"
	cmd, err := command(context.Background(), "sync", src, dst, "--backup-dir", dst+"/trash")
	if err != nil {
		t.Fatal(err)
	}
	env := envMap(cmd.Env)
	// reveal returns the password of the remote arg names.
	reveal := func(arg, rest string) string {
		name, got, ok := strings.Cut(arg, ",")
		if !ok || got != rest {
			t.Fatalf("arg = %q, want a named remote followed by %q", arg, rest)
		}
		prefix := "RCLONE_CONFIG_" + strings.ToUpper(name) + "_"
		if env[prefix+"TYPE"] != "smb" {
			t.Fatalf("%sTYPE = %q", prefix, env[prefix+"TYPE"])
		}
		out, err := run(context.Background(), nil, "reveal", env[prefix+"PASS"])
		if err != nil {
			t.Fatal(err)
		}
		return strings.TrimSpace(string(out))
	}
	argv := cmd.Args[1:]
	if got := reveal(argv[1], "host='h',user='u':share"); got != "first" {
		t.Errorf("source password = %q", got)
	}
	if got := reveal(argv[2], "host='i',domain='d':backup"); got != "second" {
		t.Errorf("target password = %q", got)
	}
	if argv[4] != argv[2]+"/trash" {
		t.Errorf("backup dir %q is on another remote than %q", argv[4], argv[2])
	}
}

// rclone must accept a remote that only the environment defines.
func TestEncryptedSpecIsUsableByRclone(t *testing.T) {
	_, rcloneErr := Available()
	rclonetest.Require(t, rcloneErr)
	t.Setenv("TINES_CONFIG", t.TempDir()+"/config.yaml")
	t.Setenv("TINES_NO_KEYCHAIN", "1")
	enc, err := secret.Encrypt("s3cret")
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "a.txt"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	// The local backend ignores the password, so no server is needed.
	out, err := run(context.Background(), nil, "lsf", ":local,pass='"+enc+"':"+dir)
	if err != nil || strings.TrimSpace(string(out)) != "a.txt" {
		t.Fatalf("lsf = %q, %v", out, err)
	}
}

func TestEncryptedPasswordNeedsBackendSpec(t *testing.T) {
	_, err := command(context.Background(), "lsf", "nas,pass='enc:v1:abc':share")
	if err == nil {
		t.Fatal("want error")
	}
}

func TestExcludeFlagsIncludeSystemAndUser(t *testing.T) {
	got := strings.Join(excludeFlags([]string{" /Cache/** ", "", "*.tmp"}), " ")
	for _, want := range []string{"--exclude ._*", "--exclude .Spotlight-V100/**", "--exclude /Cache/**", "--exclude *.tmp"} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %q in %q", want, got)
		}
	}
}

func TestFreeLocal(t *testing.T) {
	_, rcloneErr := Available()
	rclonetest.Require(t, rcloneErr)
	d := t.TempDir()
	if f, ok := Free(context.Background(), d+"/not/created/yet"); !ok || f <= 0 {
		t.Fatalf("free = %d, %v", f, ok)
	}
}

func TestMarkExcluded(t *testing.T) {
	all := []PreviewFile{{Path: ".DS_Store"}, {Path: "a.txt"}, {Path: "big.iso"}}
	sys := []PreviewFile{{Path: "a.txt"}, {Path: "big.iso"}}
	full := []PreviewFile{{Path: "a.txt"}}
	got := markExcluded(all, sys, full)
	want := []string{ExcludedSystem, "", ExcludedRule}
	for i, f := range got {
		if f.Excluded != want[i] {
			t.Errorf("%s: got %q want %q", f.Path, f.Excluded, want[i])
		}
	}
}

func TestClassifyChangesUpdateVsNew(t *testing.T) {
	got := classifyChanges(
		[]Change{{"new", "b", 2}, {"new", "a", 1}},
		[]Change{{"trash", "c", 3}},
		map[string]bool{"a": true})
	if len(got) != 3 || got[0].Op != "update" || got[1].Op != "new" || got[2].Op != "trash" {
		t.Fatalf("unexpected: %+v", got)
	}
}

func TestPreviewSourceAndDryRunAgainstRealRclone(t *testing.T) {
	_, rcloneErr := Available()
	rclonetest.Require(t, rcloneErr)
	d := t.TempDir()
	src, dst := d+"/src", d+"/dst"
	for _, f := range []string{"src/a.txt", "src/sub/b.txt", "src/sub/skip.tmp", "src/.DS_Store", "dst/a.txt", "dst/gone.txt"} {
		if err := os.MkdirAll(filepath.Dir(d+"/"+f), 0o755); err != nil {
			t.Fatal(err)
		}
		content := "x"
		if f == "dst/a.txt" {
			content = "different size"
		}
		if err := os.WriteFile(d+"/"+f, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	ctx := context.Background()
	files, err := PreviewSource(ctx, src, []string{"*.tmp"})
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]string{}
	for _, f := range files {
		got[f.Path] = f.Excluded
	}
	want := map[string]string{"a.txt": "", "sub/b.txt": "", "sub/skip.tmp": ExcludedRule, ".DS_Store": ExcludedSystem}
	for p, w := range want {
		if g, ok := got[p]; !ok || g != w {
			t.Errorf("%s: got %q (present=%v), want %q", p, g, ok, w)
		}
	}
	plan, err := DryRun(ctx, src, dst, dst+"/.tines-trash/x", config.Settings{Excludes: []string{"*.tmp"}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	ops := map[string]string{}
	for _, c := range plan.Files {
		ops[c.Path] = c.Op
	}
	if ops["a.txt"] != "update" || ops["sub/b.txt"] != "new" || ops["gone.txt"] != "trash" || len(ops) != 3 {
		t.Fatalf("dry-run changes wrong: %+v", ops)
	}
}

func TestVerifyAgainstRealRclone(t *testing.T) {
	_, rcloneErr := Available()
	rclonetest.Require(t, rcloneErr)
	d := t.TempDir()
	t.Setenv("HOME", d)
	t.Setenv("RCLONE_CONFIG", filepath.Join(d, "rclone.conf"))
	src, same, empty := filepath.Join(d, "src"), filepath.Join(d, "same"), filepath.Join(d, "empty")
	for _, dir := range []string{src, same, empty} {
		if err := os.Mkdir(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for _, dir := range []string{src, same} {
		if err := os.WriteFile(filepath.Join(dir, "a.txt"), []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	tests := []struct {
		name    string
		dst     string
		wantErr bool
		wantOK  bool
	}{
		{name: "identical target", dst: same, wantOK: true},
		{name: "differences are a result", dst: empty},
		// nothing listens on port 1: rclone exits 1 without any output;
		// pass is the obscured form of the dummy password "x"
		{name: "unreachable target", dst: ":ftp,host=127.0.0.1,port=1,user=nobody,pass=U3uPZkjSGV_qzGD6wC69LAI:/backup", wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			v, err := Verify(context.Background(), src, tt.dst, config.Settings{}, nil)
			if (err != nil) != tt.wantErr {
				t.Fatalf("err = %v, want error %v", err, tt.wantErr)
			}
			if err == nil && v.OK() != tt.wantOK {
				t.Fatalf("OK = %v, want %v: %+v", v.OK(), tt.wantOK, v)
			}
		})
	}
}

func TestInspectIgnoresSystemFiles(t *testing.T) {
	_, rcloneErr := Available()
	rclonetest.Require(t, rcloneErr)
	system := []string{
		".Spotlight-V100/store.db", ".fseventsd/uuid", ".Trashes/501/old",
		"System Volume Information/WPSettings.dat", "$RECYCLE.BIN/desktop.ini",
		".DS_Store", "._photo.jpg", MarkerName,
	}
	tests := []struct {
		name      string
		files     []string
		dirs      []string
		wantState DirState
		wantItems int
	}{
		{name: "only system files", files: system, wantState: DirEmpty},
		{name: "only empty system directories", dirs: []string{".Spotlight-V100", ".fseventsd", ".Trashes"}, wantState: DirEmpty},
		{name: "system and user files", files: append([]string{"a.txt", "photos/b.jpg"}, system...), wantState: DirNonEmpty, wantItems: 2},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			d := t.TempDir()
			t.Setenv("RCLONE_CONFIG", filepath.Join(t.TempDir(), "rclone.conf"))
			for _, p := range tt.dirs {
				if err := os.MkdirAll(filepath.Join(d, p), 0o755); err != nil {
					t.Fatal(err)
				}
			}
			for _, p := range tt.files {
				p = filepath.Join(d, p)
				if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(p, []byte("x"), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			state, items, err := Inspect(context.Background(), d)
			if err != nil {
				t.Fatal(err)
			}
			if state != tt.wantState || items != tt.wantItems {
				t.Fatalf("Inspect = %v, %d, want %v, %d", state, items, tt.wantState, tt.wantItems)
			}
		})
	}
}
