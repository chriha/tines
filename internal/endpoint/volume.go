package endpoint

import (
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
)

// volRe matches the usual place of a removable volume. It decides only where
// the mount table cannot: macOS, or a volume that is not mounted.
var volRe = regexp.MustCompile(`^(/Volumes/[^/]+|/media/[^/]+/[^/]+|/run/media/[^/]+/[^/]+)(/|$)`)

// driveRe matches the mount points that count as removable volumes; udisks
// uses one or two levels below /media.
var driveRe = regexp.MustCompile(`^(/Volumes/[^/]+|/media/[^/]+(/[^/]+)?|/run/media/[^/]+/[^/]+)$`)

var mountinfoEscapes = strings.NewReplacer(`\040`, " ", `\011`, "\t", `\012`, "\n", `\134`, `\`)

// mountPoints returns the mount table, or nil where there is none to read
// (macOS).
func mountPoints() []string {
	data, err := os.ReadFile("/proc/self/mountinfo")
	if err != nil {
		return nil
	}
	return parseMountinfo(string(data))
}

// parseMountinfo returns the mount points listed in a Linux mountinfo file.
func parseMountinfo(data string) []string {
	var mounts []string
	for line := range strings.Lines(data) {
		if f := strings.Fields(line); len(f) > 4 {
			mounts = append(mounts, mountinfoEscapes.Replace(f[4]))
		}
	}
	return mounts
}

// mountedDrive returns the deepest mounted removable volume containing p.
func mountedDrive(p string, mounts []string) (string, bool) {
	for {
		if driveRe.MatchString(p) && slices.Contains(mounts, p) {
			return p, true
		}
		parent := filepath.Dir(p)
		if parent == p {
			return "", false
		}
		p = parent
	}
}

// UnmountedVolume returns the mount root when spec points inside a removable
// volume path whose mount point does not exist (drive unplugged).
func UnmountedVolume(spec string) (string, bool) {
	if !IsLocal(spec) {
		return "", false
	}
	return unmountedVolume(resolve(spec), mountPoints())
}

// unmountedVolume is UnmountedVolume for a resolved path and a mount table.
func unmountedVolume(p string, mounts []string) (string, bool) {
	if _, ok := mountedDrive(p, mounts); ok {
		return "", false
	}
	m := volRe.FindStringSubmatch(p)
	if m == nil {
		return "", false
	}
	if _, err := os.Stat(m[1]); err != nil {
		return m[1], true
	}
	return "", false
}

// VolumeRoot returns the mount point of the removable volume spec lives on
// (/Volumes/X, /media/X, /media/user/X, ...) when it is currently mounted.
func VolumeRoot(spec string) (string, bool) {
	if !IsLocal(spec) {
		return "", false
	}
	return volumeRoot(resolve(spec), mountPoints())
}

// volumeRoot is VolumeRoot for a resolved path and a mount table.
func volumeRoot(p string, mounts []string) (string, bool) {
	if len(mounts) > 0 {
		return mountedDrive(p, mounts)
	}
	m := volRe.FindStringSubmatch(p)
	if m == nil {
		return "", false
	}
	if _, err := os.Stat(m[1]); err != nil {
		return "", false
	}
	return m[1], true
}
