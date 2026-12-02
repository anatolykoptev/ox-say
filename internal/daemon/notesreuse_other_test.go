//go:build !darwin

package daemon

import "testing"

// skipWithoutClone: no host but macOS clones, so the tests that need a real clone are skipped.
func skipWithoutClone(t *testing.T) {
	t.Helper()
	t.Skip("APFS clones exist on macOS only")
}
