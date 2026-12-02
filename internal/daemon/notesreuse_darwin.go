//go:build darwin

package daemon

import (
	"errors"

	"golang.org/x/sys/unix"
)

// cloneFileOS makes dst an APFS clone of src: no extra disk, and dst stays valid if src is deleted later. It fails
// (nothing is created) when the two are on different volumes or the volume cannot clone.
func cloneFileOS(src, dst string) error {
	err := unix.Clonefile(src, dst, 0)
	if errors.Is(err, unix.ENOTSUP) || errors.Is(err, unix.EXDEV) || errors.Is(err, unix.EOPNOTSUPP) {
		return errNotesNoClone
	}
	return err
}
