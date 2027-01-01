package daemon

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/anatolykoptev/ox-say/internal/config"
	"github.com/anatolykoptev/ox-say/internal/engine"
	"github.com/anatolykoptev/ox-say/internal/pcm"
	"github.com/anatolykoptev/ox-say/internal/stt"
	"github.com/anatolykoptev/ox-say/internal/testutil"
	"github.com/anatolykoptev/ox-say/scripts"
)

// speechOrigin serves fake pack files and points speechDownloadFiles at them; alter changes what a file's pin says.
func speechOrigin(t *testing.T, alter func(f *speechFile)) {
	t.Helper()
	bodies := map[string][]byte{}
	for _, name := range []string{"pack", "lid"} {
		var b bytes.Buffer
		gz := gzip.NewWriter(&b)
		_, _ = gz.Write([]byte("model " + name))
		_ = gz.Close()
		bodies["/"+name] = b.Bytes()
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write(bodies[r.URL.Path])
	}))
	t.Cleanup(srv.Close)
	old := speechDownloadFiles
	speechDownloadFiles = func(cfg *config.Config, id string) ([]speechFile, error) {
		if id == config.RecognizerGigaAM { // its pin is gigaamOrigin's to serve
			return old(cfg, id)
		}
		var files []speechFile
		for name, dest := range map[string]string{"/pack": cfg.SpeechPackPath(id), "/lid": cfg.SpeechLIDPath()} {
			sum := sha256.Sum256(bodies[name])
			f := speechFile{URL: srv.URL + name, SHA256: hex.EncodeToString(sum[:]), Size: int64(len(bodies[name])), Dest: dest}
			if alter != nil && name == "/pack" {
				alter(&f)
			}
			files = append(files, f)
		}
		return files, nil
	}
	t.Cleanup(func() { speechDownloadFiles = old })
}

// packDaemon is a daemon with the fake engine behind the main and the pack recognizer.
func packDaemon(t *testing.T, server bool) (d *Daemon, log, src string) {
	t.Helper()
	return packDaemonTuned(t, server, nil)
}

// packDaemonTuned is packDaemon with the speech servers' supervisor config edited.
func packDaemonTuned(t *testing.T, server bool, tune func(*engine.Config)) (d *Daemon, log, src string) {
	t.Helper()
	dir := t.TempDir()
	fakeEnv(t, dir)
	d = newTestDaemonSTT(t, dir, func(c *config.Config) { c.STTPackBin = os.Args[0] }, nil, tune)
	log = sttFake(t, d, dir, server)
	if !server {
		d.PackSup = nil
	}
	d.Cfg.STTVADModel = filepath.Join(dir, "vad.bin")
	if err := os.WriteFile(d.Cfg.STTVADModel, []byte("fake"), 0o644); err != nil {
		t.Fatal(err)
	}
	return d, log, testutil.WriteTinyWAV(t, dir, "in.wav")
}

func speechMux(d *Daemon) http.Handler {
	mux := http.NewServeMux()
	d.Routes(mux)
	return mux
}

func jsonReq(method, path, body string) *http.Request {
	r := httptest.NewRequest(method, path, strings.NewReader(body))
	r.Header.Set("Content-Type", "application/json")
	return r
}

func chooseLanguage(t *testing.T, d *Daemon, lang string) (int, speechLanguageGet) {
	t.Helper()
	w := serve(speechMux(d), jsonReq(http.MethodPut, "/v1/speech/language", `{"language":"`+lang+`"}`))
	var got speechLanguageGet
	_ = json.Unmarshal(w.Body.Bytes(), &got)
	return w.Code, got
}

func speechGet(t *testing.T, d *Daemon) speechLanguageGet {
	t.Helper()
	w := serve(speechMux(d), httptest.NewRequest(http.MethodGet, "/v1/speech/language", nil))
	var got speechLanguageGet
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	return got
}

// settled waits for the download to leave the downloading state.
func settled(t *testing.T, d *Daemon) speechLanguageGet {
	t.Helper()
	for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(5 * time.Millisecond) {
		got := speechGet(t, d)
		if got.Pack == nil || got.Pack.State != "downloading" {
			return got
		}
		if time.Now().After(deadline) {
			t.Fatalf("the download did not end: %+v", got.Pack)
		}
	}
}

// Choosing a pack language downloads it, checks it, unpacks it and then recognizes with it.
// Mutation: in chooseSpeechLanguage do not call startSpeechDownload -> RED.
func TestChoosingPackLanguageInstallsIt(t *testing.T) {
	speechOrigin(t, nil)
	d, log, src := packDaemon(t, true)
	code, got := chooseLanguage(t, d, "tr")
	if code != http.StatusAccepted || got.Language != "tr" || got.Pack == nil {
		t.Fatalf("put = %d %+v", code, got)
	}
	got = settled(t, d)
	pack := got.Pack.ID
	if got.Pack.State != "installed" || got.Recognizer != "tinyasr" || got.English != "parakeet" {
		t.Fatalf("after the download = %+v pack %+v", got, got.Pack)
	}
	if b, err := os.ReadFile(d.Cfg.SpeechPackPath(pack)); err != nil || string(b) != "model pack" {
		t.Fatalf("pack file = %q, %v", b, err)
	}
	if ch := d.Cfg.SavedSpeechChoice(); ch == nil || ch.Pending != nil || ch.Language != "tr" {
		t.Fatalf("saved = %+v", ch)
	}
	if res := transcribeRU(t, d, src); res != "tinyasr" {
		t.Fatalf("answered by %q", res)
	}
	if got := lastModel(t, log, "serve\t"); got != "tinyasr-"+pack+".tzf" {
		t.Fatalf("server model = %q", got)
	}
	// Both: without --vad the engine judges a mixed recording once, without --lid not at all.
	b, err := os.ReadFile(log)
	if err != nil {
		t.Fatal(err)
	}
	var serve string
	for _, line := range strings.Split(string(b), "\n") {
		if strings.HasPrefix(line, "serve\t") && strings.Contains(line, "tinyasr") {
			serve = line
		}
	}
	for _, arg := range []string{"\t--vad\t" + d.Cfg.STTVADModel, "\t--lid\t" + d.Cfg.SpeechLIDPath()} {
		if !strings.Contains(serve, arg) {
			t.Fatalf("the pack server's argv %q lacks %q", serve, arg)
		}
	}
}

// The languages of a recording are told apart only on the server with the voice activity model: without either, a pack
// that identifies them refuses rather than decoding the whole recording in one.
// Mutations: in packOptions drop ServerOnly -> RED; in packReady drop the VAD check -> RED.
func TestPackNeverDecodesWithoutLanguageSplit(t *testing.T) {
	for _, tc := range []struct {
		name   string
		server bool
		vad    bool
	}{{"server off", false, true}, {"no VAD model", true, false}} {
		t.Run(tc.name, func(t *testing.T) {
			d, _, src := packDaemon(t, tc.server)
			installPack(t, d, "tr")
			chooseLanguage(t, d, "tr")
			if !tc.vad {
				if err := os.Remove(d.Cfg.STTVADModel); err != nil {
					t.Fatal(err)
				}
			}
			if res, err := d.Transcribe(t.Context(), TranscribeInput{AudioPath: src}); err == nil {
				t.Fatalf("result = %+v", res)
			}
		})
	}
}

// A file that does not hash to its pin never gets a model's name, and the previous recognizer stays.
// Mutation: in fetchSpeechFile, delete the verifyNotesPack call -> RED.
func TestSpeechPackWrongHashIsRefused(t *testing.T) {
	speechOrigin(t, func(f *speechFile) { f.SHA256 = strings.Repeat("0", 64) })
	d, _, _ := packDaemon(t, true)
	if code, _ := chooseLanguage(t, d, "tr"); code != http.StatusAccepted {
		t.Fatalf("put = %d", code)
	}
	got := settled(t, d)
	if got.Pack.State != "failed" || got.Pack.Code != "checksum" || got.Recognizer != "parakeet" {
		t.Fatalf("after a wrong hash = %+v pack %+v", got, got.Pack)
	}
	for _, p := range []string{d.Cfg.SpeechPackPath(got.Pack.ID), d.Cfg.SpeechPackPath(got.Pack.ID) + ".gz.part"} {
		if _, err := os.Stat(p); !os.IsNotExist(err) {
			t.Fatalf("%s left behind (%v)", filepath.Base(p), err)
		}
	}
}

// A second choice that does not fit leaves the running download alone.
// Mutation: in startSpeechDownload, stop the running download before the disk check -> RED.
func TestDownloadThatDoesNotFitLeavesTheRunningOne(t *testing.T) {
	speechOrigin(t, nil)
	hold := make(chan struct{})
	defer close(hold)
	gigaamOrigin(t, hold, false)
	d, _, _ := noGigaAMDaemon(t)
	if code, _ := chooseLanguage(t, d, "ru"); code != http.StatusAccepted {
		t.Fatalf("put ru = %d", code)
	}
	halfway(t, d)
	withFreeBytes(t, func(string) (int64, error) { return 1, nil })
	if code, _ := chooseLanguage(t, d, "tr"); code < 400 {
		t.Fatalf("put tr with a full disk = %d", code)
	}
	got := speechGet(t, d)
	if got.Language != "ru" || got.Pack == nil || got.Pack.State != "downloading" {
		t.Fatalf("after the refused choice = %+v pack %+v", got, got.Pack)
	}
}

// Another choice stops the download that was running and drops what it had fetched.
// Mutation: in startSpeechDownload, remove stopSpeechDownload(true) -> RED.
func TestAnotherChoiceStopsTheRunningDownload(t *testing.T) {
	speechOrigin(t, nil)
	hold := make(chan struct{})
	defer close(hold)
	gigaamOrigin(t, hold, false)
	d, _, _ := noGigaAMDaemon(t)
	if code, _ := chooseLanguage(t, d, "ru"); code != http.StatusAccepted {
		t.Fatalf("put ru = %d", code)
	}
	halfway(t, d)
	part := d.Cfg.STTGigaAMModel + ".download.part"
	if _, err := os.Stat(part); err != nil {
		t.Fatal(err)
	}
	if code, _ := chooseLanguage(t, d, "tr"); code != http.StatusAccepted {
		t.Fatalf("put tr = %d", code)
	}
	if _, err := os.Stat(part); !os.IsNotExist(err) {
		t.Fatalf("the replaced download left %s (%v)", filepath.Base(part), err)
	}
	if got := settled(t, d); got.Language != "tr" || got.Pack.State != "installed" {
		t.Fatalf("after the second choice = %+v pack %+v", got, got.Pack)
	}
}

// A session create that waits out a restart longer than the server's read deadline still succeeds.
// Mutation: in handleSTTSessionCreate, leave the body for after the wait -> RED (400, cannot read body).
func TestSessionCreateOutlivesTheReadDeadline(t *testing.T) {
	d, _, src := packDaemonTuned(t, true, func(ec *engine.Config) {
		ec.RestartBackoffInitial, ec.RestartBackoffMax = time.Second, 30*time.Second
	})
	installPack(t, d, "tr")
	chooseLanguage(t, d, "tr")
	transcribeRU(t, d, src)
	srv := httptest.NewUnstartedServer(speechMux(d))
	srv.Config.ReadTimeout = 300 * time.Millisecond
	srv.Start()
	defer srv.Close()
	if err := syscall.Kill(d.PackSup.Status().PID, syscall.SIGKILL); err != nil {
		t.Fatal(err)
	}
	testutil.WaitFor(t, 5*time.Second, func() bool { return d.PackSup.Backoff() > 0 }, "the backoff")
	// Larger than the server's read buffer: a small body arrives with the headers and hides the deadline.
	resp, err := http.Post(srv.URL+"/v1/audio/transcriptions/sessions", "application/json", strings.NewReader("{"+strings.Repeat(" ", 4000)+"}"))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	if body, _ := io.ReadAll(resp.Body); resp.StatusCode != http.StatusOK {
		t.Fatalf("create = %d %s", resp.StatusCode, body)
	}
}

// Cancelling restores the choice the download was replacing.
func TestSpeechDownloadCancelRestoresChoice(t *testing.T) {
	speechOrigin(t, func(f *speechFile) { f.Size += 100 }) // the download stays short of its size
	d, _, _ := packDaemon(t, true)
	if code, _ := chooseLanguage(t, d, "de"); code != http.StatusOK {
		t.Fatalf("put de = %d", code)
	}
	if code, _ := chooseLanguage(t, d, "tr"); code != http.StatusAccepted {
		t.Fatalf("put tr = %d", code)
	}
	w := serve(speechMux(d), httptest.NewRequest(http.MethodDelete, "/v1/speech/language/download", nil))
	if w.Code != http.StatusOK {
		t.Fatalf("cancel = %d %s", w.Code, w.Body)
	}
	if ch := d.Cfg.SavedSpeechChoice(); ch == nil || ch.Language != "de" || ch.Pending != nil {
		t.Fatalf("saved after cancel = %+v", ch)
	}
}

func installPack(t *testing.T, d *Daemon, lang string) {
	t.Helper()
	p, _, ok := config.SpeechPackFor(lang)
	if !ok {
		t.Fatal("no pack")
	}
	for _, f := range []string{d.Cfg.SpeechPackPath(p.ID), d.Cfg.SpeechLIDPath()} {
		if err := os.MkdirAll(filepath.Dir(f), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(f, []byte("fake"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

// English speech on a pack without English goes to Parakeet.
// Mutation: in transcribePack, drop the englishOnly redirect -> RED.
func TestEnglishFileOnPackGoesToParakeet(t *testing.T) {
	d, _, src := packDaemon(t, true)
	installPack(t, d, "tr")
	chooseLanguage(t, d, "tr")
	t.Setenv("OXSAY_FAKE_PACK_JSON", `{"engine":"tinyasr","language":"en","text":"junk","segments":[]}`)
	res, err := d.Transcribe(t.Context(), TranscribeInput{AudioPath: src})
	if err != nil || res.Engine != "parakeet" || res.Text != "hello world." {
		t.Fatalf("%+v %v", res, err)
	}
}

// A chosen language whose pack is gone is an error, never Parakeet's transcript of it.
// Mutation: in Transcribe, fall back to transcribeMain when the pack fails -> RED.
func TestMissingPackIsAnError(t *testing.T) {
	d, _, src := packDaemon(t, true)
	installPack(t, d, "tr")
	chooseLanguage(t, d, "tr")
	p, _, _ := config.SpeechPackFor("tr")
	if err := os.Remove(d.Cfg.SpeechPackPath(p.ID)); err != nil {
		t.Fatal(err)
	}
	res, err := d.Transcribe(t.Context(), TranscribeInput{AudioPath: src})
	if err == nil || !strings.Contains(err.Error(), "speech pack") {
		t.Fatalf("result = %+v, err = %v", res, err)
	}
}

var sessionChunkSamples = 799

// packSession dictates chunks on the pack server and returns the finish answer and what /audio showed.
func packSession(t *testing.T, d *Daemon, texts []string, between func()) (status int, finish map[string]any, shown string) {
	t.Helper()
	return packSessionFinishing(t, t.Context(), d, texts, between)
}

// packSessionFinishing is packSession with the context of the finish request.
func packSessionFinishing(t *testing.T, ctx context.Context, d *Daemon, texts []string, between func()) (status int, finish map[string]any, shown string) {
	t.Helper()
	file := filepath.Join(t.TempDir(), "texts.json")
	b, _ := json.Marshal(texts)
	if err := os.WriteFile(file, b, 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("OXSAY_FAKE_STT_SESSION_TEXTS_FILE", file)
	const root = "/v1/audio/transcriptions/sessions"
	w := serve(speechMux(d), jsonReq(http.MethodPost, root, `{}`))
	var created struct{ ID string }
	if err := json.Unmarshal(w.Body.Bytes(), &created); err != nil || created.ID == "" {
		t.Fatalf("create = %d %s", w.Code, w.Body)
	}
	if between != nil {
		between()
	}
	// One small chunk per text: the fake closes one segment for a chunk under 3200 bytes, at [i, i+1] s.
	chunk := make([]byte, 0, 4*sessionChunkSamples)
	for i := 0; i < sessionChunkSamples; i++ {
		chunk = binary.LittleEndian.AppendUint32(chunk, math.Float32bits(0.25))
	}
	for range texts {
		req := httptest.NewRequest(http.MethodPost, root+"/"+created.ID+"/audio", bytes.NewReader(chunk))
		req.Header.Set("Content-Type", "application/octet-stream")
		w = serve(speechMux(d), req)
		if w.Code != http.StatusOK {
			t.Fatalf("audio = %d %s", w.Code, w.Body)
		}
		shown += w.Body.String()
	}
	w = serve(speechMux(d), jsonReq(http.MethodPost, root+"/"+created.ID+"/finish", `{}`).WithContext(ctx))
	_ = json.Unmarshal(w.Body.Bytes(), &finish)
	return w.Code, finish, shown
}

// A dictation: own-language only stays the pack's, English only is Parakeet's, a mixed one keeps both in order, and
// the pack's text for English never shows.
// Mutation: in sttSessionOp, do not call sess.keep on /audio, or do not call d.stitch on finish -> RED.
func TestPackDictation(t *testing.T) {
	for _, tc := range []struct {
		name   string
		texts  []string
		want   string
		engine string
	}{
		{"own", []string{"bir", "iki"}, "bir iki", "tinyasr"},
		{"english", []string{"en|junk", "en|more junk"}, "hello world.", "parakeet"},
		{"mixed", []string{"bir", "en|junk", "en|junk", "iki"}, "bir hello world. iki", "tinyasr"},
		{"english first", []string{"en|junk", "iki"}, "hello world. iki", "tinyasr"},
		{"english with an own-language cough", []string{"en|junk", "", "en|junk"}, "hello world.", "parakeet"},
		{"own with a cough between english", []string{"bir", "en|junk", "", "en|junk"}, "bir hello world.", "tinyasr"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d, _, _ := packDaemon(t, true)
			installPack(t, d, "tr")
			chooseLanguage(t, d, "tr")
			status, finish, shown := packSession(t, d, tc.texts, nil)
			if status != http.StatusOK || finish["text"] != tc.want || finish["engine"] != tc.engine {
				t.Fatalf("finish = %d %v", status, finish)
			}
			if strings.Contains(shown, "junk") {
				t.Fatalf("the pack's text for English was shown: %s", shown)
			}
		})
	}
}

// Switching the language under an open dictation: it finishes on the pack it started with.
// Mutation: in sttSessionOp, take the recognizer from the route instead of the session -> RED.
func TestDictationSurvivesLanguageSwitch(t *testing.T) {
	d, _, _ := packDaemon(t, true)
	installPack(t, d, "tr")
	chooseLanguage(t, d, "tr")
	status, finish, _ := packSession(t, d, []string{"bir", "en|junk"}, func() {
		chooseLanguage(t, d, "ru")
		chooseLanguage(t, d, "en")
	})
	if status != http.StatusOK || finish["text"] != "bir hello world." {
		t.Fatalf("finish = %d %v", status, finish)
	}
	if n := d.sttSessions(); n != 0 {
		t.Fatalf("sessions left = %d", n)
	}
}

// A dictation past the audio bound with speech for Parakeet fails, and the client then uploads the whole recording,
// which is transcribed.
func TestPackDictationPastAudioBound(t *testing.T) {
	old := sessionKeepSamples
	sessionKeepSamples = 1000
	t.Cleanup(func() { sessionKeepSamples = old })
	for _, texts := range [][]string{{"bir", "en|junk"}, {"bir", ""}} {
		d, _, src := packDaemon(t, true)
		// The upload's answer; set before the pack server starts, which inherits it.
		t.Setenv("OXSAY_FAKE_PACK_JSON", `{"engine":"tinyasr","text":"bir","segments":[{"s":0,"e":0.02,"text":"bir","language":"tr"},{"s":0.02,"e":0.05,"text":"","language":"tr"}]}`)
		installPack(t, d, "tr")
		chooseLanguage(t, d, "tr")
		status, finish, _ := packSession(t, d, texts, nil)
		if status != http.StatusBadGateway {
			t.Fatalf("finish = %d %v", status, finish)
		}
		// Mutation: keep the session registered after a failed stitch -> RED.
		if n := d.sttSessions(); n != 0 {
			t.Fatalf("sessions left = %d", n)
		}
		res, err := d.Transcribe(t.Context(), TranscribeInput{AudioPath: src})
		if err != nil || res.Text != "bir hello world." {
			t.Fatalf("upload after the failed session = %+v %v", res, err)
		}
	}
}

// English speech the kept audio does not reach fails the dictation; it is never dropped from the text.
// Mutation: in stitch, drop the empty-audio error -> RED.
func TestPackDictationEnglishWithoutAudio(t *testing.T) {
	sessionChunkSamples = 1
	t.Cleanup(func() { sessionChunkSamples = 799 })
	d, _, _ := packDaemon(t, true)
	installPack(t, d, "tr")
	chooseLanguage(t, d, "tr")
	status, finish, _ := packSession(t, d, []string{"bir", "en|junk"}, nil)
	if status != http.StatusBadGateway {
		t.Fatalf("finish = %d %v", status, finish)
	}
}

// A file whose segments are in two languages: English stretches are Parakeet's, the rest the pack's, in order and in the
// file's time, whichever came first.
// Mutations: in transcribePack drop the englishInFile call; in englishInFile drop the pack's words outside English; cut
// the stretch from 0 instead of its own offset -> each RED.
func TestMixedFileOnPack(t *testing.T) {
	const own, en = `{"s":%s,"e":%s,"text":"bir","language":"tr"}`, `{"s":%s,"e":%s,"text":"junk","language":"en"}`
	for _, tc := range []struct {
		name, first, second, want, words string
		ownAt, enSample                  string
	}{
		{"own first", own, en, "bir hello world.", "bir hello world.", "1.2", "3000"},
		{"english first", en, own, "hello world. bir", "hello world. bir", "3.2", "1000"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d, log, src := packDaemon(t, true)
			installPack(t, d, "tr")
			chooseLanguage(t, d, "tr")
			// Second k of the file holds the sample 1000*(k+1).
			clip := pcm.Clip{Rate: 16000, S: make([]int16, 4*16000)}
			for i := range clip.S {
				clip.S[i] = int16(1000 * (i/16000 + 1))
			}
			if err := os.WriteFile(src, clip.Encode(), 0o644); err != nil {
				t.Fatal(err)
			}
			// The pack's times are those of the posted audio, behind its second of lead-in.
			enAt := "3.3"
			if tc.first == en {
				enAt = "1.3"
			}
			t.Setenv("OXSAY_FAKE_PACK_JSON", `{"engine":"tinyasr","language":null,"text":"x","segments":[`+
				fmt.Sprintf(tc.first, "1", "2")+","+fmt.Sprintf(tc.second, "3", "4")+
				`],"words":[{"w":"bir","s":`+tc.ownAt+`,"e":`+tc.ownAt+`},{"w":"junk","s":`+enAt+`,"e":`+enAt+`}]}`)
			res, err := d.Transcribe(t.Context(), TranscribeInput{AudioPath: src})
			if err != nil || res.Text != tc.want || res.Engine != "tinyasr" || len(res.Segments) != 2 {
				t.Fatalf("%+v %v", res, err)
			}
			for i, seg := range res.Segments {
				if math.Floor(seg.S) != float64(2*i) {
					t.Fatalf("segment %d = %+v", i, seg)
				}
			}
			var words []string
			for _, w := range res.Words {
				words = append(words, w.W)
			}
			if got := strings.Join(words, " "); got != tc.words {
				t.Fatalf("words = %q (%+v)", got, res.Words)
			}
			for _, w := range res.Words { // Parakeet's words, moved to the file's time
				if tc.first == own && w.W != "bir" && w.S < 2 {
					t.Fatalf("word not shifted: %+v", w)
				}
			}
			posted := linesWith(sttLogLines(t, log), "first ")
			if len(posted) == 0 || !strings.HasSuffix(posted[len(posted)-1], " "+tc.enSample) {
				t.Fatalf("Parakeet was not sent the English stretch: %q", posted)
			}
		})
	}
}

// Parakeet hearing nothing where the pack heard speech keeps the pack's own text: a poor line, never a hole. The pack
// can label a word of the user's own language English when it is very short, so this is how such a word survives.
// Mutations: in spliceEnglish drop either of the two empty-answer branches -> RED.
func TestEnglishHeardAsNothingKeepsThePacksText(t *testing.T) {
	const seg = `{"s":%.1f,"e":%.1f,"text":"%s","language":"%s"}`
	for _, tc := range []struct{ name, segs, want string }{
		{"mixed", fmt.Sprintf(seg, 1.0, 2.0, "bir", "tr") + "," + fmt.Sprintf(seg, 2.0, 3.0, "junk", "en"), "bir junk"},
		{"a short own word labelled English", fmt.Sprintf(seg, 1.0, 2.0, "bir", "tr") + "," +
			fmt.Sprintf(seg, 2.5, 2.8, "Tibet.", "en") + "," + fmt.Sprintf(seg, 3.5, 4.5, "iki", "tr"), "bir Tibet. iki"},
		{"all english", fmt.Sprintf(seg, 1.0, 2.0, "junk", "en"), "x"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d, _, src := packDaemon(t, true)
			installPack(t, d, "tr")
			chooseLanguage(t, d, "tr")
			if err := os.WriteFile(src, testutil.SilentWAV(4), 0o644); err != nil {
				t.Fatal(err)
			}
			t.Setenv("OXSAY_FAKE_STT_JSON", `{"engine":"parakeet","language":"en","text":"","segments":[],"words":[]}`)
			t.Setenv("OXSAY_FAKE_PACK_JSON", `{"engine":"tinyasr","text":"x","segments":[`+tc.segs+`],"words":[]}`)
			res, err := d.Transcribe(t.Context(), TranscribeInput{AudioPath: src})
			if err != nil || res.Text != tc.want {
				t.Fatalf("%+v %v", res, err)
			}
		})
	}
}

// A segment with empty text is speech the pack wrote nothing for, whatever its label says: Parakeet gets the stretch,
// and what neither wrote anything for leaves only one log line.
// Mutations: in parakeets require the English label of an empty segment; drop either unheard call; in spliceEnglish
// splice although Parakeet heard nothing -> each RED.
func TestStretchThePackWroteNothingFor(t *testing.T) {
	const own, hollow = `{"s":%d,"e":%d,"text":"%s","language":"tr"}`, `{"s":%d,"e":%d,"text":"","language":"en"}`
	bir, iki := fmt.Sprintf(own, 1, 2, "bir"), fmt.Sprintf(own, 4, 5, "iki")
	mixed := []string{bir, fmt.Sprintf(hollow, 2, 3), fmt.Sprintf(own, 3, 4, ""), iki}
	const heard, nothing = `{"engine":"parakeet","language":"en","text":"hello","segments":[{"s":0,"e":1,"text":"hello"}],"words":[]}`,
		`{"engine":"parakeet","language":"en","text":"","segments":[],"words":[]}`
	for _, tc := range []struct {
		name, parakeet, text, want string
		segs                       []string
		segments                   int
		unheard                    string
	}{
		{"parakeet hears it", heard, "bir iki", "bir hello iki", mixed, 3, ""},
		{"neither hears it", nothing, "bir iki", "bir iki", mixed, 2, "dur_s=2"},
		{"own label, heard", heard, "bir iki", "bir hello iki", []string{bir, fmt.Sprintf(own, 2, 3, ""), iki}, 3, ""},
		{"only such speech, heard", heard, "", "hello", []string{fmt.Sprintf(own, 1, 3, "")}, 1, ""},
		{"only such speech, unheard", nothing, "", "", []string{fmt.Sprintf(hollow, 1, 3)}, 0, "dur_s=2"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d, _, src := packDaemon(t, true)
			installPack(t, d, "tr")
			chooseLanguage(t, d, "tr")
			if err := os.WriteFile(src, testutil.SilentWAV(6), 0o644); err != nil {
				t.Fatal(err)
			}
			var logged bytes.Buffer
			d.log = slog.New(slog.NewTextHandler(&logged, nil))
			t.Setenv("OXSAY_FAKE_STT_JSON", tc.parakeet)
			t.Setenv("OXSAY_FAKE_PACK_JSON", `{"engine":"tinyasr","language":"tr","text":"`+tc.text+`","segments":[`+strings.Join(tc.segs, ",")+`],"words":[]}`)
			res, err := d.Transcribe(t.Context(), TranscribeInput{AudioPath: src})
			if err != nil || res.Text != tc.want || len(res.Segments) != tc.segments {
				t.Fatalf("%+v %v", res, err)
			}
			// Nothing of Parakeet's to add: the pack's answer stands as it was.
			if tc.unheard != "" && tc.segments > 0 && (res.Language == nil || *res.Language != "tr") {
				t.Fatalf("the pack's answer was rebuilt: %+v", res)
			}
			lines := strings.Count(logged.String(), "heard by neither recognizer")
			if tc.unheard == "" && lines != 0 || tc.unheard != "" && (lines != 1 || !strings.Contains(logged.String(), tc.unheard)) {
				t.Fatalf("log = %s", logged.String())
			}
		})
	}
}

// The same in a dictation and in a live caption.
// Mutations: in parakeets require the English label of an empty segment; in take keep the empty segments -> each RED.
func TestDictationAndCaptionWithSpeechThePackWroteNothingFor(t *testing.T) {
	const nothing = `{"engine":"parakeet","language":"en","text":"","segments":[],"words":[]}`
	for _, tc := range []struct{ name, label, parakeet, want, caption string }{
		{"labelled English", "en", "", "bir hello world. iki", "bir hello world."},
		{"labelled the own language", "tr", "", "bir hello world. iki", "bir hello world."},
		{"neither hears it", "tr", nothing, "bir iki", "bir"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d, _, src := packDaemon(t, true)
			installPack(t, d, "tr")
			chooseLanguage(t, d, "tr")
			if tc.parakeet != "" {
				t.Setenv("OXSAY_FAKE_STT_JSON", tc.parakeet)
			}
			// The live caption's answer; set before the pack server starts, which inherits it.
			t.Setenv("OXSAY_FAKE_PACK_JSON", `{"engine":"tinyasr","text":"bir","segments":[{"s":0,"e":0.02,"text":"bir","language":"tr"},{"s":0.02,"e":0.05,"text":"","language":"`+tc.label+`"}]}`)
			hollow := ""
			if tc.label == "en" {
				hollow = "en|"
			}
			status, finish, shown := packSession(t, d, []string{"bir", hollow, "iki"}, nil)
			if text, _ := finish["text"].(string); status != http.StatusOK || strings.Join(strings.Fields(text), " ") != tc.want || strings.Contains(shown, `"text":""`) {
				t.Fatalf("finish = %d %v, shown %s", status, finish, shown)
			}
			wav, err := os.ReadFile(src)
			if err != nil {
				t.Fatal(err)
			}
			if got, err := d.liveDecode(t.Context(), wav); err != nil || got != tc.caption {
				t.Fatalf("caption = %q, %v", got, err)
			}
		})
	}
}

// A live caption with English in it is spliced like any other answer.
// Mutation: in liveDecode, discard the spliced answer (`_ = out`) -> RED.
func TestLiveCaptionSplicesEnglish(t *testing.T) {
	d, _, src := packDaemon(t, true)
	installPack(t, d, "tr")
	chooseLanguage(t, d, "tr")
	t.Setenv("OXSAY_FAKE_PACK_JSON", `{"engine":"tinyasr","text":"x","segments":[{"s":0,"e":0.02,"text":"bir","language":"tr"},{"s":0.02,"e":0.05,"text":"junk","language":"en"}]}`)
	wav, err := os.ReadFile(src)
	if err != nil {
		t.Fatal(err)
	}
	if got, err := d.liveDecode(t.Context(), wav); err != nil || got != "bir hello world." {
		t.Fatalf("caption = %q, %v", got, err)
	}
}

// A pack server that died is waited for, at the backoff a daemon really runs: the request is not lost to it.
// Mutation: in packReady, refuse while the supervisor is backing off -> RED.
func TestADeadPackServerIsWaitedFor(t *testing.T) {
	for _, noticed := range []bool{true, false} {
		t.Run(fmt.Sprintf("death noticed %v", noticed), func(t *testing.T) {
			d, _, src := packDaemonTuned(t, true, func(ec *engine.Config) {
				ec.RestartBackoffInitial, ec.RestartBackoffMax = time.Second, 30*time.Second
			})
			installPack(t, d, "tr")
			chooseLanguage(t, d, "tr")
			transcribeRU(t, d, src)
			if err := syscall.Kill(d.PackSup.Status().PID, syscall.SIGKILL); err != nil {
				t.Fatal(err)
			}
			if noticed {
				testutil.WaitFor(t, 5*time.Second, func() bool { return d.PackSup.Backoff() > 0 }, "the backoff")
			}
			if got := transcribeRU(t, d, src); got != "tinyasr" {
				t.Fatalf("answered by %q", got)
			}
		})
	}
}

// Another language under an open dictation does not take its pack server away.
// Mutation: in packReady, ignore the sessions on the server -> RED.
func TestPackServerIsNotTakenFromALiveDictation(t *testing.T) {
	d, _, _ := packDaemon(t, true)
	installPack(t, d, "tr")
	chooseLanguage(t, d, "tr")
	first, _, _ := config.SpeechPackFor("tr")
	other := ""
	for _, code := range []string{"ar", "hi", "fa", "zh", "ko", "ja", "he", "th"} {
		if p, _, ok := config.SpeechPackFor(code); ok && p.ID != first.ID {
			other = code
			break
		}
	}
	installPack(t, d, other)
	packSession(t, d, []string{"bir"}, func() {
		chooseLanguage(t, d, other)
		if _, release, err := d.packReady(t.Context()); err == nil {
			release()
			t.Fatal("the pack server was restarted under a live dictation")
		} else if !strings.Contains(err.Error(), "still using") {
			t.Fatal(err)
		}
	})
}

// Parakeet failing costs a file only its part: the pack's text of it stays, with one line that says how much audio
// that was and no transcript. Only a file the pack wrote nothing for fails, so the recording is kept.
// Mutations: in spliceEnglish return the error of a run, or of the whole audio; keep no failure although the pack has
// no text; drop the failed call; keep the words only of the segments that are not Parakeet's -> each RED.
func TestFileKeepsThePacksTextWhenParakeetFails(t *testing.T) {
	const seg = `{"s":%d,"e":%d,"text":"%s","language":"%s"}`
	const words = `{"w":"bir","s":0.2,"e":0.4},{"w":"junk","s":1.2,"e":1.4}`
	for _, tc := range []struct {
		name, language, text, segs, want string
		words                            int
		lost                             string
	}{
		{"one stretch", `"tr"`, "bir junk", fmt.Sprintf(seg, 0, 1, "bir", "tr") + "," + fmt.Sprintf(seg, 1, 3, "junk", "en"), "bir junk", 2, "dur_s=2"},
		{"speech without text", `"tr"`, "bir", fmt.Sprintf(seg, 0, 1, "bir", "tr") + "," + fmt.Sprintf(seg, 1, 3, "", "tr"), "bir", 2, "dur_s=2"},
		{"all English", `"en"`, "junk", fmt.Sprintf(seg, 1, 3, "junk", "en"), "junk", 2, "dur_s=2"},
		{"one language for the file", `"en"`, "junk", `{"s":0,"e":3,"text":"junk"}`, "junk", 2, "dur_s=6"},
		{"no text at all", `"tr"`, "", fmt.Sprintf(seg, 1, 3, "", "tr"), "", 0, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d, _, src := packDaemon(t, true)
			d.STTSup = nil // Parakeet runs per call, where the fake can fail it
			installPack(t, d, "tr")
			chooseLanguage(t, d, "tr")
			if err := os.WriteFile(src, testutil.SilentWAV(6), 0o644); err != nil {
				t.Fatal(err)
			}
			var logged bytes.Buffer
			d.log = slog.New(slog.NewTextHandler(&logged, nil))
			duration := ""
			if tc.name == "one language for the file" {
				duration = `"duration_s":6,`
			}
			t.Setenv("OXSAY_FAKE_PACK_JSON", `{"engine":"tinyasr",`+duration+`"language":`+tc.language+`,"text":"`+tc.text+`","segments":[`+tc.segs+`],"words":[`+words+`]}`)
			t.Setenv("OXSAY_FAKE_STT_FAIL_MODEL", "parakeet.bin")
			res, err := d.Transcribe(t.Context(), TranscribeInput{AudioPath: src})
			lines := strings.Count(logged.String(), "keeping the pack's text")
			if tc.want == "" {
				if err == nil || lines != 0 {
					t.Fatalf("a file with no text at all = %+v %v, log %s", res, err, logged.String())
				}
				return
			}
			if err != nil || res.Text != tc.want || len(res.Words) != tc.words {
				t.Fatalf("%+v %v", res, err)
			}
			if lines != 1 || !strings.Contains(logged.String(), tc.lost) || strings.Contains(logged.String(), "junk") {
				t.Fatalf("log = %s", logged.String())
			}
		})
	}
}

// parakeetFails makes Parakeet fail both ways it is asked: its server cannot start, and a per-call run exits.
func parakeetFails(t *testing.T) {
	t.Helper()
	t.Setenv("OXSAY_FAKE_STT_SERVE_EXIT_MODEL", "parakeet.bin")
	t.Setenv("OXSAY_FAKE_STT_FAIL_MODEL", "parakeet.bin")
}

// The same for a dictation: 200 with the pack's text, and an error only when there is none.
// Mutation: in stitch pass spliceEnglish no failed -> RED.
func TestDictationKeepsThePacksTextWhenParakeetFails(t *testing.T) {
	for _, tc := range []struct {
		name   string
		texts  []string
		status int
		want   string
	}{
		{"one stretch", []string{"bir", "en|junk"}, http.StatusOK, "bir junk"},
		{"all English", []string{"en|junk"}, http.StatusOK, "junk"},
		{"no text at all", []string{""}, http.StatusBadGateway, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d, _, _ := packDaemon(t, true)
			installPack(t, d, "tr")
			chooseLanguage(t, d, "tr")
			parakeetFails(t)
			status, finish, _ := packSession(t, d, tc.texts, nil)
			if text, _ := finish["text"].(string); status != tc.status || strings.TrimSpace(text) != tc.want {
				t.Fatalf("finish = %d %v", status, finish)
			}
		})
	}
}

// A Parakeet that does not answer is given the length of the audio and englishBase, then the pack's text stands, and
// the next stretch is not tried.
// Mutations: in boundedEnglish give the call no deadline; try the next stretch after a late one -> each RED.
func TestSlowParakeetIsBounded(t *testing.T) {
	old := englishBase
	englishBase = 500 * time.Millisecond
	t.Cleanup(func() { englishBase = old })
	d, log, src := packDaemon(t, true)
	d.STTSup = nil
	installPack(t, d, "tr")
	chooseLanguage(t, d, "tr")
	if err := os.WriteFile(src, testutil.SilentWAV(6), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("OXSAY_FAKE_PACK_JSON", `{"engine":"tinyasr","language":"tr","text":"bir a iki b","segments":[{"s":0,"e":1,"text":"bir","language":"tr"},{"s":1,"e":1.1,"text":"a","language":"en"},{"s":2,"e":3,"text":"iki","language":"tr"},{"s":3,"e":3.1,"text":"b","language":"en"}]}`)
	t.Setenv("OXSAY_FAKE_STT_DELAY_MS", "8000")
	start := time.Now()
	res, err := d.Transcribe(t.Context(), TranscribeInput{AudioPath: src})
	if err != nil || res.Text != "bir a iki b" {
		t.Fatalf("%+v %v", res, err)
	}
	record, _ := os.ReadFile(log)
	if took, calls := time.Since(start), strings.Count(string(record), "start "); took > 6*time.Second || calls != 1 {
		t.Fatalf("took %s, Parakeet called %d times", took, calls)
	}
}

// holdSlot takes the one recognition slot with another recognition, whose server does not answer until free is called.
func holdSlot(t *testing.T, audio string) (free func()) {
	t.Helper()
	held, release, done := make(chan struct{}), make(chan struct{}), make(chan struct{})
	free = sync.OnceFunc(func() { close(release) })
	go func() {
		defer close(done)
		_, _ = stt.Transcribe(context.Background(), audio, stt.Options{Model: audio, Bin: audio,
			Server: func(context.Context) (string, func(), error) {
				close(held)
				<-release
				return "", nil, errors.New("done")
			}})
	}()
	t.Cleanup(func() { free(); <-done })
	select {
	case <-held:
	case <-time.After(20 * time.Second):
		t.Fatal("the slot was not taken")
	}
	return free
}

// The wait for the recognition slot is the request's, not Parakeet's: a dictation that finds the slot busy for longer
// than Parakeet's bound still gets its English. When the client gives the finish up during that wait, the dictation
// fails, so the app uploads the recording; it is not answered without its English.
// Mutations: in boundedEnglish start the deadline before the slot; in stitch answer after the request's context ended
// -> each RED.
func TestDictationWaitsForTheRecognitionSlot(t *testing.T) {
	old := englishBase
	englishBase = 500 * time.Millisecond
	t.Cleanup(func() { englishBase = old })
	for _, tc := range []struct {
		name         string
		busy, client time.Duration // how long the slot stays busy (0: past the end), and how long the client waits
		status       int
		want         string
	}{
		{"the slot frees after the bound", 2 * time.Second, time.Minute, http.StatusOK, "bir hello world."},
		{"the client gives up first", 0, 3 * time.Second, http.StatusBadGateway, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d, _, src := packDaemon(t, true)
			installPack(t, d, "tr")
			chooseLanguage(t, d, "tr")
			ctx, cancel := context.WithTimeout(t.Context(), tc.client)
			defer cancel()
			status, finish, _ := packSessionFinishing(t, ctx, d, []string{"bir", "en|junk"}, func() {
				free := holdSlot(t, src)
				if tc.busy > 0 {
					time.AfterFunc(tc.busy, free)
				}
			})
			if text, _ := finish["text"].(string); status != tc.status || text != tc.want {
				t.Fatalf("finish = %d %v", status, finish)
			}
		})
	}
}

// The same for a file's English: a request that ends while it waits for the slot is an error, with one stretch or more.
// Mutation: in englishInFile drop the ctx.Err() checks -> RED.
func TestFileGivenUpWhileTheSlotIsBusy(t *testing.T) {
	d, _, src := packDaemon(t, true)
	installPack(t, d, "tr")
	chooseLanguage(t, d, "tr")
	holdSlot(t, src)
	for name, pack := range map[string]*stt.Result{
		"one answer": {Engine: "tinyasr", Text: "junk", Language: new("en"), DurationS: 1},
		"a stretch":  {Engine: "tinyasr", Text: "bir junk", Segments: []stt.Segment{{E: 0.5, Text: "bir", Language: "tr"}, {S: 0.5, E: 1, Text: "junk", Language: "en"}}},
	} {
		ctx, cancel := context.WithTimeout(t.Context(), 200*time.Millisecond)
		res, err := d.englishInFile(ctx, *d.Cfg.Route().Pack, TranscribeInput{AudioPath: src}, pack)
		cancel()
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("%s: %+v %v", name, res, err)
		}
	}
}

// Where the server answers a dictation with its re-decode of the whole recording, that text is the one Parakeet fills
// in, and only where it has no word: a piece that came out empty says nothing against words the re-decode wrote there.
// Mutations: in stitch rebuild from the pieces (drop the redecoded call); in redecoded keep a stretch that has words;
// cut the text after the stretch's words instead of before them; use a
// re-decode without word times; pass the re-decode's fields on to the client -> each RED.
func TestDictationFillsInTheRedecodedText(t *testing.T) {
	// The fake's pieces are 0.049 s each, one per text; the re-decode's words are spread evenly over them.
	words := func(pieces int, text string) string {
		var out []string
		fields := strings.Fields(text)
		step := 0.049 * float64(pieces) / float64(len(fields))
		for i, w := range fields {
			out = append(out, fmt.Sprintf(`{"w":%q,"s":%f,"e":%f}`, w, float64(i)*step, float64(i+1)*step))
		}
		return strings.Join(out, ",")
	}
	at := func(w string, s, e float64) string { return fmt.Sprintf(`{"w":%q,"s":%g,"e":%g}`, w, s, e) }
	apart := at("Bir,", 0.005, 0.04) + "," + at("iki.", 0.105, 0.14)
	type tc struct {
		name           string
		pieces         []string
		redecode, list string
		want           string
	}
	cases := []tc{
		{"a stretch the re-decode has no word in", []string{"bir", "", "iki"}, "Bir, iki.", apart, "Bir, hello world. iki."},
		{"a stretch after the last word", []string{"bir", ""}, "Bir.", at("Bir.", 0.005, 0.04), "Bir. hello world."},
		{"a stretch before the first word", []string{"", "iki"}, "iki.", at("iki.", 0.055, 0.09), "hello world. iki."},
		{"punctuation is no word", []string{"bir", "", "iki"}, "Bir, … iki.", apart + "," + at("…", 0.06, 0.08), "Bir, … hello world. iki."},
		{"without word times", []string{"bir", "", "iki"}, "Bir, iki.", "", "bir hello world. iki"},
	}
	// Dictations of clipped fragments where a piece came out empty and the re-decode had the whole of it right.
	for i, d := range []struct {
		pieces   []string
		redecode string
	}{
		{[]string{"Bulvarının öteki tarafında durdurmuş ve polis çeviriyor.", ""},
			"Bulvarının öteki tarafında durdurmuş ve polis televizyonlarının ortası araması muhtemelen yerel bir şirket."},
		{[]string{"Trafiği durdurup onu iki kez geriye dönmesini emretmesinin", "", "Arabasının kontrolünü kaybetti ve starttan çok kısa bir sürede"},
			"Trafiği durdurup onu iki kez geriye dönmesini emretmesinin yer departmanlarına mümkün olan tüm kaynaklar etkin bir biçimde kullanıldığında arabasının kontrolünü kaybetti ve starttan çok kısa bir sürede"},
		{[]string{"Bunun neticesinde iki balık cinsinin soyut kendi ve aynısı.", ""},
			"Bunun neticesinde iki balık cinsinin soyu tükendi ve aynı kalite ve detaya sahiptir ki platilistler arasında çok az sayıdaki ünlü kişi."},
	} {
		cases = append(cases, tc{fmt.Sprintf("dictation %d", i+1), d.pieces, d.redecode, words(len(d.pieces), d.redecode), d.redecode})
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			d, _, _ := packDaemon(t, true)
			installPack(t, d, "tr")
			chooseLanguage(t, d, "tr")
			t.Setenv("OXSAY_FAKE_STT_FINISH_JSON", fmt.Sprintf(`{"text":%q,"language":"tr","redecoded":true,"redecoded_words":[%s]}`, c.redecode, c.list))
			status, finish, _ := packSession(t, d, c.pieces, nil)
			if text, _ := finish["text"].(string); status != http.StatusOK || text != c.want {
				t.Fatalf("finish = %d %q, want %q", status, text, c.want)
			}
			if finish["redecoded_words"] != nil {
				t.Fatalf("the client got the re-decode's fields: %v", finish)
			}
		})
	}
	// A re-decode of a dictation with English the pack cannot recognize is not the base: its text for that is worthless.
	t.Run("a piece in English", func(t *testing.T) {
		d, _, _ := packDaemon(t, true)
		installPack(t, d, "tr")
		chooseLanguage(t, d, "tr")
		t.Setenv("OXSAY_FAKE_STT_FINISH_JSON", `{"text":"bir junk","redecoded":true,"redecoded_words":[`+at("bir", 0.005, 0.04)+","+at("junk", 0.055, 0.09)+`]}`)
		status, finish, _ := packSession(t, d, []string{"bir", "en|junk"}, nil)
		if status != http.StatusOK || finish["text"] != "bir hello world." {
			t.Fatalf("finish = %d %v", status, finish)
		}
	})
	// Parakeet failing leaves the re-decode as it is.
	t.Run("Parakeet fails", func(t *testing.T) {
		d, _, _ := packDaemon(t, true)
		installPack(t, d, "tr")
		chooseLanguage(t, d, "tr")
		parakeetFails(t)
		t.Setenv("OXSAY_FAKE_STT_FINISH_JSON", `{"text":"Bir, iki.","redecoded":true,"redecoded_words":[`+apart+`]}`)
		status, finish, _ := packSession(t, d, []string{"bir", "", "iki"}, nil)
		if status != http.StatusOK || finish["text"] != "Bir, iki." {
			t.Fatalf("finish = %d %v", status, finish)
		}
	})
}

// gigaamOrigin serves a fake GigaAM download as the pin. The first request stops half way until hold is closed, so a
// test can look at a running download; wrong breaks the pinned hash. requests lists each request's Range header.
func gigaamOrigin(t *testing.T, hold chan struct{}, wrong bool) (requests func() []string) {
	t.Helper()
	body := []byte(strings.Repeat("gigaam weights ", 1000))
	var mu sync.Mutex
	var seen []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		seen = append(seen, r.Header.Get("Range"))
		first := len(seen) == 1
		mu.Unlock()
		if first && hold != nil {
			w.Header().Set("Content-Length", strconv.Itoa(len(body)))
			_, _ = w.Write(body[:len(body)/2])
			w.(http.Flusher).Flush()
			select {
			case <-hold:
			case <-r.Context().Done():
				return
			}
			_, _ = w.Write(body[len(body)/2:])
			return
		}
		http.ServeContent(w, r, "", time.Time{}, bytes.NewReader(body))
	}))
	t.Cleanup(srv.Close)
	sum := sha256.Sum256(body)
	pin := scripts.Pin{URL: srv.URL + "/g.gguf", SHA256: hex.EncodeToString(sum[:]), Size: int64(len(body))}
	if wrong {
		pin.SHA256 = strings.Repeat("0", 64)
	}
	old := gigaamPin
	gigaamPin = func() (scripts.Pin, error) { return pin, nil }
	t.Cleanup(func() { gigaamPin = old })
	return func() []string {
		mu.Lock()
		defer mu.Unlock()
		return slices.Clone(seen)
	}
}

// noGigaAMDaemon is packDaemon with the GigaAM engine and no GigaAM model.
func noGigaAMDaemon(t *testing.T) (d *Daemon, log, src string) {
	t.Helper()
	d, log, src = packDaemon(t, true)
	d.Cfg.STTGigaAMBin = os.Args[0]
	d.Cfg.STTGigaAMModel = filepath.Join(d.Cfg.Home, "models", config.STTGigaAMModelFile)
	return d, log, src
}

// halfway waits until the download's first half is on disk.
func halfway(t *testing.T, d *Daemon) speechLanguageGet {
	t.Helper()
	for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(5 * time.Millisecond) {
		got := speechGet(t, d)
		if got.Pack != nil && got.Pack.State == "downloading" && got.Pack.DoneBytes > 0 {
			return got
		}
		if time.Now().After(deadline) {
			t.Fatalf("no progress: %+v", got.Pack)
		}
	}
}

func ruRow(got speechLanguageGet) speechLanguage {
	for _, l := range got.Languages {
		if l.Code == "ru" {
			return l
		}
	}
	return speechLanguage{}
}

// Choosing Russian downloads GigaAM; Parakeet answers until it is there.
// Mutations: SpeechAssetFor answers "nothing" for ru -> RED; drop the Raw branch of fetchSpeechFile -> RED.
func TestChoosingRussianFetchesGigaAM(t *testing.T) {
	hold := make(chan struct{})
	gigaamOrigin(t, hold, false)
	d, log, src := noGigaAMDaemon(t)
	code, _ := chooseLanguage(t, d, "ru")
	if code != http.StatusAccepted {
		t.Fatalf("put ru = %d", code)
	}
	got := halfway(t, d)
	row := ruRow(got)
	if got.Pack.ID != "gigaam" || got.Pack.TotalBytes != 15000 || got.Recognizer != "parakeet" || got.English != "parakeet" ||
		row.DownloadBytes != 15000 || row.Installed || row.Pack != "gigaam" {
		t.Fatalf("while downloading = %+v pack %+v row %+v", got, got.Pack, row)
	}
	// The fake server reports no recognizer of its own: the model it was started with says which one answers.
	transcribeRU(t, d, src)
	if m := lastModel(t, log, "serve\t"); m != "parakeet.bin" {
		t.Fatalf("server model while downloading = %q", m)
	}
	if e := d.gigaamModelEntry(); !e.Installing || e.Installed {
		t.Fatalf("models row while downloading = %+v", e)
	}
	close(hold)
	got = settled(t, d)
	row = ruRow(got)
	if got.Pack.State != "installed" || got.Recognizer != "gigaam" || !row.Installed || row.DownloadBytes != 0 {
		t.Fatalf("after = %+v pack %+v row %+v", got, got.Pack, row)
	}
	if ch := d.Cfg.SavedSpeechChoice(); ch == nil || ch.Pending != nil || ch.Language != "ru" {
		t.Fatalf("saved = %+v", ch)
	}
	transcribeRU(t, d, src)
	if m := lastModel(t, log, "serve\t"); m != config.STTGigaAMModelFile {
		t.Fatalf("server model = %q", m)
	}
}

// A preferred-languages Russian downloads nothing by itself.
func TestSystemRussianDownloadsNothing(t *testing.T) {
	requests := gigaamOrigin(t, nil, false)
	d, _, src := noGigaAMDaemon(t)
	d.Cfg.STTLanguages = []string{"ru"}
	d.ResumeSpeechDownload()
	got := speechGet(t, d)
	if got.Source != "system" || got.Pack == nil || got.Pack.State != "missing" || got.Pack.TotalBytes != 15000 ||
		got.Recognizer != "parakeet" {
		t.Fatalf("get = %+v pack %+v", got, got.Pack)
	}
	transcribeRU(t, d, src)
	if n := requests(); len(n) != 0 {
		t.Fatalf("requests = %q", n)
	}
}

// A GigaAM model at the user's own path is never downloaded over.
// Mutation: in SpeechAssetFor drop the STTGigaAMModelOwn check -> RED.
func TestOwnGigaAMModelIsNotDownloaded(t *testing.T) {
	requests := gigaamOrigin(t, nil, false)
	d, _, _ := noGigaAMDaemon(t)
	d.Cfg.STTGigaAMModel, d.Cfg.STTGigaAMModelOwn = filepath.Join(d.Cfg.Home, "my.gguf"), true
	code, got := chooseLanguage(t, d, "ru")
	if code != http.StatusOK || got.Pack != nil || got.Recognizer != "parakeet" || ruRow(got).DownloadBytes != 0 {
		t.Fatalf("put ru = %d %+v", code, got)
	}
	if _, err := os.Stat(d.Cfg.STTGigaAMModel); !os.IsNotExist(err) || len(requests()) != 0 {
		t.Fatalf("downloaded: %v %q", err, requests())
	}
}

// Cancel restores the previous choice and leaves no file.
func TestCancelGigaAMRestoresChoice(t *testing.T) {
	gigaamOrigin(t, make(chan struct{}), false)
	d, _, _ := noGigaAMDaemon(t)
	chooseLanguage(t, d, "de")
	if code, _ := chooseLanguage(t, d, "ru"); code != http.StatusAccepted {
		t.Fatalf("put ru = %d", code)
	}
	halfway(t, d)
	w := serve(speechMux(d), httptest.NewRequest(http.MethodDelete, "/v1/speech/language/download", nil))
	if w.Code != http.StatusOK {
		t.Fatalf("cancel = %d %s", w.Code, w.Body)
	}
	if ch := d.Cfg.SavedSpeechChoice(); ch == nil || ch.Language != "de" || ch.Pending != nil {
		t.Fatalf("saved = %+v", ch)
	}
	for _, p := range []string{d.Cfg.STTGigaAMModel, d.Cfg.STTGigaAMModel + ".download.part"} {
		if _, err := os.Stat(p); !os.IsNotExist(err) {
			t.Fatalf("%s left (%v)", filepath.Base(p), err)
		}
	}
}

// A wrong hash is never installed, and the error names the speech model.
// Mutations: in fetchSpeechFile delete the verifyPinned call -> RED; pass "the engine pack" -> RED.
func TestGigaAMWrongHashIsRefused(t *testing.T) {
	gigaamOrigin(t, nil, true)
	d, _, _ := noGigaAMDaemon(t)
	chooseLanguage(t, d, "ru")
	got := settled(t, d)
	if got.Pack.State != "failed" || got.Pack.Code != "checksum" || !strings.Contains(got.Pack.Error, "the speech model") {
		t.Fatalf("pack = %+v", got.Pack)
	}
	if _, err := os.Stat(d.Cfg.STTGigaAMModel); !os.IsNotExist(err) {
		t.Fatalf("installed (%v)", err)
	}
}

// A restarted daemon continues the partial download where it stopped.
// Mutation: in ResumeSpeechDownload return when SpeechPackFor knows no pack -> RED.
func TestGigaAMDownloadResumes(t *testing.T) {
	requests := gigaamOrigin(t, nil, false)
	d, _, _ := noGigaAMDaemon(t)
	d.speech.mu.Lock()
	err := d.writeSpeechChoice(&config.SpeechChoice{Language: "ru", Pending: &config.SpeechPending{Effective: "en"}})
	d.speech.mu.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(d.Cfg.ModelsDir(), 0o755); err != nil {
		t.Fatal(err)
	}
	part := []byte(strings.Repeat("gigaam weights ", 1000))[:4000]
	if err := os.WriteFile(d.Cfg.STTGigaAMModel+".download.part", part, 0o644); err != nil {
		t.Fatal(err)
	}
	d.ResumeSpeechDownload()
	if got := settled(t, d); got.Pack.State != "installed" {
		t.Fatalf("pack = %+v", got.Pack)
	}
	if n := requests(); len(n) != 1 || n[0] != "bytes=4000-" {
		t.Fatalf("requests = %q", n)
	}
}

// A meeting recorded with a language pack selected may be in any script.
// Mutation: drop PackSelected from the runner in initMeetings -> RED.
func TestMeetingRunnerKnowsAboutThePack(t *testing.T) {
	d, _, _ := packDaemon(t, true)
	installPack(t, d, "tr")
	if d.Meet.PackSelected == nil || d.Meet.PackSelected() {
		t.Fatal("no pack is selected yet")
	}
	chooseLanguage(t, d, "tr")
	if !d.Meet.PackSelected() {
		t.Fatal("the runner does not see the selected pack")
	}
}

// A pack that recognizes English keeps its own English; what it wrote nothing for still goes to Parakeet.
// Mutations: in englishInFile return before the splice for such a pack; in stitches leave such a pack out; in take hide
// its English; in liveDecode splice only for a pack without English -> each RED.
func TestPackWithEnglishSpeechItWroteNothingFor(t *testing.T) {
	d, _, src := packDaemon(t, true)
	installPack(t, d, "fa")
	chooseLanguage(t, d, "fa")
	if err := os.WriteFile(src, testutil.SilentWAV(6), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("OXSAY_FAKE_PACK_JSON", `{"engine":"tinyasr","text":"yek hi","segments":[{"s":0,"e":1,"text":"yek","language":"fa"},{"s":1,"e":2,"text":"hi","language":"en"},{"s":2,"e":3,"text":"","language":"fa"}],"words":[]}`)
	// The dictation first: it names the fake server's session texts before the server starts.
	status, finish, shown := packSession(t, d, []string{"yek", "en|hi", ""}, nil)
	if status != http.StatusOK || finish["text"] != "yek hi hello world." || !strings.Contains(shown, `"hi"`) {
		t.Fatalf("finish = %d %v, shown %s", status, finish, shown)
	}
	res, err := d.Transcribe(t.Context(), TranscribeInput{AudioPath: src})
	if err != nil || res.Engine != config.RecognizerTinyASR || res.Text != "yek hi hello world." {
		t.Fatalf("file = %+v %v", res, err)
	}
	wav, err := os.ReadFile(src)
	if err != nil {
		t.Fatal(err)
	}
	if got, err := d.liveDecode(t.Context(), wav); err != nil || got != "yek hi hello world." {
		t.Fatalf("caption = %q, %v", got, err)
	}
}
