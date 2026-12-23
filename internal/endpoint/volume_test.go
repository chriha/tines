package endpoint

import (
	"context"
	"slices"
	"strings"
	"testing"
)

func TestParseMountinfo(t *testing.T) {
	data := "22 1 8:2 / / rw - ext4 /dev/sda2 rw\n" +
		"90 22 8:17 / /media/USB rw,nosuid shared:50 - vfat /dev/sdb1 rw\n" +
		"91 22 8:33 / /media/me/My\\040Disk\\134x rw - vfat /dev/sdc1 rw\n" +
		"garbage\n"
	want := []string{"/", "/media/USB", `/media/me/My Disk\x`}
	if got := parseMountinfo(data); !slices.Equal(got, want) {
		t.Fatalf("parseMountinfo = %q, want %q", got, want)
	}
}

// The paths below do not exist on the test machine, so only the mount table
// can say that one of them is mounted.
func TestVolumeFromMountTable(t *testing.T) {
	const p = "/media/tines-test"
	tests := []struct {
		name, path      string
		mounts          []string
		root, unmounted string
	}{
		{"new subfolder on a one-level mount", p + "/new", []string{"/", p}, p, ""},
		{"the mount point itself", p, []string{"/", p}, p, ""},
		{"two-level mount", p + "/disk/photos", []string{"/", p + "/disk"}, p + "/disk", ""},
		{"mount inside a drive", p + "/disk/sub/x", []string{"/", p + "/disk", p + "/disk/sub/x"}, p + "/disk", ""},
		{"deepest drive-level mount", p + "/disk/x", []string{p + "/disk", p}, p + "/disk", ""},
		{"unplugged", p + "/disk/photos", []string{"/"}, "", p + "/disk"},
		{"sibling of a mounted drive", p + "/disk2/x", []string{"/", p + "/disk"}, "", p + "/disk2"},
		{"per-user directory is not a drive", "/run/media/tines-test/disk/x", []string{"/", "/run/media/tines-test"}, "", "/run/media/tines-test/disk"},
		{"mount outside the removable directories", "/home/tines-test/x", []string{"/", "/home/tines-test"}, "", ""},
		{"no mount table", "/Volumes/tines-test/x", nil, "", "/Volumes/tines-test"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if root, ok := volumeRoot(tt.path, tt.mounts); root != tt.root || ok != (tt.root != "") {
				t.Errorf("volumeRoot = %q, %v, want %q", root, ok, tt.root)
			}
			if root, bad := unmountedVolume(tt.path, tt.mounts); root != tt.unmounted || bad != (tt.unmounted != "") {
				t.Errorf("unmountedVolume = %q, %v, want %q", root, bad, tt.unmounted)
			}
		})
	}
}

func TestBuildSFTPPath(t *testing.T) {
	tests := []struct {
		path string
		ok   bool
	}{
		{"/srv/x", true},
		{"  /srv/x  ", true},
		{"backups/photos", false},
		{"~", false},
		{"~/x", false},
	}
	for _, tt := range tests {
		t.Run(tt.path, func(t *testing.T) {
			ep, err := Build(context.Background(), "sftp", map[string]string{"host": "h", "user": "me", "port": "22", "path": tt.path})
			if !tt.ok {
				if err == nil || !strings.Contains(err.Error(), "must start with /") {
					t.Fatalf("want a rejection, got spec %q, err %v", ep.Spec, err)
				}
				return
			}
			if err != nil || !strings.HasSuffix(ep.Spec, ":/srv/x") {
				t.Fatalf("spec %q, err %v", ep.Spec, err)
			}
		})
	}
}
