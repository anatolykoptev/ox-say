//go:build darwin

package daemon

import (
	"os/exec"
	"strconv"
	"time"
)

// notesProcessCPUTime is the process's cumulative CPU time (user plus system), read through ps.
func notesProcessCPUTime(pid int) (time.Duration, error) {
	out, err := exec.Command("ps", "-o", "time=", "-p", strconv.Itoa(pid)).Output()
	if err != nil {
		return 0, err
	}
	return parsePSTime(string(out))
}
