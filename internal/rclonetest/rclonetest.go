// Package rclonetest guards the tests that need a real rclone.
package rclonetest

import (
	"os"
	"testing"
)

// Require skips the test when err says rclone is unusable, and fails it instead when CI is set.
func Require(t testing.TB, err error) {
	t.Helper()
	switch {
	case err == nil:
	case os.Getenv("CI") != "":
		t.Fatal(err)
	default:
		t.Skip(err)
	}
}
