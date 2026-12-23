package engine

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/chriha/tines/internal/config"
)

// fakeRclone replaces rclone with a script that records its arguments, one per
// line, in the returned file and then runs body.
func fakeRclone(t *testing.T, body string) (argsFile string) {
	t.Helper()
	dir := t.TempDir()
	argsFile = filepath.Join(dir, "args")
	bin := filepath.Join(dir, "rclone")
	script := "#!/bin/sh\nprintf '%s\\n' \"$@\" >>\"$TINES_TEST_ARGS\"\n" + body + "\n"
	if err := os.WriteFile(bin, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("TINES_RCLONE", bin)
	t.Setenv("TINES_TEST_ARGS", argsFile)
	return argsFile
}

// Probes give up quickly; everything that moves or reads data keeps rclone's
// own retry and timeout defaults, so one hiccup does not fail a backup.
func TestNetworkFlagsPerOperation(t *testing.T) {
	ctx := context.Background()
	var s config.Settings
	only := []string{"a"}
	tests := []struct {
		name  string
		probe bool
		call  func()
	}{
		{"ping", true, func() { Ping(ctx, "r:x") }},
		{"inspect", true, func() { Inspect(ctx, "r:x") }},
		{"about", true, func() { About(ctx, "r:x") }},
		{"size", false, func() { Size(ctx, "r:x", nil) }},
		{"list for fill", false, func() { ListForFill(ctx, "r:x", s) }},
		{"list files", false, func() { ListFiles(ctx, "r:x", nil) }},
		{"list dirs", false, func() { ListDirs(ctx, "r:x") }},
		{"dry run", false, func() { DryRun(ctx, "r:x", "r:y", "r:t", s, nil) }},
		{"sync", false, func() { Sync(ctx, "r:x", "r:y", "r:t", s, nil, nil) }},
		{"verify", false, func() { Verify(ctx, "r:x", "r:y", s, nil) }},
		{"move to trash", false, func() { MoveToTrash(ctx, "r:x", "r:t", only) }},
		{"purge", false, func() { Purge(ctx, "r:x") }},
		{"read file", false, func() { ReadFile(ctx, "r:x") }},
		{"write file", false, func() { WriteFile(ctx, "r:x", []byte("d")) }},
		{"delete file", false, func() { DeleteFile(ctx, "r:x", "a") }},
		{"list duplicates", false, func() { listForDupes(ctx, "r:x") }},
		{"hash duplicates", false, func() { hashFiles(ctx, "r:x", only) }},
	}
	short := []string{"--contimeout", "--timeout", "--retries", "--low-level-retries"}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			argsFile := fakeRclone(t, "")
			tt.call()
			b, err := os.ReadFile(argsFile)
			if err != nil {
				t.Fatalf("rclone was not called: %v", err)
			}
			args := "\n" + string(b)
			for _, f := range short {
				if got := strings.Contains(args, "\n"+f+"\n"); got != tt.probe {
					t.Errorf("%s passed = %v, want %v", f, got, tt.probe)
				}
			}
		})
	}
}

// rclone retries a failed sync as a whole and logs every change again.
func TestDryRunCountsRetriedChangesOnce(t *testing.T) {
	const attempt = `{"skipped":"move","object":"a","size":4}
{"skipped":"copy","object":"a","size":2}
{"skipped":"copy","object":"b","size":3}
{"skipped":"move into backup dir","object":"c","size":5}
`
	fakeRclone(t, "cat >&2 <<'LOG'\n"+attempt+attempt+attempt+"LOG\nexit 1")
	p, err := DryRun(context.Background(), "r:x", "r:y", "r:t", config.Settings{}, nil)
	if Code(err) != 1 {
		t.Fatalf("err = %v, want exit 1", err)
	}
	if p.Copies != 2 || p.Updated != 1 || p.Trashed != 1 || p.Bytes != 5 {
		t.Errorf("copies/updated/trashed/bytes = %d/%d/%d/%d, want 2/1/1/5", p.Copies, p.Updated, p.Trashed, p.Bytes)
	}
	if len(p.Files) != 3 || len(p.Samples) != 3 {
		t.Errorf("files = %v, samples = %v, want 3 each", p.Files, p.Samples)
	}
}
