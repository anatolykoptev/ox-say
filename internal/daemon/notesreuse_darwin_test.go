//go:build darwin

package daemon

import (
	"testing"

	"golang.org/x/sys/unix"
)

// skipWithoutClone skips a test that needs a real APFS clone when the temp dir is not on APFS.
func skipWithoutClone(t *testing.T) {
	t.Helper()
	var fs unix.Statfs_t
	if err := unix.Statfs(t.TempDir(), &fs); err != nil || unix.ByteSliceToString(fs.Fstypename[:]) != "apfs" {
		t.Skip("the temp dir is not on APFS")
	}
}
