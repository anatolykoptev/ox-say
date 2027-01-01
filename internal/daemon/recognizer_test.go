package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/anatolykoptev/ox-say/internal/config"
	"github.com/anatolykoptev/ox-say/internal/engine"
	"github.com/anatolykoptev/ox-say/internal/meeting"
	"github.com/anatolykoptev/ox-say/internal/testutil"
)

// gigaamDaemon is a daemon of a Russian-speaking user with the fake engine behind both recognizers; the model names
// (gigaam.gguf, parakeet.bin) say in the fake's log which one ran.
func gigaamDaemon(t *testing.T, server bool) (d *Daemon, log, src string) {
	t.Helper()
	return newGigaamDaemon(t, server, nil)
}

// gigaamDaemonTuned is gigaamDaemon with the server, its supervisor's config edited.
func gigaamDaemonTuned(t *testing.T, tune func(*engine.Config)) (d *Daemon, log, src string) {
	t.Helper()
	return newGigaamDaemon(t, true, tune)
}

func newGigaamDaemon(t *testing.T, server bool, tune func(*engine.Config)) (d *Daemon, log, src string) {
	t.Helper()
	dir := t.TempDir()
	fakeEnv(t, dir)
	d = newTestDaemonSTT(t, dir, nil, nil, tune)
	log = sttFake(t, d, dir, server)
	d.Cfg.STTLanguages = []string{"ru", "en"}
	d.Cfg.STTGigaAMBin = os.Args[0]
	d.Cfg.STTGigaAMModel = filepath.Join(dir, "gigaam.gguf")
	if err := os.WriteFile(d.Cfg.STTGigaAMModel, []byte("fake"), 0o644); err != nil {
		t.Fatal(err)
	}
	return d, log, testutil.WriteTinyWAV(t, dir, "in.wav")
}

func transcribeRU(t *testing.T, d *Daemon, src string) string {
	t.Helper()
	res, err := d.Transcribe(context.Background(), TranscribeInput{AudioPath: src})
	if err != nil {
		t.Fatal(err)
	}
	if res.Text == "" {
		t.Fatal("empty text from a successful transcription")
	}
	return res.Engine
}

// lastModel is the file name of the -m argument of the newest "serve" or "argv" record.
func lastModel(t *testing.T, log, prefix string) string {
	t.Helper()
	lines := linesWith(sttLogLines(t, log), prefix)
	if len(lines) == 0 {
		return ""
	}
	f := strings.Split(lines[len(lines)-1], "\t")
	for i, a := range f {
		if a == "-m" && i+1 < len(f) {
			return filepath.Base(f[i+1])
		}
	}
	return ""
}

// The selection rule reaches the resident server and the per-call CLI.
// Mutation: spawn the server with STTModel in sttSpawnArgs, or pass d.Cfg.STTModel as stt.Options.Model -> RED.
func TestRussianUserGetsGigaAM(t *testing.T) {
	d, log, src := gigaamDaemon(t, true)
	transcribeRU(t, d, src)
	if got := lastModel(t, log, "serve\t"); got != "gigaam.gguf" {
		t.Fatalf("server model = %q, want gigaam.gguf", got)
	}

	d, log, src = gigaamDaemon(t, false)
	if got := transcribeRU(t, d, src); got != "gigaam" {
		t.Fatalf("answered by %q, want gigaam", got)
	}
	if got := lastModel(t, log, "argv\t"); got != "gigaam.gguf" {
		t.Fatalf("CLI model = %q, want gigaam.gguf", got)
	}
	if s := d.recognizerStatus(); s.Main != "gigaam" || s.Backup != "parakeet" || s.LastAnswered != "gigaam" || s.Fallback != "" {
		t.Fatalf("status = %+v", s)
	}
}

// Mutation: drop the Backup assignment in Daemon.Transcribe -> RED (ModelError, nothing answers); drop the
// reconcile in sttReady -> RED (the running server keeps GigaAM).
func TestBackupAnswersWhenTheMainModelIsGone(t *testing.T) {
	d, log, src := gigaamDaemon(t, true)
	transcribeRU(t, d, src)
	if err := os.Remove(d.Cfg.STTGigaAMModel); err != nil {
		t.Fatal(err)
	}
	if got := transcribeRU(t, d, src); got != "parakeet" {
		t.Fatalf("answered by %q, want parakeet", got)
	}
	if got := lastModel(t, log, "serve\t"); got != "parakeet.bin" {
		t.Fatalf("server model = %q, want parakeet.bin", got)
	}
	if s := d.recognizerStatus(); s.Fallback != "model_missing" || s.Server != "parakeet" {
		t.Fatalf("status = %+v", s)
	}
}

// Mutation: drop the mainFailedToStart retry in sttReady -> RED (the server never starts the backup).
func TestBackupServerStartsWhenTheMainEngineWillNot(t *testing.T) {
	d, log, src := gigaamDaemon(t, true)
	t.Setenv("OXSAY_FAKE_STT_SERVE_EXIT_MODEL", "gigaam.gguf")
	transcribeRU(t, d, src)
	if got := lastModel(t, log, "serve\t"); got != "parakeet.bin" {
		t.Fatalf("server model = %q, want parakeet.bin", got)
	}
	if s := d.recognizerStatus(); s.Fallback != "engine_start_failed" {
		t.Fatalf("status = %+v", s)
	}
}

// Mutation: drop OnFallback in Daemon.Transcribe -> RED (the status says nothing); drop the backup decode in
// stt.Transcribe -> RED (the decode error reaches the user).
func TestBackupAnswersWhenTheMainDecodeFails(t *testing.T) {
	d, log, src := gigaamDaemon(t, false)
	t.Setenv("OXSAY_FAKE_STT_FAIL_MODEL", "gigaam.gguf")
	if got := transcribeRU(t, d, src); got != "parakeet" {
		t.Fatalf("answered by %q, want parakeet", got)
	}
	if got := lastModel(t, log, "argv\t"); got != "parakeet.bin" {
		t.Fatalf("CLI model = %q, want parakeet.bin", got)
	}
	if s := d.recognizerStatus(); s.Fallback != "decode_failed" || s.LastAnswered != "parakeet" {
		t.Fatalf("status = %+v", s)
	}
}

// Silence is an answer: an empty text from a successful decode must not send the request to the backup.
// Mutation: fall back on res.Text == "" in stt.Transcribe -> RED (a second run appears).
func TestSilenceDoesNotWakeTheBackup(t *testing.T) {
	d, log, src := gigaamDaemon(t, false)
	t.Setenv("OXSAY_FAKE_STT_JSON", `{"engine":"gigaam","duration_s":0.05,"elapsed_s":0.01,"text":"","segments":[],"words":[]}`)
	res, err := d.Transcribe(context.Background(), TranscribeInput{AudioPath: src})
	if err != nil || res.Text != "" {
		t.Fatalf("res = %+v, err = %v", res, err)
	}
	if n := len(linesWith(sttLogLines(t, log), "argv\t")); n != 1 {
		t.Fatalf("engine runs = %d, want 1", n)
	}
}

// A streaming dictation is a transcription too: its finish names the model that decoded it, and /status records it.
// Mutation: drop the finishAnswered call in sttSessionOp -> RED (no engine in the body, nothing last answered).
func TestSessionFinishNamesTheRecognizer(t *testing.T) {
	d, _, _ := gigaamDaemon(t, true)
	sttVADModel(t, d, t.TempDir())
	base := sessBase(transcriptionServer(t, d))
	_, body := sessReq(t, http.MethodPost, base, "application/json", []byte("{}"))
	var created struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(body, &created); err != nil || created.ID == "" {
		t.Fatalf("create body = %s", body)
	}
	sessReq(t, http.MethodPost, base+"/"+created.ID+"/audio", "application/octet-stream", make([]byte, 640))
	code, body := sessReq(t, http.MethodPost, base+"/"+created.ID+"/finish", "application/json", []byte("{}"))
	var fin struct {
		Text   string `json:"text"`
		Engine string `json:"engine"`
	}
	if err := json.Unmarshal(body, &fin); err != nil || code != http.StatusOK || fin.Text == "" {
		t.Fatalf("finish: %d %s", code, body)
	}
	if fin.Engine != "gigaam" || d.recognizerStatus().LastAnswered != "gigaam" {
		t.Fatalf("finish engine = %q, status = %+v, want gigaam", fin.Engine, d.recognizerStatus())
	}
}

// A dictation session lives in the server's process, so the server is not swapped under one.
// Mutation: drop `d.sttSessions() == 0` in sttReady -> RED (a parakeet server replaces the one holding the session).
func TestServerIsNotSwappedUnderAnOpenSession(t *testing.T) {
	d, log, _ := gigaamDaemon(t, true)
	sttVADModel(t, d, t.TempDir())
	base := sessBase(transcriptionServer(t, d))
	code, body := sessReq(t, http.MethodPost, base, "application/json", []byte("{}"))
	var created struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(body, &created); err != nil || code != http.StatusOK {
		t.Fatalf("create: %d %s", code, body)
	}
	if err := os.Remove(d.Cfg.STTGigaAMModel); err != nil {
		t.Fatal(err)
	}
	ready := func() {
		t.Helper()
		_, release, err := d.sttReady(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		release()
	}
	ready()
	if got := lastModel(t, log, "serve\t"); got != "gigaam.gguf" {
		t.Fatalf("server model with a session open = %q, want gigaam.gguf", got)
	}
	sessReq(t, http.MethodDelete, base+"/"+created.ID, "", nil)
	ready()
	if got := lastModel(t, log, "serve\t"); got != "parakeet.bin" {
		t.Fatalf("server model after the session = %q, want parakeet.bin", got)
	}
}

// Once the main engine failed to start, the server keeps the backup for mainRetryAfter, then tries the main again.
// Mutation: drop the downUntil assignment in mainFailedToStart -> RED.
func TestBackupIsHeldAfterTheMainFailsToStart(t *testing.T) {
	d, _, src := gigaamDaemon(t, true)
	t.Setenv("OXSAY_FAKE_STT_SERVE_EXIT_MODEL", "gigaam.gguf")
	transcribeRU(t, d, src)
	t.Setenv("OXSAY_FAKE_STT_SERVE_EXIT_MODEL", "")
	if got := d.serverRecognizer().ID; got != "parakeet" {
		t.Fatalf("recognizer right after the failed start = %q, want parakeet", got)
	}
	if left := time.Until(d.rec.downUntil); left < 9*time.Minute || left > 10*time.Minute {
		t.Fatalf("hold = %s, want 10 minutes", left)
	}
	d.rec.downUntil = time.Now().Add(-time.Second)
	if got := d.serverRecognizer().ID; got != "gigaam" {
		t.Fatalf("recognizer after the hold = %q, want gigaam", got)
	}
}

// Another recognizer does not sleep out the backoff the old one earned: with an hour of it, both the retry after a
// failed start and a swap after a crash must answer at once.
// Mutation: drop either ResetBackoff call in sttReady -> RED (context deadline).
func TestAChangedRecognizerDoesNotWaitOutTheBackoff(t *testing.T) {
	hour := func(c *engine.Config) { c.RestartBackoffInitial, c.RestartBackoffMax = time.Hour, time.Hour }
	ready := func(t *testing.T, d *Daemon) {
		t.Helper()
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		_, release, err := d.sttReady(ctx)
		if err != nil {
			t.Fatal(err)
		}
		release()
	}
	t.Run("the main engine will not start", func(t *testing.T) {
		d, log, _ := gigaamDaemonTuned(t, hour)
		t.Setenv("OXSAY_FAKE_STT_SERVE_EXIT_MODEL", "gigaam.gguf")
		ready(t, d)
		if got := lastModel(t, log, "serve\t"); got != "parakeet.bin" {
			t.Fatalf("server model = %q, want parakeet.bin", got)
		}
	})
	t.Run("the model goes away after a crash", func(t *testing.T) {
		d, log, _ := gigaamDaemonTuned(t, hour)
		ready(t, d)
		if err := syscall.Kill(d.STTSup.Status().PID, syscall.SIGKILL); err != nil {
			t.Fatal(err)
		}
		for i := 0; d.STTSup.Backoff() == 0; i++ {
			if i == 500 {
				t.Fatal("the killed server never entered its backoff")
			}
			time.Sleep(10 * time.Millisecond)
		}
		if err := os.Remove(d.Cfg.STTGigaAMModel); err != nil {
			t.Fatal(err)
		}
		ready(t, d)
		if got := lastModel(t, log, "serve\t"); got != "parakeet.bin" {
			t.Fatalf("server model = %q, want parakeet.bin", got)
		}
	})
}

// A taken port is no fault of the recognizer: GigaAM keeps answering (per call), and the refused start keeps its
// backoff. The second case has GigaAM down already, so the server wants the backup while the last spawn was GigaAM's.
// Mutations: drop engine.ErrPort from mainFailedToStart -> the first case RED; drop `&& !refused` in sttReady -> the
// second RED.
func TestATakenPortIsNotTheRecognizersFault(t *testing.T) {
	for _, tc := range []struct {
		name       string
		modelGone  bool
		answeredBy string
	}{
		{"the main recognizer is fine", false, "gigaam"},
		{"the main model is gone", true, "parakeet"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			port := testutil.FreePort(t)
			d, _, src := gigaamDaemonTuned(t, func(c *engine.Config) {
				c.Port, c.PortPinned, c.PortVar = port, true, "OX_SAY_STT_PORT"
				c.RestartBackoffInitial, c.RestartBackoffMax = time.Hour, time.Hour
			})
			transcribeRU(t, d, src) // an earlier successful start, on GigaAM
			if err := d.STTSup.Stop(context.Background()); err != nil {
				t.Fatal(err)
			}
			ln, err := net.Listen("tcp", "127.0.0.1:"+strconv.Itoa(port))
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = ln.Close() }()
			if tc.modelGone {
				if err := os.Remove(d.Cfg.STTGigaAMModel); err != nil {
					t.Fatal(err)
				}
			}
			ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
			defer cancel()
			if _, _, err := d.sttReady(ctx); !errors.Is(err, engine.ErrPort) {
				t.Fatalf("first request: err = %v, want the port refusal", err)
			}
			if _, _, err := d.sttReady(ctx); err == nil || !strings.Contains(err.Error(), "cooling down") {
				t.Fatalf("second request: err = %v, want the backoff kept", err)
			}
			if got := transcribeRU(t, d, src); got != tc.answeredBy {
				t.Fatalf("answered by %q, want %s", got, tc.answeredBy)
			}
			if !d.rec.downUntil.IsZero() {
				t.Fatal("the main recognizer was marked down over a taken port")
			}
		})
	}
}

// A meeting waits for a recognizer model only while neither is there.
// Mutation: drop the backup stat in TranscribeReady -> RED.
func TestAMeetingDoesNotWaitWhileTheBackupModelIsThere(t *testing.T) {
	d, _, _ := gigaamDaemon(t, false)
	if err := os.Remove(d.Cfg.STTGigaAMModel); err != nil {
		t.Fatal(err)
	}
	if got := d.Meet.TranscribeReady(); got != "" {
		t.Fatalf("with the backup model only: waiting for %q", got)
	}
	if err := os.Remove(d.Cfg.STTModel); err != nil {
		t.Fatal(err)
	}
	if got := d.Meet.TranscribeReady(); got != meeting.WaitSTTModel {
		t.Fatalf("with no model: %q, want %q", got, meeting.WaitSTTModel)
	}
}

// An orphaned server of either recognizer is reaped at the next start.
// Mutation: drop cfg.STTGigaAMBin from ReapBins -> RED.
func TestBothRecognizerEnginesAreReaped(t *testing.T) {
	var bins []string
	var cfg *config.Config
	d := newTestDaemonSTT(t, t.TempDir(), func(c *config.Config) {
		c.STTBin, c.STTGigaAMBin, cfg = "/e/ox-stt", "/e/ox-gigaam", c
	}, nil, func(sc *engine.Config) { bins = sc.ReapBins() })
	if want := []string{cfg.STTBin, d.Cfg.STTGigaAMBin}; !slices.Equal(bins, want) || want[1] != "/e/ox-gigaam" {
		t.Fatalf("reap list = %v, want %v", bins, want)
	}
}

// ox-gigaam's one-shot CLI checks for speech with the VAD model; ox-stt's CLI refuses the flag.
// Mutation: drop VADModel in Daemon.Transcribe or the --vad in decodeCLI -> RED; drop the recognizer condition
// there -> RED (the Parakeet backup gets --vad).
func TestCLIGetsTheVADModelForGigaAMOnly(t *testing.T) {
	d, log, src := gigaamDaemon(t, false)
	d.Cfg.STTVADModel = filepath.Join(t.TempDir(), "vad.bin")
	if err := os.WriteFile(d.Cfg.STTVADModel, []byte("vad"), 0o600); err != nil {
		t.Fatal(err)
	}
	transcribeRU(t, d, src)
	argv := func() string {
		lines := linesWith(sttLogLines(t, log), "argv\t")
		return lines[len(lines)-1]
	}
	if got := argv(); !strings.Contains(got, "\t--vad\t"+d.Cfg.STTVADModel) {
		t.Fatalf("GigaAM argv without the VAD model: %q", got)
	}
	t.Setenv("OXSAY_FAKE_STT_FAIL_MODEL", "gigaam.gguf")
	if got := transcribeRU(t, d, src); got != "parakeet" {
		t.Fatalf("answered by %q, want parakeet", got)
	}
	if got := argv(); strings.Contains(got, "--vad") {
		t.Fatalf("the backup CLI got --vad: %q", got)
	}
}
