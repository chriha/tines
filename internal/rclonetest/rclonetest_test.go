package rclonetest

import (
	"errors"
	"testing"
)

// recorder notes how the guard ended the test instead of ending it.
type recorder struct {
	testing.TB
	outcome string
}

func (r *recorder) Helper()      {}
func (r *recorder) Skip(...any)  { r.outcome = "skip" }
func (r *recorder) Fatal(...any) { r.outcome = "fail" }

func TestRequire(t *testing.T) {
	missing := errors.New("rclone not found")
	tests := []struct {
		name string
		err  error
		ci   string
		want string
	}{
		{"unusable rclone skips locally", missing, "", "skip"},
		{"unusable rclone fails in CI", missing, "true", "fail"},
		{"usable rclone runs locally", nil, "", ""},
		{"usable rclone runs in CI", nil, "true", ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Setenv("CI", tt.ci)
			r := &recorder{TB: t}
			Require(r, tt.err)
			if r.outcome != tt.want {
				t.Errorf("outcome = %q, want %q", r.outcome, tt.want)
			}
		})
	}
}
