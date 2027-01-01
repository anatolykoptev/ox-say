package cli

import (
	"log/slog"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	mcpserver "github.com/anatolykoptev/go-mcpserver"
	"github.com/anatolykoptev/ox-say/internal/config"
	"github.com/anatolykoptev/ox-say/internal/daemon"
	"github.com/anatolykoptev/ox-say/internal/testutil"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// `ox-say serve` takes up the speech download a previous daemon did not finish. The pack is on disk, so taking it up
// only commits the choice, with no network.
// Mutation: internal/cli/cli.go cmdServe — delete `d.ResumeSpeechDownload()` -> RED.
func TestServeResumesTheSpeechChoice(t *testing.T) {
	home := t.TempDir()
	ports := testutil.FreePorts(t, 4)
	t.Setenv("OX_SAY_HOME", home)
	t.Setenv("OX_SAY_ADDR", net.JoinHostPort("127.0.0.1", strconv.Itoa(ports[0])))
	t.Setenv("OX_SAY_ENGINE_LOG_DIR", filepath.Join(home, "logs"))
	t.Setenv("OX_SAY_ENGINE_PORT", strconv.Itoa(ports[1]))
	t.Setenv("OX_SAY_STT_PORT", strconv.Itoa(ports[2]))
	t.Setenv("OX_SAY_STT_PACK_PORT", strconv.Itoa(ports[3]))

	pack, _, ok := config.SpeechPackFor("tr")
	if !ok {
		t.Fatal("no pack")
	}
	var cfg *config.Config
	oldNew, oldRun := newDaemon, runMCP
	defer func() { newDaemon, runMCP = oldNew, oldRun }()
	newDaemon = func(c *config.Config, l *slog.Logger) (*daemon.Daemon, error) {
		cfg = c
		for path, body := range map[string]string{
			c.SpeechPackPath(pack.ID): "fake",
			c.SpeechLIDPath():         "fake",
			c.SpeechChoicePath():      `{"language":"tr","pending":{"effective":"en"}}`,
		} {
			if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
				return nil, err
			}
			if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
				return nil, err
			}
		}
		return daemon.New(c, l)
	}
	served := false
	runMCP = func(_ *mcp.Server, c mcpserver.Config) error {
		served = true
		defer c.OnShutdown()
		if ch := cfg.SavedSpeechChoice(); ch == nil || ch.Language != "tr" || ch.Pending != nil {
			t.Errorf("choice as serve starts = %+v", ch)
		}
		return nil
	}

	var out, errb strings.Builder
	if code := Run([]string{"serve"}, &out, &errb, "test"); code != 0 {
		t.Fatalf("serve exit %d: %s", code, errb.String())
	}
	if !served {
		t.Fatal("serve never ran")
	}
}
