//go:build !darwin

package daemon

// notesDiscoverProcesses lists the model servers already running on this machine. Only macOS carries the process
// table this reads (the uid's processes through kern.proc, their argv through KERN_PROCARGS2, their listening
// ports through lsof — see notesdiscover_darwin.go); every other build finds nothing, and the daemon keeps
// spawning its own notes child.
func notesDiscoverProcesses() ([]notesDiscoverProc, error) { return nil, nil }
