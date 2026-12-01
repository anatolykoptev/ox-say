package engine

import (
	"context"
	"os"
	"path/filepath"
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
		c.EnvFunc = func() []string {
			stamp := first
			if calls.Add(1) > 1 {
				stamp = second
			}
			return []string{"OXSAY_FAKE_CHILD=1", "OXSAY_FAKE_DIR=" + stamp}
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
		c.Port = testutil.FreePort(t)
	})
	testutil.WaitFor(t, 5*time.Second, func() bool { return !processAlive(orphan) }, "the orphan child to be reaped")
}

func mustAbs(t *testing.T, p string) string {
	t.Helper()
	abs, err := filepath.Abs(p)
	if err != nil {
		t.Fatal(err)
	}
	return abs
}
