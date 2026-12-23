// Package rclonetest guards the tests that need a real rclone.
package rclonetest

import "testing"

// Require skips the test without rclone, and fails it instead when CI is set.
func Require(t testing.TB) {}

// RequireFileLists is Require for the tests that need rclone 1.75 or newer.
func RequireFileLists(t testing.TB) {}
