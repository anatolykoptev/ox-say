//go:build darwin

package engine

import (
	"errors"
	"net"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// Only lsof's own exit 1 means nobody listens: one killed by the deadline or failing otherwise is an error, so the
// start is not refused as a port held by another process.
// Mutation: proc_listen_darwin.go listenerPIDs, take any ExitError with no output as no match -> RED.
func TestOnlyLsofExitOneMeansNobodyListens(t *testing.T) {
	for _, tc := range []struct {
		name    string
		script  string
		timeout time.Duration
		wantErr bool
	}{
		{"no match", "exit 1", 10 * time.Second, false},
		{"failure", "exit 2", 10 * time.Second, true},
		{"stalled", "exec sleep 30", 200 * time.Millisecond, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			bin := filepath.Join(t.TempDir(), "lsof")
			if err := os.WriteFile(bin, []byte("#!/bin/sh\n"+tc.script+"\n"), 0o700); err != nil {
				t.Fatal(err)
			}
			path, timeout := lsofPath, lsofTimeout
			lsofPath, lsofTimeout = bin, tc.timeout
			t.Cleanup(func() { lsofPath, lsofTimeout = path, timeout })

			pids, err := listenerPIDs(1)
			if (err != nil) != tc.wantErr || len(pids) != 0 {
				t.Fatalf("listenerPIDs = %v, %v; want error %v and no pids", pids, err, tc.wantErr)
			}
		})
	}
}

// A listener that cannot be named refuses the start as a port matter, not as a fault of what was to run.
// Mutation: port.go childListens, answer the lsof error with a plain fmt.Errorf -> RED.
func TestAnUnreadableListenerIsAPortRefusal(t *testing.T) {
	bin := filepath.Join(t.TempDir(), "lsof")
	if err := os.WriteFile(bin, []byte("#!/bin/sh\nexit 2\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	path := lsofPath
	lsofPath = bin
	t.Cleanup(func() { lsofPath = path })
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = ln.Close() }()
	_, err = childListens(&child{port: ln.Addr().(*net.TCPAddr).Port})
	if !errors.Is(err, ErrPort) {
		t.Fatalf("err = %v, want ErrPort", err)
	}
}
