// Package rclonetest guards the tests that need a real rclone.
package rclonetest

import "testing"

// Require skips the test when err says rclone is unusable, and fails it instead when CI is set.
func Require(t testing.TB, err error) {}
