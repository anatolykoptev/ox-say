//go:build darwin

package daemon

import (
	"context"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"time"

	"golang.org/x/sys/unix"
)

// notesDiscoverProcesses lists the processes of this uid whose executable path names oMLX (case-insensitive) and
// that listen on a loopback TCP port, with their argv, the environment the kernel left in their KERN_PROCARGS2
// blob, the file paths they keep open, and those ports. A process whose argv cannot be read (it exited, or the
// system refuses) is skipped, never an error: discovery degrades to "nothing found", and the daemon keeps
// spawning its own child.
func notesDiscoverProcesses() ([]notesDiscoverProc, error) {
	// KERN_PROC_UID through the name form x/sys/unix serves (the hand-built mib is not the node the kernel
	// answers): the kernel filters to this uid, so the scan stays small on a busy Mac.
	kinfo, err := unix.SysctlKinfoProcSlice("kern.proc", 5, os.Getuid())
	if err != nil {
		return nil, err
	}
	var out []notesDiscoverProc
	for i := range kinfo {
		pid := int(kinfo[i].Proc.P_pid)
		exe, argv, env, err := notesProcArgv(pid)
		if err != nil || !strings.Contains(strings.ToLower(exe), "omlx") {
			continue
		}
		ports := notesListenPorts(pid)
		if len(ports) == 0 {
			continue
		}
		out = append(out, notesDiscoverProc{PID: pid, Exe: exe, Argv: argv, Env: env,
			OpenFiles: notesOpenFiles(pid), Ports: ports})
	}
	return out, nil
}

// notesProcArgv reads one process's executable path, argv and the environment the kernel left in the same blob
// through the KERN_PROCARGS2 sysctl, by the name form x/sys/unix serves (SysctlRaw("kern.procargs2", pid)); the
// split itself is platform-free and tested in notesdiscover.go.
func notesProcArgv(pid int) (string, []string, []string, error) {
	raw, err := unix.SysctlRaw("kern.procargs2", pid)
	if err != nil {
		return "", nil, nil, err
	}
	return notesSplitProcArgsEnv(raw)
}

// notesListenPorts are the loopback (or wildcard — a wildcard binds loopback too) TCP ports the pid listens on,
// read through lsof, the system's own socket-table reader (the engine's listenerPIDs reads the other direction,
// port to pids). lsof exits 1 with no output when the process listens on nothing: that is "no ports", not an
// error. An IPv6 listener lsof prints without a colon separator would be missed — oMLX binds 127.0.0.1.
func notesListenPorts(pid int) []int {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, "/usr/sbin/lsof", "-nP", "-a", "-p", strconv.Itoa(pid),
		"-iTCP", "-sTCP:LISTEN").Output()
	var ports []int
	seen := map[int]bool{}
	for _, line := range strings.Split(string(out), "\n") {
		i := strings.LastIndex(line, " (LISTEN)")
		if i < 0 {
			continue // the header line, or a row that is not a listening socket
		}
		f := strings.Fields(line[:i])
		if len(f) == 0 {
			continue
		}
		colon := strings.LastIndexByte(f[len(f)-1], ':')
		if colon < 0 {
			continue
		}
		host, port := f[len(f)-1][:colon], f[len(f)-1][colon+1:]
		switch host {
		case "127.0.0.1", "::1", "[::1]", "0.0.0.0", "*", "[::]": // loopback, or a wildcard that covers it
		default:
			continue
		}
		n, perr := strconv.Atoi(port)
		if perr == nil && !seen[n] {
			seen[n] = true
			ports = append(ports, n)
		}
	}
	if err != nil && len(ports) == 0 {
		return nil // lsof failed or matched nothing: no ports, never a discovery failure
	}
	return ports
}

// notesOpenFiles are the file paths the pid keeps open, read through lsof -Fn (the same reader the listening
// ports use): the plain-file, directory and socket rows, which is where a running oMLX's <base>/logs/… files
// show. An lsof that fails or matches nothing is "no files", never an error: the base lookup simply moves on.
func notesOpenFiles(pid int) []string {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	out, _ := exec.CommandContext(ctx, "/usr/sbin/lsof", "-p", strconv.Itoa(pid), "-Fn").Output()
	var files []string
	for _, line := range strings.Split(string(out), "\n") {
		if path, ok := strings.CutPrefix(line, "n"); ok && path != "" {
			files = append(files, path)
		}
	}
	return files
}
