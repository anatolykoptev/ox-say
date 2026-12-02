//go:build !darwin

package daemon

import "os"

// cloneFD: only APFS clones; every other host downloads, or uses a whole local model in place.
func cloneFD(_, _ *os.File, _ string) error { return errNotesNoClone }
