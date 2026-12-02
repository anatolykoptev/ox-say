//go:build darwin

package daemon

import (
	"errors"
	"os"

	"golang.org/x/sys/unix"
)

// cloneFD makes name inside dir an APFS clone of the open file src: no extra disk, the clone is of that very file, and it
// stays valid if the original is deleted later. It fails with errNotesNoClone (nothing is created) when the two are on
// different volumes or the volume cannot clone.
func cloneFD(src, dir *os.File, name string) error {
	err := unix.Fclonefileat(int(src.Fd()), int(dir.Fd()), name, 0)
	if errors.Is(err, unix.ENOTSUP) || errors.Is(err, unix.EXDEV) || errors.Is(err, unix.EOPNOTSUPP) {
		return errNotesNoClone
	}
	return err
}
