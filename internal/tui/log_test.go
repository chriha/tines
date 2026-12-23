package tui

import (
	"bytes"
	"log"
	"strings"
	"testing"
)

// The log goes to stderr, which would print over the alternate screen.
func TestHoldLogDelaysOutputUntilRelease(t *testing.T) {
	var out bytes.Buffer
	old := log.Writer()
	log.SetOutput(&out)
	t.Cleanup(func() { log.SetOutput(old) })

	release := holdLog()
	log.Print("state not saved")
	if out.Len() != 0 {
		t.Errorf("written while held: %q", out.String())
	}
	release()
	log.Print("afterwards")

	got := out.String()
	held, after := strings.Index(got, "state not saved"), strings.Index(got, "afterwards")
	if held < 0 || after < held {
		t.Errorf("want the held line followed by later output, got %q", got)
	}
}
