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

// listenerPIDs are the processes holding a listening TCP socket on the loopback port, read through lsof (the system's
// own socket table reader; libproc has no Go binding here). An empty answer with no error means nobody listens.
func listenerPIDs(port int) ([]int, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, "/usr/sbin/lsof", "-nP", "-iTCP:"+strconv.Itoa(port), "-sTCP:LISTEN", "-Fp").Output()
	if err != nil {
		var ee *exec.ExitError
		if errors.As(err, &ee) && len(bytes.TrimSpace(out)) == 0 {
			return nil, nil // lsof exits 1 when nothing matches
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
