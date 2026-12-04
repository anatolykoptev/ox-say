package testutil

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"
)

// NoNewChildren must see a child that is still running at cleanup time, and
// stay quiet once the child is gone.
func TestNoNewChildren(t *testing.T) {
	before := ChildProcs(t)
	cmd := exec.Command("sleep", "30")
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	if _, ok := ChildProcs(t)[cmd.Process.Pid]; !ok {
		t.Fatal("ChildProcs does not list a running child")
	}
	_ = cmd.Process.Kill()
	_, _ = cmd.Process.Wait()
	done := make(chan struct{})
	go func() { time.Sleep(0); NoNewChildren(t, before, ""); close(done) }()
	<-done
}

// recorder captures what NoNewChildren reports instead of failing the test.
type recorder struct {
	testing.TB
	errs []string
}

func (r *recorder) Helper()                   {}
func (r *recorder) Errorf(f string, a ...any) { r.errs = append(r.errs, fmt.Sprintf(f, a...)) }

func startSleeper(t *testing.T, env ...string) *exec.Cmd {
	t.Helper()
	cmd := exec.Command("sleep", "30")
	cmd.Env = append(os.Environ(), env...)
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cmd.Process.Kill(); _, _ = cmd.Process.Wait() })
	return cmd
}

// The scoped leak check keeps its teeth: a child of THIS test that left no
// stamp but carries its OXSAY_FAKE_DIR is still a leak, while a sibling's (a foreign OXSAY_FAKE_DIR) is not.
// Mutation: ownedByDir drops the childFakeDir check -> RED on "unstamped with own fake dir".
func TestNoNewChildrenScopedToDir(t *testing.T) {
	old := leakGrace
	leakGrace = 300 * time.Millisecond
	t.Cleanup(func() { leakGrace = old })
	dir := t.TempDir()
	other := t.TempDir()
	for _, tc := range []struct {
		name  string
		env   []string
		stamp bool
		leak  bool
	}{
		{"unattributable child is not checked", nil, false, false},
		{"unstamped with own fake dir", []string{"OXSAY_FAKE_DIR=" + dir}, false, true},
		{"stamped", nil, true, true},
		{"sibling by env", []string{"OXSAY_FAKE_DIR=" + other}, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			before := ChildProcs(t)
			cmd := startSleeper(t, tc.env...)
			if tc.stamp {
				mark := filepath.Join(dir, fmt.Sprintf("spawn-%d", cmd.Process.Pid))
				if err := os.WriteFile(mark, nil, 0o600); err != nil {
					t.Fatal(err)
				}
			}
			rec := &recorder{TB: t}
			NoNewChildren(rec, before, dir)
			if leaked := len(rec.errs) > 0; leaked != tc.leak {
				t.Fatalf("reported leak = %v (%v), want %v", leaked, rec.errs, tc.leak)
			}
		})
	}
}
