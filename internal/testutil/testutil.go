// Package testutil holds tiny assertion helpers shared by the test suites.
package testutil

import (
	"fmt"
	"strings"
	"testing"
)

// Must fails the test with args when ok is false.
func Must(t testing.TB, ok bool, args ...any) {
	t.Helper()
	if !ok {
		t.Fatal(args...)
	}
}

// Mustf fails the test with a formatted message when ok is false.
func Mustf(t testing.TB, ok bool, format string, args ...any) {
	t.Helper()
	if !ok {
		t.Fatalf(format, args...)
	}
}

// Sprint formats values separated by single spaces (like Sprintln, without
// the trailing newline), handy for comparing several fields at once.
func Sprint(a ...any) string { return strings.TrimSuffix(fmt.Sprintln(a...), "\n") }
