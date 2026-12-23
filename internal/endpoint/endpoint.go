// Package endpoint turns friendly wizard answers into rclone specs and
// provides display/overlap helpers.
package endpoint

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"syscall"

	"github.com/chriha/tines/internal/config"
	"github.com/chriha/tines/internal/secret"
)

type Field struct {
	Key, Label, Placeholder, Default string
	Secret, Optional                 bool
}

type Kind struct {
	ID, Label, Hint string
	Fields          []Field
}

var Kinds = []Kind{
	{ID: "local", Label: "Local folder / external drive", Hint: "A directory on this machine, including mounted drives and mounted network shares.",
		Fields: []Field{{Key: "path", Label: "Path", Placeholder: "/Volumes/Backup/photos"}}},
	{ID: "sftp", Label: "Server over SSH (SFTP)", Hint: "Uses your ssh-agent, or an optional key file. Passwords are not stored.",
		Fields: []Field{
			{Key: "host", Label: "Host", Placeholder: "server.example.com"},
			{Key: "user", Label: "User", Placeholder: "me"},
			{Key: "port", Label: "Port", Default: "22"},
			{Key: "path", Label: "Remote path", Placeholder: "/srv/backups/photos"},
			{Key: "key", Label: "Key file (optional)", Placeholder: "~/.ssh/id_ed25519", Optional: true}}},
	{ID: "smb", Label: "SMB / Windows network share", Hint: "The password is stored encrypted (AES-256-GCM); the key lives in your Keychain or a 0600 key file.",
		Fields: []Field{
			{Key: "host", Label: "Host", Placeholder: "nas.local"},
			{Key: "user", Label: "User", Placeholder: "me"},
			{Key: "pass", Label: "Password", Secret: true},
			{Key: "domain", Label: "Domain (optional)", Default: "WORKGROUP", Optional: true},
			{Key: "path", Label: "Share and path", Placeholder: "media/photos"}}},
	{ID: "remote", Label: "Existing rclone remote", Hint: "Anything you configured with `rclone config`: S3, B2, Google Drive, WebDAV, ...",
		Fields: []Field{{Key: "path", Label: "Remote:path", Placeholder: "mynas:backups/photos"}}},
}

func KindByID(id string) Kind {
	for _, k := range Kinds {
		if k.ID == id {
			return k
		}
	}
	return Kinds[0]
}

func quote(v string) string { return "'" + strings.ReplaceAll(v, "'", "''") + "'" }

func ExpandHome(p string) string {
	if p == "~" || strings.HasPrefix(p, "~/") {
		h, _ := os.UserHomeDir()
		return filepath.Join(h, strings.TrimPrefix(p, "~"))
	}
	return p
}

// Build validates the answers and returns an endpoint.
func Build(ctx context.Context, kind string, v map[string]string) (config.Endpoint, error) {
	for _, f := range KindByID(kind).Fields {
		if !f.Optional && strings.TrimSpace(v[f.Key]) == "" {
			return config.Endpoint{}, fmt.Errorf("%s is required", f.Label)
		}
	}
	p := strings.TrimSpace(v["path"])
	switch kind {
	case "local":
		p = ExpandHome(p)
		if !filepath.IsAbs(p) {
			abs, err := filepath.Abs(p)
			if err != nil {
				return config.Endpoint{}, err
			}
			p = abs
		}
		return config.Endpoint{Kind: kind, Spec: filepath.Clean(p)}, nil
	case "sftp":
		s := ":sftp,host=" + quote(v["host"]) + ",user=" + quote(v["user"]) + ",port=" + quote(orDefault(v["port"], "22"))
		if k := strings.TrimSpace(v["key"]); k != "" {
			s += ",key_file=" + quote(ExpandHome(k))
		} else {
			s += ",key_use_agent=true"
		}
		if !strings.HasPrefix(p, "/") {
			p = "/" + p
		}
		return config.Endpoint{Kind: kind, Spec: s + ":" + p}, nil
	case "smb":
		ob, err := secret.Encrypt(v["pass"])
		if err != nil {
			return config.Endpoint{}, fmt.Errorf("encrypt password: %w", err)
		}
		s := ":smb,host=" + quote(v["host"]) + ",user=" + quote(v["user"]) + ",pass=" + quote(ob)
		if d := strings.TrimSpace(v["domain"]); d != "" {
			s += ",domain=" + quote(d)
		}
		return config.Endpoint{Kind: kind, Spec: s + ":" + strings.TrimPrefix(p, "/")}, nil
	case "remote":
		if !strings.Contains(p, ":") {
			return config.Endpoint{}, fmt.Errorf("expected remote:path, e.g. mynas:backups")
		}
		return config.Endpoint{Kind: kind, Spec: p}, nil
	}
	return config.Endpoint{}, fmt.Errorf("unknown kind %q", kind)
}

func orDefault(v, d string) string {
	if strings.TrimSpace(v) == "" {
		return d
	}
	return strings.TrimSpace(v)
}

var passRe = regexp.MustCompile(`pass='[^']*'`)

// Display is a human-friendly, secret-free rendering of a spec.
func Display(e config.Endpoint) string {
	s := e.Spec
	if !strings.HasPrefix(s, ":") {
		return s
	}
	s = passRe.ReplaceAllString(s, "pass=***")
	host, user := field(s, "host"), field(s, "user")
	i := strings.LastIndex(s, "':")
	if i < 0 {
		i = strings.Index(s[1:], ":")
		if i < 0 {
			return s
		}
		i++
	} else {
		i++
	}
	path := s[i+1:]
	proto := strings.SplitN(s[1:], ",", 2)[0]
	if user != "" {
		return fmt.Sprintf("%s://%s@%s/%s", proto, user, host, strings.TrimPrefix(path, "/"))
	}
	return fmt.Sprintf("%s://%s/%s", proto, host, strings.TrimPrefix(path, "/"))
}

func field(s, key string) string {
	m := regexp.MustCompile(key + `='((?:[^']|'')*)'`).FindStringSubmatch(s)
	if m == nil {
		return ""
	}
	return strings.ReplaceAll(m[1], "''", "'")
}

func IsLocal(spec string) bool {
	return strings.HasPrefix(spec, "/") || strings.HasPrefix(spec, "~") || strings.HasPrefix(spec, ".")
}

// Overlap reports whether a and b are the same location or one is inside the other.
func Overlap(a, b string) bool {
	if IsLocal(a) != IsLocal(b) {
		return false
	}
	if IsLocal(a) {
		a, b = resolve(a), resolve(b)
		return within(a, b) || within(b, a)
	}
	ka, pa := location(a)
	kb, pb := location(b)
	n := min(len(pa), len(pb))
	return ka == kb && slices.Equal(pa[:n], pb[:n])
}

// within reports whether the local path p is dir or lies inside it.
func within(dir, p string) bool {
	for {
		if samePath(dir, p) {
			return true
		}
		parent := filepath.Dir(p)
		if parent == p {
			return false
		}
		p = parent
	}
}

// samePath compares by file identity, so the volume decides whether case
// matters. Names that do not exist yet ignore case on macOS.
func samePath(a, b string) bool {
	ia, ra := existing(a)
	ib, rb := existing(b)
	if runtime.GOOS == "darwin" {
		ra, rb = strings.ToLower(ra), strings.ToLower(rb)
	}
	return os.SameFile(ia, ib) && ra == rb
}

// existing splits p into its deepest existing ancestor and the remainder.
func existing(p string) (os.FileInfo, string) {
	rest := ""
	for {
		fi, err := os.Stat(p)
		if err == nil {
			return fi, rest
		}
		parent := filepath.Dir(p)
		if parent == p {
			return nil, filepath.Join(p, rest)
		}
		rest = filepath.Join(filepath.Base(p), rest)
		p = parent
	}
}

// credentials are the rclone options that never change which files are reached.
var credentials = []string{"pass", "password", "password2", "key", "key_pem", "key_file", "key_file_pass",
	"key_use_agent", "token", "bearer_token", "session_token", "client_secret", "access_key_id", "secret_access_key"}

var defaultPorts = map[string]string{"ftp": "21", "sftp": "22", "smb": "445"}

// location normalizes a remote spec into the server it points at and the path
// segments below it, leaving out credentials.
func location(spec string) (string, []string) {
	fields, p := splitSpec(spec)
	var id []string
	if len(fields) > 0 {
		proto, opts := fields[0], map[string]string{}
		for _, f := range fields[1:] {
			k, v, _ := strings.Cut(f, "=")
			opts[k] = unquote(v)
		}
		port, server := defaultPorts[proto]
		switch {
		case server && strings.HasPrefix(spec, ":"):
			id = []string{proto, strings.ToLower(opts["host"]), opts["user"], orDefault(opts["port"], port)}
			if proto == "smb" { // SMB names are case-insensitive
				p = strings.ToLower(p)
			}
		default:
			id = []string{proto}
			for _, k := range slices.Sorted(maps.Keys(opts)) {
				if !slices.Contains(credentials, k) {
					id = append(id, k, opts[k])
				}
			}
		}
	}
	segs := strings.FieldsFunc(path.Clean("/"+p), func(r rune) bool { return r == '/' })
	return fmt.Sprintf("%q", id), segs
}

// splitSpec splits "[:]name[,key=value...]:path" into the name with its options
// and the path. Delimiters inside quoted values do not count.
func splitSpec(spec string) (fields []string, p string) {
	s := strings.TrimPrefix(spec, ":")
	var q byte
	start := 0
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case q != 0:
			if c == q {
				if i+1 < len(s) && s[i+1] == q {
					i++ // doubled quote is a literal one
				} else {
					q = 0
				}
			}
		case (c == '\'' || c == '"') && i > 0 && s[i-1] == '=':
			q = c
		case c == ',':
			fields = append(fields, s[start:i])
			start = i + 1
		case c == ':':
			return append(fields, s[start:i]), s[i+1:]
		}
	}
	return nil, spec
}

func unquote(v string) string {
	if len(v) < 2 || (v[0] != '\'' && v[0] != '"') || v[len(v)-1] != v[0] {
		return v
	}
	q := v[:1]
	return strings.ReplaceAll(v[1:len(v)-1], q+q, q)
}

// resolve cleans a local path and resolves symlinks of the deepest existing ancestor.
func resolve(p string) string {
	p = filepath.Clean(ExpandHome(p))
	if abs, err := filepath.Abs(p); err == nil {
		p = abs
	}
	rest := ""
	cur := p
	for {
		if r, err := filepath.EvalSymlinks(cur); err == nil {
			return filepath.Join(r, rest)
		}
		parent := filepath.Dir(cur)
		if parent == cur {
			return p
		}
		rest = filepath.Join(filepath.Base(cur), rest)
		cur = parent
	}
}

var volRe = regexp.MustCompile(`^(/Volumes/[^/]+|/media/[^/]+/[^/]+|/run/media/[^/]+/[^/]+)(/|$)`)

// UnmountedVolume returns the mount root when spec points inside a removable
// volume path whose mount point does not exist (drive unplugged).
func UnmountedVolume(spec string) (string, bool) {
	if !IsLocal(spec) {
		return "", false
	}
	m := volRe.FindStringSubmatch(resolve(spec))
	if m == nil {
		return "", false
	}
	if _, err := os.Stat(m[1]); err != nil {
		return m[1], true
	}
	return "", false
}

// VolumeRoot returns the mount point of the removable volume spec lives on
// (/Volumes/X, /media/user/X, ...) when it is currently mounted.
func VolumeRoot(spec string) (string, bool) {
	if !IsLocal(spec) {
		return "", false
	}
	m := volRe.FindStringSubmatch(resolve(spec))
	if m == nil {
		return "", false
	}
	if _, err := os.Stat(m[1]); err != nil {
		return "", false
	}
	return m[1], true
}

// Disk identifies the filesystem a local spec lives on, or will once its
// folders are created. Mounted network shares count as filesystems too.
func Disk(spec string) (uint64, bool) {
	if !IsLocal(spec) {
		return 0, false
	}
	p := resolve(spec)
	for {
		fi, err := os.Stat(p)
		if err == nil {
			st, ok := fi.Sys().(*syscall.Stat_t)
			if !ok {
				return 0, false
			}
			return uint64(st.Dev), true
		}
		parent := filepath.Dir(p)
		if !errors.Is(err, fs.ErrNotExist) || parent == p {
			return 0, false
		}
		p = parent
	}
}

// Unmount asks the OS to unmount a volume. It fails (and changes nothing)
// while files on it are in use.
func Unmount(ctx context.Context, root string) error {
	var cmd *exec.Cmd
	if runtime.GOOS == "darwin" {
		cmd = exec.CommandContext(ctx, "diskutil", "unmount", root)
	} else {
		cmd = exec.CommandContext(ctx, "umount", root)
	}
	out, err := cmd.CombinedOutput()
	if err != nil {
		msg := strings.TrimSpace(string(out))
		if msg == "" {
			msg = err.Error()
		}
		return fmt.Errorf("%s", msg)
	}
	return nil
}
