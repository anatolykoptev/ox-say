//go:build darwin

package engine

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os/exec"
	"strconv"
	"time"
)

// Variables so a test can stand in a stalled or failing lsof.
var (
	lsofPath    = "/usr/sbin/lsof"
	lsofTimeout = 5 * time.Second
)

// listenerPIDs are the processes holding a listening TCP socket on the loopback port, read through lsof (the system's
// own socket table reader; libproc has no Go binding here). An empty answer with no error means nobody listens.
func listenerPIDs(port int) ([]int, error) {
	ctx, cancel := context.WithTimeout(context.Background(), lsofTimeout)
	defer cancel()
	out, err := exec.CommandContext(ctx, lsofPath, "-nP", "-iTCP:"+strconv.Itoa(port), "-sTCP:LISTEN", "-Fp").Output()
	if err != nil {
		var ee *exec.ExitError
		// lsof exits 1 when nothing matches. One killed by the deadline prints nothing either, and says nothing
		// about the port.
		if ctx.Err() == nil && errors.As(err, &ee) && ee.ExitCode() == 1 && len(bytes.TrimSpace(out)) == 0 {
			return nil, nil
		}
		return nil, fmt.Errorf("lsof: %w", err)
	}
	var pids []int
	for _, line := range bytes.Split(out, []byte("\n")) {
		if len(line) > 1 && line[0] == 'p' {
			if pid, err := strconv.Atoi(string(line[1:])); err == nil {
				pids = append(pids, pid)
			}
		}
	}
	return pids, nil
}
