package meeting

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"
)

// scripts/probe-notes-mlx.sh stages a fixture as a finished meeting: its --emit-manifest output plus a transcript.json.
// The release gate would be unusable if the real Store refused that manifest or Retry refused the meeting, so this loads
// the script's own output (one definition) through the real Store and Runner.Retry's status rule.
// Mutation: change "status":"done" in emit_manifest to "recording" -> RED (Retry refuses the meeting).
func TestReleaseGateManifestIsARetryableMeeting(t *testing.T) {
	if _, err := exec.LookPath("jq"); err != nil {
		t.Skip("jq not installed")
	}
	script, err := filepath.Abs(filepath.Join("..", "..", "scripts", "probe-notes-mlx.sh"))
	if err != nil {
		t.Fatal(err)
	}
	root := t.TempDir()
	fixture := filepath.Join(root, "fx.json")
	if err := os.WriteFile(fixture, []byte(`[{"speaker":"me","s":0,"e":5.5,"text":"hello there"},{"speaker":"them","s":5.5,"e":3600.25,"text":"world"}]`), 0o600); err != nil {
		t.Fatal(err)
	}
	const id = "20260101-000000-abcdef"
	out, err := exec.Command("bash", script, "--emit-manifest", id, fixture).Output()
	if err != nil {
		t.Fatalf("emit-manifest: %v", err)
	}
	store := &Store{Root: filepath.Join(root, "meetings")}
	dir, err := store.Dir(id)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, ManifestFile), out, 0o600); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(fixture)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, TranscriptJSON), raw, 0o600); err != nil {
		t.Fatal(err)
	}
	m, err := store.Load(id)
	if err != nil {
		t.Fatalf("the Store refused the staged manifest: %v", err)
	}
	if m.ID != id || m.Status != StatusDone || m.DurationS != 3600.25 {
		t.Fatalf("manifest = %+v", m)
	}
	// The status rule Retry applies: a finished meeting with a readable transcript goes to the notes step.
	if next, ok := resumeStatus(dir, m); !ok || next != StatusSummarizing {
		t.Fatalf("resumeStatus = %q %v, want summarizing: Retry would not run the notes", next, ok)
	}
	if m.Started.IsZero() || m.Started.After(time.Now().Add(time.Minute)) {
		t.Fatalf("started = %v", m.Started)
	}
}
