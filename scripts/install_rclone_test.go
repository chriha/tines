package scripts

import (
	"archive/zip"
	"crypto/sha256"
	"encoding/hex"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// fakeZip writes a release archive containing <name>/rclone and returns its SHA256.
func fakeZip(t *testing.T, path, name string) string {
	t.Helper()
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	w := zip.NewWriter(f)
	entry, err := w.Create(name + "/rclone")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := entry.Write([]byte("#!/bin/sh\n")); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

// The script runs with fake uname, curl and sudo, so nothing is downloaded or installed.
func TestInstallRclone(t *testing.T) {
	tests := []struct {
		name     string
		uname    string // "<system> <machine>"
		platform string // of the archive it must fetch; "" = none
		trusted  bool   // the pinned checksum is that of the served archive
		curlFail bool
		ok       bool
	}{
		{"linux installs a matching archive", "Linux x86_64", "linux-amd64", true, false, true},
		{"macos installs a matching archive", "Darwin arm64", "osx-arm64", true, false, true},
		{"linux rejects a changed archive", "Linux x86_64", "linux-amd64", false, false, false},
		{"macos rejects a changed archive", "Darwin arm64", "osx-arm64", false, false, false},
		{"failed download installs nothing", "Linux x86_64", "linux-amd64", true, true, false},
		{"unknown platform downloads nothing", "Linux riscv64", "", false, false, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			tmp := t.TempDir()
			src, err := os.ReadFile("install-rclone.sh")
			if err != nil {
				t.Fatal(err)
			}
			script := string(src)
			version := regexp.MustCompile(`(?m)^version=(\d+\.\d+\.\d+)$`).FindStringSubmatch(script)
			if version == nil {
				t.Fatal("script pins no version")
			}
			name := "rclone-v" + version[1] + "-" + tt.platform
			archive := filepath.Join(tmp, "served.zip")
			sum := fakeZip(t, archive, name)
			if tt.trusted {
				pin := regexp.MustCompile(`(platform=` + tt.platform + `\s+sha=)[0-9a-f]{64}`)
				if !pin.MatchString(script) {
					t.Fatalf("script pins no checksum for %s", tt.platform)
				}
				script = pin.ReplaceAllString(script, "${1}"+sum)
			}

			bin := filepath.Join(tmp, "bin")
			if err := os.Mkdir(bin, 0o700); err != nil {
				t.Fatal(err)
			}
			curl := `echo "$*" >>"$LOG/curl"; while [ "$1" != -o ]; do shift; done; cp "$LOG/served.zip" "$2"`
			if tt.curlFail {
				curl = "exit 22"
			}
			for file, body := range map[string]string{
				"uname":             `set -- "$1" $FAKE_UNAME; case $1 in -s) echo "$2" ;; -m) echo "$3" ;; esac`,
				"curl":              curl,
				"sudo":              `echo "$*" >>"$LOG/sudo"`,
				"install-rclone.sh": "",
			} {
				content := "#!/bin/sh\n" + body + "\n"
				if file == "install-rclone.sh" {
					content = script
				}
				if err := os.WriteFile(filepath.Join(bin, file), []byte(content), 0o700); err != nil {
					t.Fatal(err)
				}
			}

			cmd := exec.Command(filepath.Join(bin, "install-rclone.sh"))
			cmd.Env = []string{"PATH=" + bin + ":/usr/bin:/bin", "TMPDIR=" + tmp, "LOG=" + tmp, "FAKE_UNAME=" + tt.uname}
			out, err := cmd.CombinedOutput()
			if (err == nil) != tt.ok {
				t.Fatalf("ok = %v, want %v\n%s", err == nil, tt.ok, out)
			}

			fetched, err := os.ReadFile(filepath.Join(tmp, "curl"))
			if err != nil && !os.IsNotExist(err) {
				t.Fatal(err)
			}
			url := "https://downloads.rclone.org/v" + version[1] + "/" + name + ".zip"
			if wantFetch := tt.platform != "" && !tt.curlFail; strings.Contains(string(fetched), url) != wantFetch {
				t.Errorf("curl calls = %q, want %s: %v", fetched, url, wantFetch)
			}
			sudo, err := os.ReadFile(filepath.Join(tmp, "sudo"))
			if err != nil && !os.IsNotExist(err) {
				t.Fatal(err)
			}
			installed := strings.Contains(string(sudo), "/"+name+"/rclone /usr/local/bin/rclone")
			if installed != tt.ok || (!tt.ok && len(sudo) > 0) {
				t.Errorf("sudo calls = %q, want install: %v", sudo, tt.ok)
			}
		})
	}
}

func TestWorkflowsInstallPinnedRclone(t *testing.T) {
	read := func(t *testing.T, file string) string {
		t.Helper()
		data, err := os.ReadFile(filepath.Join("..", ".github", "workflows", file))
		if err != nil {
			t.Fatal(err)
		}
		return string(data)
	}
	for _, file := range []string{"ci.yml", "release.yml"} {
		t.Run(file, func(t *testing.T) {
			workflow := read(t, file)
			for _, want := range []string{"scripts/install-rclone.sh", "rclone version", "go test ./..."} {
				if !strings.Contains(workflow, want) {
					t.Errorf("missing %q", want)
				}
			}
			if strings.Contains(workflow, "rclone.org/install.sh") {
				t.Error("pipes the unverified install script")
			}
		})
	}
	t.Run("release job holds the write token but installs nothing", func(t *testing.T) {
		before, job, found := strings.Cut(read(t, "release.yml"), "\n  release:\n")
		if !found {
			t.Fatal("no release job")
		}
		if strings.Contains(before, "contents: write") || !strings.Contains(job, "contents: write") {
			t.Error("contents: write must be granted to the release job only")
		}
		if !strings.Contains(job, "needs: test") {
			t.Error("release job must wait for the tests")
		}
		if strings.Contains(job, "rclone") {
			t.Error("release job installs rclone")
		}
	})
}
