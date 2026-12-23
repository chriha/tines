// Package secret encrypts credentials stored in the config file.
//
// Secrets are sealed with AES-256-GCM. The master key lives in the macOS
// Keychain when available, otherwise in a 0600 key file next to the config, so
// the config file alone (a backup, a git repo, a mirrored copy on a target) is
// not enough to recover a password.
package secret

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"

	"github.com/chriha/tines/internal/config"
)

// Prefix marks an encrypted value. It contains no quote characters, so it is
// safe inside an rclone connection string.
const Prefix = "enc:v1:"

const (
	kcService = "tines"
	kcAccount = "master-key"
)

var (
	mu  sync.Mutex
	key []byte
)

func IsEncrypted(s string) bool { return strings.HasPrefix(s, Prefix) }

func keyFile() string { return filepath.Join(filepath.Dir(config.Path()), "secret.key") }

// useKeychain and security are variables so tests can stand in for the Keychain.
var useKeychain = func() bool {
	if os.Getenv("TINES_NO_KEYCHAIN") != "" || runtime.GOOS != "darwin" {
		return false
	}
	_, err := exec.LookPath("security")
	return err == nil
}

// security runs the macOS security tool.
var security = func(args ...string) ([]byte, error) { return exec.Command("security", args...).Output() }

// securityInput runs a command that security reads from stdin, which keeps its
// arguments off the process list.
var securityInput = func(command string) ([]byte, error) {
	c := exec.Command("security", "-i") // exits with the status of the last command
	c.Stdin = strings.NewReader(command)
	return c.Output()
}

// Exit statuses of the security tool: the low byte of the Keychain's OSStatus.
const (
	kcNotFound  = 44 // errSecItemNotFound
	kcDuplicate = 45 // errSecDuplicateItem
)

func exitCode(err error) int {
	var e interface{ ExitCode() int }
	if errors.As(err, &e) {
		return e.ExitCode()
	}
	return -1
}

func parseKey(b []byte) ([]byte, error) {
	k, err := hex.DecodeString(strings.TrimSpace(string(b)))
	if err != nil || len(k) != 32 {
		return nil, errors.New("not a 64 digit hex key")
	}
	return k, nil
}

// masterKey loads the key. A new one is made only if create is set and neither
// the Keychain nor the key file has one; a failed read is never taken for that.
func masterKey(create bool) ([]byte, error) {
	mu.Lock()
	defer mu.Unlock()
	if key != nil {
		return key, nil
	}
	if useKeychain() {
		out, err := security("find-generic-password", "-s", kcService, "-a", kcAccount, "-w")
		switch {
		case err == nil:
			k, err := parseKey(out)
			if err != nil {
				return nil, fmt.Errorf("master key in the Keychain: %w", err)
			}
			key = k
			return key, nil
		case exitCode(err) != kcNotFound:
			return nil, fmt.Errorf("read master key from the Keychain: %w", err)
		}
	}
	b, err := os.ReadFile(keyFile())
	switch {
	case err == nil:
		k, err := parseKey(b)
		if err != nil {
			return nil, fmt.Errorf("master key in %s: %w", keyFile(), err)
		}
		key = k
		return key, nil
	case !errors.Is(err, fs.ErrNotExist):
		return nil, fmt.Errorf("read master key: %w", err)
	case !create:
		return nil, errors.New("no master key found; re-add this target")
	}
	k := make([]byte, 32)
	if _, err := rand.Read(k); err != nil {
		return nil, err
	}
	h := hex.EncodeToString(k)
	if useKeychain() {
		_, err := securityInput(fmt.Sprintf("add-generic-password -s %s -a %s -w %s\n", kcService, kcAccount, h))
		if err == nil {
			key = k
			return key, nil
		}
		// A key file next to an existing item would never be read again.
		if exitCode(err) == kcDuplicate {
			return nil, fmt.Errorf("store master key in the Keychain: %w", err)
		}
	}
	if err := os.MkdirAll(filepath.Dir(keyFile()), 0o700); err != nil {
		return nil, err
	}
	if err := os.WriteFile(keyFile(), []byte(h+"\n"), 0o600); err != nil {
		return nil, err
	}
	key = k
	return key, nil
}

func gcm(create bool) (cipher.AEAD, error) {
	k, err := masterKey(create)
	if err != nil {
		return nil, err
	}
	b, err := aes.NewCipher(k)
	if err != nil {
		return nil, err
	}
	return cipher.NewGCM(b)
}

// Encrypt seals plain text; the result starts with Prefix.
func Encrypt(plain string) (string, error) {
	g, err := gcm(true)
	if err != nil {
		return "", err
	}
	nonce := make([]byte, g.NonceSize())
	if _, err := rand.Read(nonce); err != nil {
		return "", err
	}
	return Prefix + base64.RawURLEncoding.EncodeToString(g.Seal(nonce, nonce, []byte(plain), nil)), nil
}

// Decrypt opens a value produced by Encrypt.
func Decrypt(s string) (string, error) {
	if !IsEncrypted(s) {
		return "", errors.New("not an encrypted value")
	}
	raw, err := base64.RawURLEncoding.DecodeString(strings.TrimPrefix(s, Prefix))
	if err != nil {
		return "", err
	}
	g, err := gcm(false)
	if err != nil {
		return "", err
	}
	if len(raw) < g.NonceSize() {
		return "", errors.New("encrypted value is truncated")
	}
	plain, err := g.Open(nil, raw[:g.NonceSize()], raw[g.NonceSize():], nil)
	if err != nil {
		return "", fmt.Errorf("cannot decrypt password (wrong or missing master key; re-add this target): %w", err)
	}
	return string(plain), nil
}
