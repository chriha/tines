package engine

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"testing"
	"time"

	"github.com/chriha/tines/internal/config"
)

// A comparison whose output was cut short must not be reported as a result.
func TestVerifyReportsIncompleteComparison(t *testing.T) {
	// The inner stderr is dropped so that killing the script frees Wait.
	const longLine = `{ echo "= a"; head -c %s /dev/zero | tr '\0' x; echo; echo "+ b"; } 2>/dev/null`
	tests := []struct {
		name     string
		body     string
		want     error // nil: a result, no error
		wantExit bool
		missing  int
	}{
		{"line just over the buffer", fmt.Sprintf(longLine, "1048600"), bufio.ErrTooLong, false, 0},
		{"output left in the pipe", fmt.Sprintf(longLine, "4194304"), bufio.ErrTooLong, false, 0},
		{"exit 1 with differences", `echo "+ b"; exit 1`, nil, false, 1},
		{"exit 1 without differences", `echo "= a"; exit 1`, nil, true, 0},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			fakeRclone(t, tt.body)
			// Fails instead of hanging if rclone is left blocked on its output.
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			v, err := Verify(ctx, "r:x", "r:y", config.Settings{}, nil)
			var ee *exitErr
			switch {
			case tt.wantExit:
				if !errors.As(err, &ee) {
					t.Errorf("err = %v, want rclone's exit error", err)
				}
			case !errors.Is(err, tt.want):
				t.Errorf("err = %v, want %v", err, tt.want)
			}
			if v.MissingOnTarget != tt.missing {
				t.Errorf("missing = %d, want %d", v.MissingOnTarget, tt.missing)
			}
		})
	}
}

func TestCheckErr(t *testing.T) {
	exit1 := exec.Command("sh", "-c", "exit 1").Run()
	ioErr := io.ErrClosedPipe
	differs := VerifyResult{Differ: 1}
	tests := []struct {
		name                     string
		v                        VerifyResult
		ctxErr, scanErr, waitErr error
		want                     error
	}{
		{name: "clean run"},
		{name: "wait fails without an exit code", waitErr: ioErr, want: ioErr},
		{name: "wait fails after differences", v: differs, waitErr: ioErr, want: ioErr},
		{name: "scanner fails", scanErr: bufio.ErrTooLong, want: bufio.ErrTooLong},
		{name: "scanner fails on exit 1", v: differs, scanErr: ioErr, waitErr: exit1, want: ioErr},
		{name: "exit 1 is a result", v: differs, waitErr: exit1},
		{name: "cancelled", ctxErr: context.Canceled, waitErr: exit1, want: context.Canceled},
		{name: "cancelled after a complete run", ctxErr: context.Canceled},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := checkErr(tt.v, tt.ctxErr, tt.scanErr, tt.waitErr, "")
			if !errors.Is(err, tt.want) {
				t.Errorf("err = %v, want %v", err, tt.want)
			}
		})
	}
}
