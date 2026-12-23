package secret

import (
	"bytes"
	"encoding/hex"
	"errors"
	"os"
	"slices"
	"strings"
	"testing"
)

type exitStatus int

func (e exitStatus) Error() string { return "security failed" }
func (e exitStatus) ExitCode() int { return int(e) }

const (
	notFound  = exitStatus(44)
	duplicate = exitStatus(45)
	denied    = exitStatus(51)
)

// fakeKeychain replaces the Keychain for one test and records the calls.
type fakeKeychain struct {
	item            string
	findErr, addErr error
	adds            []string // commands fed to "security -i"
}

func (f *fakeKeychain) run(args ...string) ([]byte, error) {
	if args[0] == "add-generic-password" {
		return nil, errors.New("the key must not be passed as an argument")
	}
	return []byte(f.item + "\n"), f.findErr
}

func (f *fakeKeychain) input(command string) ([]byte, error) {
	f.adds = append(f.adds, command)
	return nil, f.addErr
}

func setup(t *testing.T, f *fakeKeychain) {
	t.Helper()
	t.Setenv("TINES_CONFIG", t.TempDir()+"/config.yaml")
	use, sec, in := useKeychain, security, securityInput
	useKeychain, security, key = func() bool { return true }, f.run, nil
	securityInput = f.input
	t.Cleanup(func() { useKeychain, security, securityInput, key = use, sec, in, nil })
}

func TestKeyCreation(t *testing.T) {
	valid := hex.EncodeToString(bytes.Repeat([]byte{7}, 32))
	sealed := Prefix + strings.Repeat("A", 64)
	encrypt := func() error { _, err := Encrypt("hunter2"); return err }
	decrypt := func() error { _, err := Decrypt(sealed); return err }

	tests := []struct {
		name     string
		keychain fakeKeychain
		file     string // secret.key content before the call, "" = none
		op       func() error
		wantErr  bool
		wantAdds int
		wantFile bool // a key file exists afterwards
	}{
		{name: "encrypt creates a missing key", keychain: fakeKeychain{findErr: notFound}, op: encrypt, wantAdds: 1},
		{name: "decrypt never creates a key", keychain: fakeKeychain{findErr: notFound}, op: decrypt, wantErr: true},
		{name: "encrypt fails on a read failure", keychain: fakeKeychain{findErr: denied}, op: encrypt, wantErr: true},
		{name: "decrypt fails on a read failure", keychain: fakeKeychain{findErr: denied}, op: decrypt, wantErr: true},
		{name: "read failure without exit status", keychain: fakeKeychain{findErr: errors.New("cannot run")}, op: encrypt, wantErr: true},
		{name: "read failure does not fall back to the file", keychain: fakeKeychain{findErr: denied}, file: valid, op: encrypt, wantErr: true, wantFile: true},
		{name: "invalid Keychain item is kept", keychain: fakeKeychain{item: "abc"}, op: encrypt, wantErr: true},
		{name: "existing Keychain item is used", keychain: fakeKeychain{item: valid}, op: encrypt},
		{name: "key file is used when the Keychain has none", keychain: fakeKeychain{findErr: notFound}, file: valid, op: encrypt, wantFile: true},
		{name: "invalid key file is kept", keychain: fakeKeychain{findErr: notFound}, file: "abc", op: encrypt, wantErr: true, wantFile: true},
		{name: "item added meanwhile", keychain: fakeKeychain{findErr: notFound, addErr: duplicate}, op: encrypt, wantErr: true, wantAdds: 1},
		{name: "unwritable Keychain falls back to the file", keychain: fakeKeychain{findErr: notFound, addErr: denied}, op: encrypt, wantAdds: 1, wantFile: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := tt.keychain
			setup(t, &f)
			if tt.file != "" {
				if err := os.WriteFile(keyFile(), []byte(tt.file), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			if err := tt.op(); (err != nil) != tt.wantErr {
				t.Fatalf("err = %v, want error %v", err, tt.wantErr)
			}
			if len(f.adds) != tt.wantAdds {
				t.Fatalf("adds = %v, want %d", f.adds, tt.wantAdds)
			}
			for _, a := range f.adds {
				if slices.Contains(strings.Fields(a), "-U") {
					t.Fatalf("add overwrites an existing item: %v", a)
				}
			}
			b, err := os.ReadFile(keyFile())
			if (err == nil) != tt.wantFile {
				t.Fatalf("key file read: %v, want file %v", err, tt.wantFile)
			}
			if tt.file != "" && string(b) != tt.file {
				t.Fatalf("key file changed to %q", b)
			}
		})
	}
}

func TestUnreadableKeyFile(t *testing.T) {
	f := &fakeKeychain{findErr: notFound}
	setup(t, f)
	// A directory in place of the file fails to read, also as root.
	if err := os.Mkdir(keyFile(), 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := Encrypt("hunter2"); err == nil {
		t.Fatal("want error")
	}
	if len(f.adds) != 0 {
		t.Fatalf("created a key: %v", f.adds)
	}
}

// The stored command must carry the very key that sealed the value.
func TestNewKeyIsStoredThroughStdin(t *testing.T) {
	f := &fakeKeychain{findErr: notFound}
	setup(t, f)
	enc, err := Encrypt("hunter2")
	if err != nil {
		t.Fatal(err)
	}
	if len(f.adds) != 1 {
		t.Fatalf("adds = %q, want 1", f.adds)
	}
	stored, ok := strings.CutPrefix(f.adds[0], "add-generic-password -s tines -a master-key -w ")
	if !ok || !strings.HasSuffix(stored, "\n") {
		t.Fatalf("command = %q", f.adds[0])
	}
	f.item, f.findErr, key = strings.TrimSuffix(stored, "\n"), nil, nil
	if p, err := Decrypt(enc); err != nil || p != "hunter2" {
		t.Fatalf("decrypt with the stored key: %q, %v", p, err)
	}
}
