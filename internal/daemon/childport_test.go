package daemon

import (
	"context"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/anatolykoptev/ox-say/internal/config"
	"github.com/anatolykoptev/ox-say/internal/engine"
	"github.com/anatolykoptev/ox-say/internal/testutil"
)

// Every child engine the daemon builds moves off a taken default port and refuses a taken explicit one, naming the
// variable that moves it.
// Mutations: in the engine's Config (service.go, voxcpm2.go, notesbackend.go) delete `PortPinned:` or `PortVar:`
// -> RED (the pinned case); delete `Reserved:` -> RED (the daemon-port case).
func TestEveryChildEngineHandlesATakenPort(t *testing.T) {
	for _, tc := range []struct {
		env  string
		fake string // the variable that selects this engine's fake child
		port func(*config.Config) (*int, *bool)
		sup  func(*Daemon) *engine.Supervisor
	}{
		{"OX_SAY_ENGINE_PORT", "OXSAY_FAKE_CHILD", func(c *config.Config) (*int, *bool) { return &c.EnginePort, &c.EnginePortSet },
			func(d *Daemon) *engine.Supervisor { return d.Sup }},
		{"OX_SAY_STT_PORT", "OXSAY_FAKE_STT", func(c *config.Config) (*int, *bool) { return &c.STTPort, &c.STTPortSet },
			func(d *Daemon) *engine.Supervisor { return d.STTSup }},
		{"OX_SAY_STT_PACK_PORT", "OXSAY_FAKE_STT", func(c *config.Config) (*int, *bool) { return &c.STTPackPort, &c.STTPackPortSet },
			func(d *Daemon) *engine.Supervisor { return d.PackSup }},
		{"OX_SAY_VOXCPM2_PORT", "OXSAY_FAKE_VOX", func(c *config.Config) (*int, *bool) { return &c.VoxCPM2Port, &c.VoxCPM2PortSet },
			func(d *Daemon) *engine.Supervisor { return d.VoxSup }},
		{"OX_SAY_NOTES_PORT", "OXSAY_FAKE_LLM", func(c *config.Config) (*int, *bool) { return &c.NotesPort, &c.NotesPortSet },
			func(d *Daemon) *engine.Supervisor { return d.LLMSup }},
	} {
		for _, pinned := range []bool{false, true} {
			t.Run(tc.env+"_pinned="+strconv.FormatBool(pinned), func(t *testing.T) {
				dir := t.TempDir()
				t.Setenv(tc.fake, "1")
				t.Setenv("OXSAY_FAKE_DIR", dir)
				ports := testutil.FreePorts(t, 6)
				addr := ports[5]
				var taken int
				var hits atomic.Int32
				d := newChildPortDaemon(t, dir, func(c *config.Config) {
					c.EnginePort, c.STTPort, c.VoxCPM2Port, c.NotesPort = ports[0], ports[1], ports[2], ports[3]
					c.STTPackPort = ports[4]
					c.Port = strconv.Itoa(addr)
					port, set := tc.port(c)
					*set = pinned
					taken = *port
					if !pinned {
						*port, taken = addr, addr // the daemon's own port: free, and never a child's
						return
					}
					serveStranger(t, taken, &hits)
				})
				base, err := tc.sup(d).EnsureReady(context.Background())
				if pinned {
					want := "set " + tc.env + " to a free port"
					if err == nil || !strings.Contains(err.Error(), want) {
						t.Fatalf("EnsureReady = %q, %v; want a refusal with %q", base, err, want)
					}
				} else if err != nil || strings.HasSuffix(base, ":"+strconv.Itoa(taken)) {
					t.Fatalf("EnsureReady = %q, %v; want a port other than %d", base, err, taken)
				}
				if n := hits.Load(); n != 0 {
					t.Fatalf("the foreign listener got %d requests, want none", n)
				}
			})
		}
	}
}

func newChildPortDaemon(t *testing.T, dir string, edit func(*config.Config)) *Daemon {
	t.Helper()
	cfg := testCfg(t, dir)
	cfg.GPUMemory = config.GPUMemoryUnified
	cfg.STTServer = "on"
	model := filepath.Join(dir, "models", config.NotesModelFile)
	if err := os.MkdirAll(filepath.Dir(model), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(model, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg.NotesBin, cfg.NotesModel = os.Args[0], model
	cfg.STTBin, cfg.STTPackBin, cfg.VoxCPM2Bin = os.Args[0], os.Args[0], os.Args[0]
	edit(cfg)
	tune := func(c *engine.Config) { c.StartupTimeout, c.KillGrace = 15*time.Second, 2*time.Second }
	d, err := newDaemon(cfg, nil, tune, tune, tune, tune)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(d.Shutdown)
	return d
}

func serveStranger(t *testing.T, port int, hits *atomic.Int32) {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:"+strconv.Itoa(port))
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{ReadHeaderTimeout: time.Second, Handler: http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hits.Add(1)
		w.WriteHeader(http.StatusOK)
	})}
	go func() { _ = srv.Serve(ln) }()
	t.Cleanup(func() { _ = srv.Close() })
}
