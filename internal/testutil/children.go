package testutil

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"testing"
	"time"
)

// ChildProcs lists the live direct children of this test process as
// pid → command line. The listing's own ps process is left out.
func ChildProcs(t testing.TB) map[int]string {
	t.Helper()
	cmd := exec.Command("ps", "-A", "-o", "pid=,ppid=,command=")
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("list processes: %v", err)
	}
	self := os.Getpid()
	kids := map[int]string{}
	for _, line := range strings.Split(string(out), "\n") {
		f := strings.Fields(line)
		if len(f) < 3 {
			continue
		}
		pid, err1 := strconv.Atoi(f[0])
		ppid, err2 := strconv.Atoi(f[1])
		if err1 != nil || err2 != nil || ppid != self || pid == cmd.Process.Pid {
			continue
		}
		kids[pid] = strings.Join(f[2:], " ")
	}
	return kids
}

// stampPatterns are the files the fake children stamp under OXSAY_FAKE_DIR
// at start (spawn-<pid>, vox-spawn-<pid>, llm-spawn-<pid>, mlx-spawn-<pid>).
var stampPatterns = []string{"spawn-%d", "vox-spawn-%d", "llm-spawn-%d", "mlx-spawn-%d"}

// ownedPIDs returns the subset of pids attributable to the test that owns dir.
// Parallel tests share this process and its child scan, so every other
// test's children (engines, but also ffmpeg, ps, fetch scripts, and a fork
// that has not exec'd yet) are visible too and must not be blamed on this
// one. A child is this test's when it left a stamp under dir, or when its
// environment names dir as OXSAY_FAKE_DIR (the supervisors pass it per child,
// so this holds even for an engine killed before it stamped). A child with
// neither mark is not attributable and is not checked: only dir == ""
// (the whole scan) still counts every child.
func ownedPIDs(dir string, pids []int) map[int]bool {
	owned := map[int]bool{}
	var unstamped []int
	for _, pid := range pids {
		if dir == "" {
			owned[pid] = true
			continue
		}
		stamped := false
		for _, p := range stampPatterns {
			if _, err := os.Stat(filepath.Join(dir, fmt.Sprintf(p, pid))); err == nil {
				stamped = true
				break
			}
		}
		if stamped {
			owned[pid] = true
		} else {
			unstamped = append(unstamped, pid)
		}
	}
	for pid, got := range fakeDirs(unstamped) {
		if got == dir {
			owned[pid] = true
		}
	}
	return owned
}

// fakeDirs reads OXSAY_FAKE_DIR from the environment of each pid that can
// be read and carries it; the others are left out. One ps spawn per call
// (none on Linux), because every parallel test polls this.
func fakeDirs(pids []int) map[int]string {
	const key = "OXSAY_FAKE_DIR="
	dirs := map[int]string{}
	if len(pids) == 0 {
		return dirs
	}
	if runtime.GOOS == "linux" {
		for _, pid := range pids {
			raw, err := os.ReadFile(fmt.Sprintf("/proc/%d/environ", pid))
			if err != nil {
				continue
			}
			for _, kv := range strings.Split(string(raw), "\x00") {
				if v, found := strings.CutPrefix(kv, key); found {
					dirs[pid] = v
				}
			}
		}
		return dirs
	}
	// BSD/macOS ps appends the environment to the command with -E.
	list := make([]string, len(pids))
	for i, pid := range pids {
		list[i] = strconv.Itoa(pid)
	}
	out, _ := exec.Command("ps", "-E", "-ww", "-o", "pid=,command=", "-p", strings.Join(list, ",")).Output()
	for _, line := range strings.Split(string(out), "\n") {
		f := strings.Fields(line)
		if len(f) < 2 {
			continue
		}
		pid, err := strconv.Atoi(f[0])
		if err != nil {
			continue
		}
		for _, w := range f[1:] {
			if v, found := strings.CutPrefix(w, key); found {
				dirs[pid] = v
			}
		}
	}
	return dirs
}

// leakGrace is how long NoNewChildren waits for a child to exit on its own.
var leakGrace = 5 * time.Second

// NoNewChildren fails t when a child that was not in before is still alive
// after a short grace. Call it from a t.Cleanup registered BEFORE the one
// that shuts the thing down: cleanups run last-in first-out, so it then
// runs after the shutdown and sees what the shutdown left behind. Leaked
// children are killed so they cannot pile up across the package run.
// dir scopes the check to children attributable to the test (see ownedPIDs),
// which keeps parallel tests from flagging each other's children; "" checks
// every child.
func NoNewChildren(t testing.TB, before map[int]string, dir string) {
	t.Helper()
	var left map[int]string
	for deadline := time.Now().Add(leakGrace); ; {
		left = map[int]string{}
		cands := map[int]string{}
		var pids []int
		for pid, cmd := range ChildProcs(t) {
			if _, old := before[pid]; !old {
				cands[pid] = cmd
				pids = append(pids, pid)
			}
		}
		for pid := range ownedPIDs(dir, pids) {
			left[pid] = cands[pid]
		}
		if len(left) == 0 {
			return
		}
		if time.Now().After(deadline) {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	pids := make([]int, 0, len(left))
	for pid := range left {
		pids = append(pids, pid)
	}
	sort.Ints(pids)
	for _, pid := range pids {
		t.Errorf("child process %d outlived the test: %s", pid, left[pid])
		if p, err := os.FindProcess(pid); err == nil {
			_ = p.Kill()
		}
	}
}
