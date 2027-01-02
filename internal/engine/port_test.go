package engine

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"net"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/anatolykoptev/ox-say/internal/testutil"
)

// foreignServer is another program on a port: it answers 200 to everything, /health included, and counts requests.
type foreignServer struct {
	srv  *http.Server
	hits atomic.Int32
}

func serveForeign(t *testing.T, port int) *foreignServer {
	t.Helper()
	return serveForeignOn(t, loopback(port))
}

func serveForeignOn(t *testing.T, addr string) *foreignServer {
	t.Helper()
	ln, err := net.Listen("tcp4", addr)
	if err != nil {
		t.Fatal(err)
	}
	f := &foreignServer{}
	f.srv = &http.Server{ReadHeaderTimeout: time.Second, Handler: http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		f.hits.Add(1)
		w.WriteHeader(http.StatusOK)
	})}
	go func() { _ = f.srv.Serve(ln) }()
	t.Cleanup(func() { _ = f.srv.Close() })
	return f
}

func (f *foreignServer) assertUntouched(t *testing.T) {
	t.Helper()
	if n := f.hits.Load(); n != 0 {
		t.Fatalf("the foreign listener got %d requests, want none", n)
	}
}

func fakeArgs(port int) []string { return []string{"--port", strconv.Itoa(port)} }

func readyOnAnotherPort(t *testing.T, sup *Supervisor, taken int) string {
	t.Helper()
	base, err := sup.EnsureReady(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if base == "http://"+loopback(taken) {
		t.Fatalf("base = %s: the taken port", base)
	}
	if got := sup.Status().BaseURL; got != base {
		t.Fatalf("status base_url = %q, want %q", got, base)
	}
	resp, err := http.Get(base + "/v1/audio/voices")
	if err != nil {
		t.Fatalf("the child does not serve its reported base URL: %v", err)
	}
	_ = resp.Body.Close()
	return base
}

// syncBuffer is a log sink the supervisor's goroutines and the test share.
type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

// Mutation: port.go pickPort, return the configured port unconditionally -> RED.
func TestATakenDefaultPortMovesTheChild(t *testing.T) {
	dir := t.TempDir()
	fakeEnv(t, dir)
	port := testutil.FreePort(t)
	foreign := serveForeign(t, port)
	var log syncBuffer
	sup := newTestSupervisor(t, dir, func(c *Config) {
		c.Port = port
		c.Logger = slog.New(slog.NewTextHandler(&log, nil))
	})
	base := readyOnAnotherPort(t, sup, port)
	foreign.assertUntouched(t)
	moved := base[strings.LastIndex(base, ":")+1:]
	want := "default_port=" + strconv.Itoa(port) + " port=" + moved
	if n := strings.Count(log.String(), want); n != 1 {
		t.Fatalf("log names %q %d times, want once:\n%s", want, n, log.String())
	}
}

// A program listening on every address holds the port too: macOS lets 127.0.0.1 be bound beside it.
// Mutation: port.go portFree, drop the listening check -> RED on darwin (Linux refuses the bind itself).
func TestAWildcardListenerTakesTheDefaultPort(t *testing.T) {
	dir := t.TempDir()
	fakeEnv(t, dir)
	port := testutil.FreePort(t)
	foreign := serveForeignOn(t, net.JoinHostPort("0.0.0.0", strconv.Itoa(port)))
	sup := newTestSupervisor(t, dir, func(c *Config) { c.Port = port })
	readyOnAnotherPort(t, sup, port)
	foreign.assertUntouched(t)
}

// Mutation: port.go pickPort, drop the PortPinned refusal -> RED.
func TestATakenExplicitPortRefusesTheStart(t *testing.T) {
	dir := t.TempDir()
	fakeEnv(t, dir)
	port := testutil.FreePort(t)
	foreign := serveForeign(t, port)
	sup := newTestSupervisor(t, dir, func(c *Config) {
		c.Port, c.PortPinned, c.PortVar = port, true, "OX_SAY_TEST_PORT"
	})
	_, err := sup.EnsureReady(context.Background())
	want := "port " + strconv.Itoa(port) + " is in use by another process; set OX_SAY_TEST_PORT to a free port"
	if err == nil || !strings.Contains(err.Error(), want) {
		t.Fatalf("err = %v, want %q", err, want)
	}
	foreign.assertUntouched(t)
	if n := testutil.SpawnStamps(t, dir); n != 0 {
		t.Fatalf("spawn stamps = %d, want 0", n)
	}
}

// A port the daemon or a sibling engine owns is taken for a default port even while nothing listens on it.
// Mutation: port.go pickPort, drop the Reserved check of the configured port -> RED.
func TestAReservedPortIsNotTakenByADefault(t *testing.T) {
	for _, pinned := range []bool{false, true} {
		t.Run("pinned="+strconv.FormatBool(pinned), func(t *testing.T) {
			dir := t.TempDir()
			fakeEnv(t, dir)
			port := testutil.FreePort(t)
			sup := newTestSupervisor(t, dir, func(c *Config) {
				c.Port, c.PortPinned, c.Reserved = port, pinned, []int{port}
			})
			base, err := sup.EnsureReady(context.Background())
			if err != nil {
				t.Fatal(err)
			}
			if same := base == "http://"+loopback(port); same != pinned {
				t.Fatalf("base = %s, configured port %d, pinned %v", base, port, pinned)
			}
		})
	}
}

// Another process takes the port after it was chosen and before the child binds it. The child gets another port and
// the process is sent nothing, whether the child exits on the failed bind or stays up without the port.
// Mutations: supervisor.run, drop the retry loop -> RED; port.go childListens, drop the listenerPIDs check -> RED.
func TestAChildThatLosesTheRaceGetsAnotherPort(t *testing.T) {
	for _, alive := range []bool{false, true} {
		t.Run("child_stays_up="+strconv.FormatBool(alive), func(t *testing.T) {
			dir := t.TempDir()
			fakeEnv(t, dir)
			ports := testutil.FreePorts(t, 2)
			var foreign *foreignServer
			sup := newTestSupervisor(t, dir, func(c *Config) {
				c.Port = ports[0]
				c.Args = func(port int) []string {
					if foreign == nil {
						foreign = serveForeign(t, port)
						if alive {
							return fakeArgs(ports[1])
						}
					}
					return fakeArgs(port)
				}
			})
			readyOnAnotherPort(t, sup, ports[0])
			foreign.assertUntouched(t)
			if n := sup.Status().Starts; n != 2 {
				t.Fatalf("starts = %d, want 2", n)
			}
		})
	}
}

// The tries are bounded, and an explicit port gets one: the refusal names the port.
// Mutation: supervisor.run, drop `|| try == maxPortTries` -> RED (the start never ends before its timeout);
// drop `s.cfg.PortPinned ||` -> RED (the pinned case spawns again).
func TestLostRacesAreBounded(t *testing.T) {
	for _, pinned := range []bool{false, true} {
		t.Run("pinned="+strconv.FormatBool(pinned), func(t *testing.T) {
			dir := t.TempDir()
			fakeEnv(t, dir)
			sup := newTestSupervisor(t, dir, func(c *Config) {
				c.PortPinned = pinned
				c.Args = func(port int) []string {
					serveForeign(t, port)
					return fakeArgs(port)
				}
			})
			_, err := sup.EnsureReady(context.Background())
			if err == nil || !strings.Contains(err.Error(), PortTaken) || !errors.Is(err, ErrPort) {
				t.Fatalf("err = %v, want the taken port named, as ErrPort", err)
			}
			want := maxPortTries
			if pinned {
				want = 1
			}
			if n := sup.Status().Starts; n != want {
				t.Fatalf("starts = %d, want %d", n, want)
			}
		})
	}
}

// The GPU lease the first child's exit returned is taken again for its replacement.
// Mutation: supervisor.detach, never reclaim -> RED (the lease is free while the child is up).
func TestAReplacementChildHoldsTheGPULease(t *testing.T) {
	dir := t.TempDir()
	fakeEnv(t, dir)
	lease := NewGPULease()
	var raced bool
	sup := newTestSupervisor(t, dir, func(c *Config) {
		c.GPU = lease
		c.Args = func(port int) []string {
			if !raced {
				raced = true
				serveForeign(t, port)
			}
			return fakeArgs(port)
		}
	})
	if _, err := sup.EnsureReady(context.Background()); err != nil {
		t.Fatal(err)
	}
	if !lease.Held() {
		t.Fatal("the replacement child runs without the GPU lease")
	}
	sup.Shutdown()
	testutil.WaitFor(t, 5*time.Second, func() bool { return !lease.Held() }, "the lease to return")
}

// Each spawn looks at the port again: back to the default once it is free, away from it once it is taken.
// Mutation: supervisor.start, keep the first port picked -> RED.
func TestARespawnReevaluatesThePort(t *testing.T) {
	dir := t.TempDir()
	fakeEnv(t, dir)
	port := testutil.FreePort(t)
	foreign := serveForeign(t, port)
	sup := newTestSupervisor(t, dir, func(c *Config) { c.Port = port })
	readyOnAnotherPort(t, sup, port)

	if err := foreign.srv.Close(); err != nil {
		t.Fatal(err)
	}
	if err := sup.Stop(context.Background()); err != nil {
		t.Fatal(err)
	}
	base, err := sup.EnsureReady(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if base != "http://"+loopback(port) {
		t.Fatalf("base = %s, want the freed default port %d", base, port)
	}

	if err := sup.Stop(context.Background()); err != nil {
		t.Fatal(err)
	}
	foreign = serveForeign(t, port)
	readyOnAnotherPort(t, sup, port)
	foreign.assertUntouched(t)
}

// LiveURL is what the daemon registers voices through: a starting child that is not yet the listener has no URL.
// Mutation: supervisor.LiveURL, drop `&& s.child.owned` -> RED.
func TestLiveURLWaitsForTheChildToOwnItsPort(t *testing.T) {
	dir := t.TempDir()
	fakeEnv(t, dir)
	other := testutil.FreePort(t)
	sup := newTestSupervisor(t, dir, func(c *Config) {
		c.StartupTimeout = 2 * time.Second
		c.Args = func(int) []string { return fakeArgs(other) }
	})
	done := make(chan struct{})
	go func() {
		defer close(done)
		_, _ = sup.EnsureReady(context.Background())
	}()
	testutil.WaitFor(t, 5*time.Second, func() bool { return sup.Status().PID != 0 }, "the spawn")
	if url, ok := sup.LiveURL(); ok {
		t.Fatalf("LiveURL = %q for a child that does not own its port", url)
	}
	<-done
}

// An orphan on a moved port is still recognised: the pidfile, not the port, names it.
func TestReapAnOrphanOnAMovedPort(t *testing.T) {
	dir := t.TempDir()
	fakeEnv(t, dir)
	port := testutil.FreePort(t)
	serveForeign(t, port)
	first := newTestSupervisor(t, dir, func(c *Config) { c.Port = port })
	readyOnAnotherPort(t, first, port)
	pid := first.Status().PID

	newTestSupervisor(t, dir, func(c *Config) { c.Port = port })
	testutil.WaitFor(t, 5*time.Second, func() bool { return !processAlive(pid) }, "the orphan to be reaped")
}
