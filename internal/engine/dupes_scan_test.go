package engine

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

const (
	sumA = "0cc175b9c0f1b6a831c399e269772661"
	sumB = "92eb5ffee6ae2fec3ad71c777531578f"
)

// dupeRclone fakes the listing and the two hashsum passes. It returns a reader
// for the names handed to a pass ("native" or "download").
func dupeRclone(t *testing.T, listing, native, download string) func(pass string) []string {
	t.Helper()
	dir := t.TempDir()
	t.Setenv("TINES_TEST_DIR", dir)
	fakeRclone(t, `if [ "$1" = lsjson ]; then
cat <<'OUT'
`+listing+`
OUT
exit 0
fi
if [ "$6" = --download ]; then
cp "$5" "$TINES_TEST_DIR/download"
`+download+`
fi
cp "$5" "$TINES_TEST_DIR/native"
`+native)
	return func(pass string) []string {
		b, err := os.ReadFile(filepath.Join(dir, pass))
		if os.IsNotExist(err) {
			return nil
		}
		if err != nil {
			t.Fatal(err)
		}
		return strings.Split(strings.TrimSuffix(string(b), "\n"), "\n")
	}
}

func groupPaths(groups []DupeGroup) []string {
	var p []string
	for _, g := range groups {
		for _, f := range g.Files {
			p = append(p, f.Path)
		}
	}
	return p
}

func printSums(sum string, paths ...string) string {
	var s string
	for _, p := range paths {
		s += "echo '" + sum + "  " + p + "'\n"
	}
	return s
}

func listing(names ...string) string {
	var e []string
	for _, n := range names {
		e = append(e, `{"Path":"`+n+`","Size":1,"ModTime":"2024-01-02T03:04:05Z"}`)
	}
	return "[" + strings.Join(e, ",") + "]"
}

// A name with a line break cannot go through hashsum's line-based input. It is
// counted as unchecked and never cut down to the name of another file.
func TestFindDuplicatesSkipsNamesWithLineBreaks(t *testing.T) {
	sent := dupeRclone(t, listing("a", "b", `a\nz`), printSums(sumA, "a", "b"), "exit 0")

	groups, skipped, err := FindDuplicates(context.Background(), "r:x")

	if err != nil || skipped != 1 {
		t.Fatalf("err = %v, skipped = %d, want nil, 1", err, skipped)
	}
	if got := groupPaths(groups); !slices.Equal(got, []string{"a", "b"}) {
		t.Errorf("grouped = %q, want a and b", got)
	}
	if got := sent("native"); !slices.Equal(got, []string{"a", "b"}) {
		t.Errorf("hashed = %q, want a and b", got)
	}
}

func TestFindDuplicatesHashPasses(t *testing.T) {
	tests := []struct {
		name             string
		native, download string
		downloaded       []string
		grouped          []string
		skipped          int
		wantErr          string
	}{
		{
			name:   "all sums native",
			native: printSums(sumA, "a", "b", "c"), download: "exit 0",
			grouped: []string{"a", "b", "c"},
		},
		{
			name:   "only files without a sum are downloaded",
			native: printSums(sumA, "a", "b"), download: printSums(sumA, "c") + "exit 0",
			downloaded: []string{"c"}, grouped: []string{"a", "b", "c"},
		},
		{
			name:   "no native hash at all falls back to download",
			native: "echo 'hash unsupported' >&2; exit 1", download: printSums(sumA, "a", "b", "c") + "exit 0",
			downloaded: []string{"a", "b", "c"}, grouped: []string{"a", "b", "c"},
		},
		{
			name:       "download error is returned with what was hashed",
			native:     printSums(sumA, "a", "b") + "exit 1",
			download:   "echo 'c: permission denied' >&2; exit 1",
			downloaded: []string{"c"}, grouped: []string{"a", "b"}, skipped: 1,
			wantErr: "c: permission denied",
		},
		{
			name:   "download error with nothing hashed",
			native: "exit 1", download: "echo 'connection lost' >&2; exit 1",
			downloaded: []string{"a", "b", "c"}, skipped: 3,
			wantErr: "connection lost",
		},
		{
			name:   "different content is not grouped",
			native: printSums(sumA, "a", "b") + printSums(sumB, "c"), download: "exit 0",
			grouped: []string{"a", "b"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			sent := dupeRclone(t, listing("a", "b", "c"), tt.native, tt.download)

			groups, skipped, err := FindDuplicates(context.Background(), "r:x")

			if tt.wantErr == "" && err != nil {
				t.Fatalf("err = %v", err)
			}
			if tt.wantErr != "" && (err == nil || !strings.Contains(err.Error(), tt.wantErr)) {
				t.Fatalf("err = %v, want %q", err, tt.wantErr)
			}
			if got := sent("download"); !slices.Equal(got, tt.downloaded) {
				t.Errorf("downloaded = %q, want %q", got, tt.downloaded)
			}
			if got := groupPaths(groups); !slices.Equal(got, tt.grouped) || skipped != tt.skipped {
				t.Errorf("grouped/skipped = %q/%d, want %q/%d", got, skipped, tt.grouped, tt.skipped)
			}
		})
	}
}
