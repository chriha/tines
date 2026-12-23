package engine

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"regexp"
	"sort"
	"strings"
	"time"
)

// DupeFile is one file that has at least one byte-identical twin.
type DupeFile struct {
	Path    string // relative to the scanned root
	Size    int64
	ModTime time.Time
}

// DupeGroup is a set of files with identical content (same size and MD5).
// Files are ordered oldest first, so Files[0] is the likely original.
type DupeGroup struct {
	Hash  string
	Size  int64
	Files []DupeFile
}

// Reclaimable is the space freed by keeping one file of the group.
func (g DupeGroup) Reclaimable() int64 { return g.Size * int64(len(g.Files)-1) }

var md5Re = regexp.MustCompile(`^[0-9a-f]{32}$`)

// listForDupes lists every file below spec with size and modification time.
// OS-generated files and tines' reserved folders are left out. The listing is
// JSON because a file name may contain any separator, line breaks included.
func listForDupes(ctx context.Context, spec string) ([]DupeFile, error) {
	args := []string{"lsjson", "-R", "--files-only", "--no-mimetype"}
	for _, e := range append([]string{reserved}, SystemExcludes...) {
		args = append(args, "--exclude", e)
	}
	args = append(args, spec)
	out, err := run(ctx, nil, args...)
	if err != nil {
		return nil, err
	}
	var entries []struct {
		Path, ModTime string
		Size          int64
	}
	if err := json.Unmarshal(out, &entries); err != nil {
		return nil, fmt.Errorf("read file listing: %w", err)
	}
	files := make([]DupeFile, 0, len(entries))
	for _, e := range entries {
		f := DupeFile{Path: e.Path, Size: e.Size}
		if t, err := time.Parse(time.RFC3339Nano, e.ModTime); err == nil {
			f.ModTime = t.Local()
		}
		files = append(files, f)
	}
	return files, nil
}

// hashFiles returns the MD5 of each path. Backends that store MD5 themselves
// answer instantly; the files left without a sum are downloaded and hashed.
// On error the map still holds the sums that were obtained; it is nil only when
// ctx is done.
func hashFiles(ctx context.Context, spec string, paths []string) (map[string]string, error) {
	// hashsum reads and prints one name per line, so a name containing a line
	// break can be neither passed in nor read back: it stays without a sum.
	var want []string
	for _, p := range paths {
		if !strings.Contains(p, "\n") {
			want = append(want, p)
		}
	}
	sums := make(map[string]string, len(want))
	if len(want) == 0 {
		return sums, nil
	}
	// An error of the native pass only matters for files still without a sum,
	// and those are retried by download, which reports its own error.
	err := hashPass(ctx, spec, want, sums)
	var missing []string
	for _, p := range want {
		if _, ok := sums[p]; !ok {
			missing = append(missing, p)
		}
	}
	switch {
	case ctx.Err() != nil:
		return nil, ctx.Err()
	case len(missing) == 0:
		return sums, nil
	}
	err = hashPass(ctx, spec, missing, sums, "--download")
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	return sums, err
}

// hashPass runs one rclone hashsum over paths and adds what it reports to sums,
// also when it fails part way.
func hashPass(ctx context.Context, spec string, paths []string, sums map[string]string, flags ...string) error {
	list, err := os.CreateTemp("", "tines-dupes-*")
	if err != nil {
		return err
	}
	defer os.Remove(list.Name())
	_, err = list.WriteString(strings.Join(paths, "\n") + "\n")
	if cerr := list.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return err
	}
	args := append([]string{"hashsum", "md5", spec, "--files-from-raw", list.Name()}, flags...)
	out, err := run(ctx, nil, args...)
	for _, l := range strings.Split(string(out), "\n") {
		sum, path, ok := strings.Cut(l, "  ")
		if ok && md5Re.MatchString(sum) {
			sums[path] = sum
		}
	}
	return err
}

// FindDuplicates scans spec for files with identical content. Only files that
// share a size are hashed, so most files are never read. Zero-byte files are
// ignored. skipped counts files that could not be hashed. A hashing error is
// returned together with the groups found among the files that were hashed.
func FindDuplicates(ctx context.Context, spec string) (groups []DupeGroup, skipped int, err error) {
	files, err := listForDupes(ctx, spec)
	if err != nil {
		return nil, 0, err
	}
	bySize := map[int64][]DupeFile{}
	for _, f := range files {
		if f.Size > 0 {
			bySize[f.Size] = append(bySize[f.Size], f)
		}
	}
	var cand []string
	for _, fs := range bySize {
		if len(fs) > 1 {
			for _, f := range fs {
				cand = append(cand, f.Path)
			}
		}
	}
	if len(cand) == 0 {
		return nil, 0, nil
	}
	sort.Strings(cand)
	sums, hashErr := hashFiles(ctx, spec, cand)
	if sums == nil {
		return nil, 0, hashErr
	}
	byKey := map[string]*DupeGroup{}
	for size, fs := range bySize {
		if len(fs) < 2 {
			continue
		}
		for _, f := range fs {
			h, ok := sums[f.Path]
			if !ok {
				skipped++
				continue
			}
			k := fmt.Sprintf("%d:%s", size, h)
			g := byKey[k]
			if g == nil {
				g = &DupeGroup{Hash: h, Size: size}
				byKey[k] = g
			}
			g.Files = append(g.Files, f)
		}
	}
	for _, g := range byKey {
		if len(g.Files) < 2 {
			continue
		}
		sort.Slice(g.Files, func(i, j int) bool {
			a, b := g.Files[i], g.Files[j]
			if !a.ModTime.Equal(b.ModTime) {
				return a.ModTime.Before(b.ModTime)
			}
			return a.Path < b.Path
		})
		groups = append(groups, *g)
	}
	sort.Slice(groups, func(i, j int) bool {
		a, b := groups[i], groups[j]
		if a.Reclaimable() != b.Reclaimable() {
			return a.Reclaimable() > b.Reclaimable()
		}
		return a.Files[0].Path < b.Files[0].Path
	})
	return groups, skipped, hashErr
}

// DeleteFile permanently removes one file below spec. It is not moved to the
// trash: callers must have asked the user first.
func DeleteFile(ctx context.Context, spec, path string) error {
	_, err := run(ctx, nil, "deletefile", Join(spec, path))
	return err
}
