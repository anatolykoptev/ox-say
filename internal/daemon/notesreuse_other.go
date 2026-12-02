//go:build !darwin

package daemon

// cloneFileOS: only APFS clones; every other host falls back to a verified copy or a download.
func cloneFileOS(_, _ string) error { return errNotesNoClone }
