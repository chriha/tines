package endpoint

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestOverlap(t *testing.T) {
	d := t.TempDir()
	a, b := filepath.Join(d, "a"), filepath.Join(d, "a", "sub")
	_ = os.MkdirAll(b, 0o755)
	if !Overlap(a, b) || !Overlap(b, a) || !Overlap(a, a) {
		t.Fatal("nested/same paths must overlap")
	}
	if Overlap(filepath.Join(d, "a"), filepath.Join(d, "ab")) {
		t.Fatal("siblings with common prefix must not overlap")
	}
	link := filepath.Join(d, "link")
	_ = os.Symlink(a, link)
	if !Overlap(link, b) {
		t.Fatal("symlink to parent must overlap")
	}
}

func TestUnmountedVolume(t *testing.T) {
	if _, bad := UnmountedVolume("/Volumes/definitely-not-mounted-xyz/photos"); !bad {
		t.Fatal("expected unmounted volume to be detected")
	}
	if _, bad := UnmountedVolume(t.TempDir()); bad {
		t.Fatal("temp dir is not a removable volume")
	}
}

func TestBuildAndDisplay(t *testing.T) {
	ep, err := Build(context.Background(), "sftp", map[string]string{"host": "h.example", "user": "me", "port": "2222", "path": "/srv/x"})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(ep.Spec, "host='h.example'") || !strings.HasSuffix(ep.Spec, ":/srv/x") {
		t.Fatalf("bad spec %q", ep.Spec)
	}
	if got := Display(ep); got != "sftp://me@h.example/srv/x" {
		t.Fatalf("display = %q", got)
	}
	if _, err := Build(context.Background(), "local", map[string]string{"path": ""}); err == nil {
		t.Fatal("empty path must fail")
	}
}

func TestVolumeRootOnlyForMountedRemovableVolumes(t *testing.T) {
	if _, ok := VolumeRoot(t.TempDir()); ok {
		t.Fatal("a plain folder is not a removable volume")
	}
	if _, ok := VolumeRoot("/Volumes/tines-test-unplugged/x"); ok {
		t.Fatal("an unmounted volume has no root to unmount")
	}
	if _, ok := VolumeRoot(":sftp,host='h':/x"); ok {
		t.Fatal("remotes are not volumes")
	}
}

func TestOverlapRemotes(t *testing.T) {
	const (
		smb  = ":smb,host='nas.local',user='me',pass='enc:v1:aaa',domain='WORKGROUP':"
		smb2 = ":smb,host='NAS.local',user='me',pass='enc:v1:bbb':"
		sftp = ":sftp,host='h',user='me',port='22',key_use_agent=true:"
		dav  = ":webdav,url='https://a.example/dav',pass='x':"
	)
	tests := []struct {
		name, a, b string
		want       bool
	}{
		{"smb parent with other ciphertext", smb + "media", smb2 + "media/photos", true},
		{"smb explicit default port", smb + "media", ":smb,host='nas.local',user='me',port='445':media", true},
		{"smb paths ignore case", smb + "Media/Photos", smb2 + "media/photos", true},
		{"smb siblings", smb + "media/a", smb2 + "media/ab", false},
		{"smb other host", smb + "media", ":smb,host='other',user='me':media", false},
		{"smb other user", smb + "media", ":smb,host='nas.local',user='you':media", false},
		{"sftp key file vs agent", sftp + "/srv", ":sftp,host='h',user='me',key_file='/k':/srv/x", true},
		{"sftp other port", sftp + "/srv", ":sftp,host='h',user='me',port='2222':/srv", false},
		{"sftp paths keep case", sftp + "/Srv", sftp + "/srv", false},
		{"other protocol", sftp + "/media", smb + "media", false},
		{"quoted delimiters in a value", ":sftp,host='h',user='a''b,c:d':/srv", ":sftp,user='a''b,c:d',host='h':/srv/x", true},
		{"backend without host, same url", dav + "a", ":webdav,url='https://a.example/dav',pass='y':a/b", true},
		{"backend without host, other url", dav + "a", ":webdav,url='https://b.example/dav':a", false},
		{"remote root contains folder", "nas:", "nas:backup", true},
		{"built remote root", "nas:/", "nas:backup/", true},
		{"remote parent", "nas:backup", "nas:backup/photos/", true},
		{"remote siblings", "nas:backup", "nas:backup2", false},
		{"other remote", "nas:", "other:backup", false},
		{"remote vs local", "nas:", "/backup", false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := Overlap(tt.a, tt.b); got != tt.want {
				t.Errorf("Overlap(%q, %q) = %v, want %v", tt.a, tt.b, got, tt.want)
			}
			if got := Overlap(tt.b, tt.a); got != tt.want {
				t.Errorf("Overlap(%q, %q) = %v, want %v", tt.b, tt.a, got, tt.want)
			}
		})
	}
}

func TestOverlapLocalCase(t *testing.T) {
	d := t.TempDir()
	if err := os.MkdirAll(filepath.Join(d, "Photos"), 0o755); err != nil {
		t.Fatal(err)
	}
	// Whether differently cased names are one directory depends on the volume.
	_, err := os.Stat(filepath.Join(d, "photos"))
	insensitive := err == nil
	tests := []struct {
		name, a, b string
		want       bool
	}{
		{"same directory", "Photos", "photos", insensitive},
		{"nested, child not created yet", "Photos", "photos/new", insensitive},
		{"parent cased differently", "PHOTOS/new", "Photos", insensitive},
		{"neither created yet", "New", "new/sub", runtime.GOOS == "darwin"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			a, b := filepath.Join(d, tt.a), filepath.Join(d, tt.b)
			if got := Overlap(a, b); got != tt.want {
				t.Errorf("Overlap(%q, %q) = %v, want %v", a, b, got, tt.want)
			}
		})
	}
}
