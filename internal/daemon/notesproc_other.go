//go:build !darwin

package daemon

import (
	"bytes"
	"errors"
	"os"
	"strconv"
	"strings"
	"time"
)

// notesProcClockTick is Linux's USER_HZ: /proc/<pid>/stat counts CPU time in 1/100 s.
const notesProcClockTick = 10 * time.Millisecond

// notesProcessCPUTime is the process's cumulative CPU time (user plus system) from /proc.
func notesProcessCPUTime(pid int) (time.Duration, error) {
	data, err := os.ReadFile("/proc/" + strconv.Itoa(pid) + "/stat")
	if err != nil {
		return 0, err
	}
	// The command name (field 2) may hold spaces and parentheses: fields count from the last ')'.
	i := bytes.LastIndexByte(data, ')')
	if i < 0 {
		return 0, errors.New("malformed /proc stat")
	}
	f := strings.Fields(string(data[i+1:]))
	const utime, stime = 11, 12 // fields 14 and 15, counted after the state field
	if len(f) <= stime {
		return 0, errors.New("short /proc stat")
	}
	u, err1 := strconv.ParseInt(f[utime], 10, 64)
	s, err2 := strconv.ParseInt(f[stime], 10, 64)
	if err1 != nil || err2 != nil {
		return 0, errors.New("unparseable /proc stat")
	}
	return time.Duration(u+s) * notesProcClockTick, nil
}
