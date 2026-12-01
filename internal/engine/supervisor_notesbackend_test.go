package engine

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/anatolykoptev/ox-say/internal/testutil"
)

// BinFunc picks the binary at spawn: the static Bin names nothing runnable.
// Mutation: supervisor.go spawn, ignore BinFunc (exec.Command(s.cfg.Bin, ...)) -> RED.
func TestBinFuncNamesTheChildBinaryPerSpawn(t *testing.T) {
	dir := t.TempDir()
	fakeEnv(t, dir)
	sup := newTestSupervisor(t, dir, func(c *Config) {
		c.Bin = filepath.Join(dir, "no-such-launcher")
		c.BinFunc = func() string { return os.Args[0] }
	})
	if _, err := sup.EnsureReady(context.Background()); err != nil {
		t.Fatalf("the start did not use BinFunc's binary: %v", err)
	}
	if got := testutil.SpawnStamps(t, dir); got != 1 {
		t.Fatalf("spawn stamps = %d, want 1", got)
	}
}

// EnvFunc is read at every spawn, after Env. The parent environment carries no fake-child marker, so a child that
// did not get EnvFunc's variables cannot start at all, and the second spawn's stamp lands in the directory the
// SECOND call named.
// Mutation: supervisor.go spawn, drop the EnvFunc append -> RED.
func TestEnvFuncIsEvaluatedAtEverySpawn(t *testing.T) {
	first, second := t.TempDir(), t.TempDir()
	var calls atomic.Int32
	sup := newTestSupervisor(t, t.TempDir(), func(c *Config) {
		c.Env = []string{"OXSAY_FAKE_DIR=" + filepath.Join(first, "never-used")}
		c.EnvFunc = func() ([]string, error) {
			stamp := first
			if calls.Add(1) > 1 {
				stamp = second
			}
			return []string{"OXSAY_FAKE_CHILD=1", "OXSAY_FAKE_DIR=" + stamp}, nil
		}
	})
	if _, err := sup.EnsureReady(context.Background()); err != nil {
		t.Fatalf("first start: %v", err)
	}
	if err := sup.Stop(context.Background()); err != nil {
		t.Fatal(err)
	}
	if _, err := sup.EnsureReady(context.Background()); err != nil {
		t.Fatalf("second start: %v", err)
	}
	if a, b := testutil.SpawnStamps(t, first), testutil.SpawnStamps(t, second); a != 1 || b != 1 {
		t.Fatalf("spawn stamps first=%d second=%d, want 1 and 1 (EnvFunc must be read per spawn)", a, b)
	}
}

// OnExit fires once per observed exit, not at the stop request.
// Mutation: supervisor.go onExit, delete the OnExit call -> RED.
func TestOnExitRunsAfterEveryObservedChildExit(t *testing.T) {
	dir := t.TempDir()
	fakeEnv(t, dir)
	var exits atomic.Int32
	sup := newTestSupervisor(t, dir, func(c *Config) {
		c.OnExit = func() { exits.Add(1) }
	})
	if _, err := sup.EnsureReady(context.Background()); err != nil {
		t.Fatal(err)
	}
	pid := sup.Status().PID
	if err := sup.Stop(context.Background()); err != nil {
		t.Fatal(err)
	}
	testutil.WaitFor(t, 3*time.Second, func() bool { return !processAlive(pid) && exits.Load() == 1 }, "OnExit after the child's exit")
}

// A crashed daemon leaves its child behind; the next daemon's supervisor reaps it by the executable the pidfile
// RECORDED at spawn. The new supervisor's own Bin names the launcher, not the interpreter the launcher execs into —
// exactly the MLX pack's shape — so matching on Bin alone would leave a multi-GB server running.
// Mutation: supervisor.go reapOrphan, compare only against cfg.Bin (drop the recorded executable) -> RED.
func TestReapOrphanMatchesTheExecutableRecordedAtSpawn(t *testing.T) {
	dir := t.TempDir()
	fakeEnv(t, dir)
	// The first daemon: spawns the engine, then "dies" — no Shutdown, the child survives it.
	first := newTestSupervisor(t, dir, func(c *Config) { c.BinFunc = func() string { return os.Args[0] } })
	if _, err := first.EnsureReady(context.Background()); err != nil {
		t.Fatal(err)
	}
	orphan := first.Status().PID
	data, err := os.ReadFile(filepath.Join(dir, "run", "engine.pid"))
	if err != nil {
		t.Fatal(err)
	}
	if got, want := pidFileExe(data), mustAbs(t, os.Args[0]); got != want {
		t.Fatalf("pidfile %q records exe %q, want %q", data, got, want)
	}
	// The restarted daemon names a different Bin (the launcher script).
	_ = newTestSupervisor(t, dir, func(c *Config) {
		c.Bin = filepath.Join(dir, "bin", "launcher")
		c.ReapBins = func() []string { return []string{os.Args[0]} } // the interpreter this supervisor can launch
		c.Port = testutil.FreePort(t)
	})
	testutil.WaitFor(t, 5*time.Second, func() bool { return !processAlive(orphan) }, "the orphan child to be reaped")
}

// A pidfile is data on disk: an executable it names that this supervisor cannot launch is never trusted, even when
// the pid and start token are the live process's own.
// Mutation: reapOrphan, trust the recorded executable without the reapExes check -> RED.
func TestReapOrphanIgnoresARecordedExecutableItCannotLaunch(t *testing.T) {
	dir, pidPath := reapTestDir(t)
	fakeEnv(t, dir)
	ports := testutil.FreePorts(t, 2)
	orphan := fakeOrphan(t, ports[0])
	waitDone := make(chan struct{})
	go func() { _ = orphan.Wait(); close(waitDone) }()
	defer func() { _ = orphan.Process.Kill(); <-waitDone }()
	token, err := processStartTime(orphan.Process.Pid)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(pidPath, []byte(fmt.Sprintf("%d %s %s\n", orphan.Process.Pid, token, os.Args[0])), 0o644); err != nil {
		t.Fatal(err)
	}
	// This supervisor launches some other binary: the record's executable is not one of its own.
	_ = newTestSupervisor(t, dir, func(c *Config) {
		c.Bin = filepath.Join(dir, "bin", "other")
		c.Port = ports[1]
	})
	select {
	case <-waitDone:
		t.Fatal("the reaper killed a process on the strength of a pidfile executable it cannot have launched")
	case <-time.After(500 * time.Millisecond):
	}
}

// The reaper re-checks the process identity before the SIGKILL escalation: a pid the system recycled during the
// SIGTERM grace is somebody else's.
// Mutation: reapOrphan, escalate to SIGKILL on processAlive alone -> RED.
func TestReapOrphanRechecksIdentityBeforeTheKill(t *testing.T) {
	dir, pidPath := reapTestDir(t)
	fakeEnv(t, dir)
	t.Setenv("OXSAY_FAKE_IGNORE_SIGTERM", "1") // the orphan outlives the SIGTERM grace
	ports := testutil.FreePorts(t, 2)
	orphan := fakeOrphan(t, ports[0])
	waitDone := make(chan struct{})
	go func() { _ = orphan.Wait(); close(waitDone) }()
	defer func() { _ = orphan.Process.Kill(); <-waitDone }()
	// The orphan has installed its SIGTERM handler once it serves its port.
	testutil.WaitFor(t, 5*time.Second, func() bool {
		c, err := net.Dial("tcp", "127.0.0.1:"+strconv.Itoa(ports[0]))
		if err == nil {
			_ = c.Close()
		}
		return err == nil
	}, "the orphan to listen")
	token, err := processStartTime(orphan.Process.Pid)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(pidPath, []byte(fmt.Sprintf("%d %s\n", orphan.Process.Pid, token)), 0o644); err != nil {
		t.Fatal(err)
	}
	// After the first (pre-SIGTERM) read the start token reads as another process's: the pid was recycled.
	var reads atomic.Int32
	keep := orphanStartTime
	orphanStartTime = func(pid int) (string, error) {
		if reads.Add(1) == 1 {
			return keep(pid)
		}
		return "recycled", nil
	}
	t.Cleanup(func() { orphanStartTime = keep })
	_ = newTestSupervisor(t, dir, func(c *Config) { c.Port = ports[1]; c.KillGrace = 300 * time.Millisecond })
	select {
	case <-waitDone:
		t.Fatal("the reaper escalated to SIGKILL on a pid whose identity no longer matched")
	case <-time.After(300 * time.Millisecond):
	}
}

// A credential that cannot be had aborts the start before any child exists.
// Mutation: supervisor.spawn, ignore the EnvFunc error -> RED.
func TestEnvFuncErrorAbortsTheSpawn(t *testing.T) {
	dir := t.TempDir()
	fakeEnv(t, dir)
	sup := newTestSupervisor(t, dir, func(c *Config) {
		c.EnvFunc = func() ([]string, error) { return nil, errors.New("the key is unreadable") }
	})
	_, err := sup.EnsureReady(context.Background())
	if err == nil || !strings.Contains(err.Error(), "the key is unreadable") {
		t.Fatalf("EnsureReady = %v, want the start refused with the EnvFunc error", err)
	}
	if n := testutil.SpawnStamps(t, dir); n != 0 {
		t.Fatalf("spawn stamps = %d, want 0: no child may start without its credential", n)
	}
}

// The exit cleanup finishes before the exit is published, so a replacement cannot start until it is done and the
// old child's cleanup cannot remove what the new child just made.
// Mutation: supervisor.waiter, call OnExit after close(c.done)/onExit -> RED.
func TestOnExitFinishesBeforeAReplacementCanSpawn(t *testing.T) {
	dir := t.TempDir()
	fakeEnv(t, dir)
	var cleaned atomic.Bool
	var early atomic.Bool
	var spawns atomic.Int32
	sup := newTestSupervisor(t, dir, func(c *Config) {
		c.OnExit = func() { time.Sleep(300 * time.Millisecond); cleaned.Store(true) }
		c.EnvFunc = func() ([]string, error) {
			if spawns.Add(1) == 2 && !cleaned.Load() {
				early.Store(true) // the second child launched while the first one's cleanup was still running
			}
			return nil, nil
		}
	})
	if _, err := sup.EnsureReady(context.Background()); err != nil {
		t.Fatal(err)
	}
	if err := sup.Stop(context.Background()); err != nil {
		t.Fatal(err)
	}
	if _, err := sup.EnsureReady(context.Background()); err != nil {
		t.Fatal(err)
	}
	if early.Load() {
		t.Fatal("a replacement spawned before the previous child's exit cleanup finished")
	}
}

// Whatever answers /health on the port, the keyed steps never run unless the child just spawned is the listener.
// The child serves another port; a foreign listener (this test) holds the configured one.
// Mutation: supervisor.run, drop the RequireOwnPort check -> RED (Verify, which carries the key, runs).
func TestStartRefusesAPortHeldByAnotherProcess(t *testing.T) {
	dir := t.TempDir()
	fakeEnv(t, dir)
	ports := testutil.FreePorts(t, 2)
	foreign := http.NewServeMux()
	foreign.HandleFunc("GET /health", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) })
	ln, err := net.Listen("tcp", "127.0.0.1:"+strconv.Itoa(ports[0]))
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{Handler: foreign, ReadHeaderTimeout: time.Second}
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(func() { _ = srv.Close() })
	var verified atomic.Bool
	sup := newTestSupervisor(t, dir, func(c *Config) {
		c.Port = ports[0]
		c.RequireOwnPort = true
		c.Args = func(int) []string { return []string{"--port", strconv.Itoa(ports[1])} } // the child serves elsewhere
		c.Verify = func(context.Context, string) error { verified.Store(true); return nil }
	})
	_, err = sup.EnsureReady(context.Background())
	if err == nil || !IsVerifyRefusal(err) {
		t.Fatalf("EnsureReady = %v, want a refusal: the port is held by another process", err)
	}
	if verified.Load() {
		t.Fatal("Verify (which sends the key) ran against a listener that is not the child")
	}
}

// The child that does own its port passes the ownership check.
func TestStartAcceptsAChildThatOwnsItsPort(t *testing.T) {
	dir := t.TempDir()
	fakeEnv(t, dir)
	sup := newTestSupervisor(t, dir, func(c *Config) { c.RequireOwnPort = true })
	if _, err := sup.EnsureReady(context.Background()); err != nil {
		t.Fatalf("a child listening on its own port was refused: %v", err)
	}
}

func mustAbs(t *testing.T, p string) string {
	t.Helper()
	abs, err := filepath.Abs(p)
	if err != nil {
		t.Fatal(err)
	}
	return abs
}
