package scripts_test

import (
	"testing"

	"github.com/anatolykoptev/ox-say/internal/config"
	"github.com/anatolykoptev/ox-say/scripts"
)

// The daemon's GigaAM download is what the installer script installs.
func TestGigaAMPin(t *testing.T) {
	p, err := scripts.GigaAM()
	if err != nil {
		t.Fatal(err)
	}
	if p.File != config.STTGigaAMModelFile || p.Size != 255076352 || p.URL[:8] != "https://" {
		t.Fatalf("pin = %+v", p)
	}
}
