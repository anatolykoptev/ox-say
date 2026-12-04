package daemon

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/anatolykoptev/ox-say/internal/vproject"
)

func produceMux(t *testing.T, f *fakePorts) (*Daemon, *http.ServeMux) {
	t.Helper()
	d := newTestDaemon(t, t.TempDir(), nil)
	d.prod = newProducer(f)
	d.StartProducer()
	t.Cleanup(d.StopProducer)
	mux := http.NewServeMux()
	d.Routes(mux)
	return d, mux
}

func do(mux *http.ServeMux, method, path, body string) *httptest.ResponseRecorder {
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(method, path, strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	mux.ServeHTTP(rec, req)
	return rec
}

// Creation-time validation, status codes, and no internal paths in 4xx.
func TestProduceHTTPValidation(t *testing.T) {
	t.Parallel()
	f := newFakePorts(t)
	_, mux := produceMux(t, f)
	out := filepath.Join(t.TempDir(), "v.wav")
	_ = os.WriteFile(strings.TrimSuffix(out, ".wav")+".srt", []byte("x"), 0o644)
	cases := []struct {
		name, body string
		setup      func()
		want       int
	}{
		{"unknown field", `{"script":"Привет.","cfg_value":3}`, nil, http.StatusBadRequest},
		{"empty script", `{"script":""}`, nil, http.StatusBadRequest},
		{"unknown directive", `{"script":"Текст [music]."}`, nil, http.StatusBadRequest},
		{"too long", `{"script":"` + strings.Repeat("я", maxProduceChars+1) + `"}`, nil, http.StatusBadRequest},
		{"bad out ext", `{"script":"Привет.","out_path":"/tmp/x.mp3"}`, nil, http.StatusBadRequest},
		{"sibling exists", `{"script":"Привет.","out_path":"` + out + `"}`, nil, http.StatusBadRequest},
		{"bad preset", `{"script":"Привет.","preset":"podcast"}`, nil, http.StatusBadRequest},
		{"takes range", `{"script":"Привет.","takes":4}`, nil, http.StatusBadRequest},
		{"voice too long", `{"script":"Привет."}`, func() { f.voiceErr = &requestError{"this voice's recording is 40 seconds long"} }, http.StatusBadRequest},
		{"unavailable", `{"script":"Привет."}`, func() { f.voiceErr = nil; f.unavailable = "Apple Silicon only" }, http.StatusUnprocessableEntity},
	}
	for _, c := range cases {
		if c.setup != nil {
			c.setup()
		}
		rec := do(mux, http.MethodPost, "/v1/produce", c.body)
		if rec.Code != c.want {
			t.Errorf("%s: %d %s", c.name, rec.Code, rec.Body)
		}
		if strings.Contains(rec.Body.String(), f.home) {
			t.Errorf("%s: internal path in the body: %s", c.name, rec.Body)
		}
	}
}

// An internal error that carries an absolute path is answered in plain words
// (#154.5); the detail stays in the log.
// Mutation: produce_http.go writeProduceErr, answer err.Error() -> RED.
func TestProduceHTTPErrorsHideInternalPaths(t *testing.T) {
	t.Parallel()
	f := newFakePorts(t)
	f.voiceErr = fmt.Errorf("open %s/voices/nar.wav: boom", f.home)
	_, mux := produceMux(t, f)
	rec := do(mux, http.MethodPost, "/v1/produce", `{"script":"Привет."}`)
	if rec.Code != http.StatusInternalServerError || strings.Contains(rec.Body.String(), f.home) {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
}

// Every {id} route validates the id before touching the disk.
// Mutation: drop the ValidID check in the GET handler path (producer.manifest) -> RED.
func TestProduceHTTPIDs(t *testing.T) {
	t.Parallel()
	_, mux := produceMux(t, newFakePorts(t))
	for _, r := range []struct{ method, path, body string }{
		{http.MethodGet, "/v1/produce/..%2F..%2Fetc", ""},
		{http.MethodGet, "/v1/produce/20261015-120000-zzzzzz/chunks/0", ""},
		{http.MethodPost, "/v1/produce/x/resume", `{}`},
		{http.MethodPost, "/v1/produce/x/cancel", `{}`},
		{http.MethodPost, "/v1/produce/x/chunks/0", `{"action":"pick","take":"aa"}`},
		{http.MethodDelete, "/v1/produce/x", ""},
	} {
		if rec := do(mux, r.method, r.path, r.body); rec.Code != http.StatusNotFound {
			t.Errorf("%s %s: %d", r.method, r.path, rec.Code)
		}
	}
}

// A produce that can name no voice answers 400 with the stable code the app keys on
// (no_saved_voice, StudioClient.refusal), not only a sentence to match.
// Mutation: produce_http.go writeProduceErr, drop the noSavedVoiceError case -> a plain
// {"message","type"} body -> RED; produce_ops.go create, &requestError back -> RED.
func TestProduceNoSavedVoiceCarriesACode(t *testing.T) {
	t.Parallel()
	f := newFakePorts(t)
	f.defaultVoice = ""
	_, mux := produceMux(t, f)
	rec := do(mux, http.MethodPost, "/v1/produce", `{"script":"Привет."}`)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	var body struct {
		Error struct {
			Message string `json:"message"`
			Code    string `json:"code"`
		} `json:"error"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil || body.Error.Code != noSavedVoiceCode {
		t.Fatalf("no %q code in the answer: %s", noSavedVoiceCode, rec.Body)
	}
	if !strings.HasPrefix(body.Error.Message, "produce needs a saved voice") {
		t.Fatalf("the sentence is still the caller's: %s", rec.Body)
	}
}

// Busy: 409 with the running id. DELETE keeps outputs unless asked.
func TestProduceHTTPBusyAndDelete(t *testing.T) {
	t.Parallel()
	f := newFakePorts(t)
	f.block, f.started = make(chan struct{}), make(chan struct{}, 8)
	_, mux := produceMux(t, f)
	out := filepath.Join(t.TempDir(), "v.wav")
	rec := do(mux, http.MethodPost, "/v1/produce", `{"script":"Привет.","out_path":"`+out+`"}`)
	if rec.Code != http.StatusAccepted {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	var s vproject.Summary
	_ = json.Unmarshal(rec.Body.Bytes(), &s)
	<-f.started
	rec = do(mux, http.MethodPost, "/v1/produce", `{"script":"Ещё."}`)
	if rec.Code != http.StatusConflict || !strings.Contains(rec.Body.String(), s.ID) {
		t.Fatalf("busy: %d %s", rec.Code, rec.Body)
	}
	if rec := do(mux, http.MethodDelete, "/v1/produce/"+s.ID, ""); rec.Code != http.StatusConflict {
		t.Fatalf("delete while running: %d", rec.Code)
	}
	close(f.block)
	for i := 0; i < 500; i++ {
		if r := do(mux, http.MethodGet, "/v1/produce/"+s.ID, ""); strings.Contains(r.Body.String(), `"status":"done"`) {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	time.Sleep(50 * time.Millisecond) // the job releases the producer just after it saves "done"
	if rec := do(mux, http.MethodDelete, "/v1/produce/"+s.ID, ""); rec.Code != http.StatusOK {
		t.Fatalf("delete: %d %s", rec.Code, rec.Body)
	}
	if _, err := os.Stat(out); err != nil {
		t.Fatal("delete removed the published WAV without delete_outputs")
	}
	if _, err := os.Stat(filepath.Join(f.home, produceDir, s.ID)); !os.IsNotExist(err) {
		t.Fatal("project dir still there")
	}
}

// Over HTTP an explicit inference_timesteps of 0 is a refusal (the range is
// 1..50), never the default; a malformed or out-of-range value is a 400 that
// names the field, and it wins over an unavailable engine or a voice error
// because the request itself is wrong.
// Mutation: produce_http.go handleProduceCreate, `explicitTimesteps(in.InferenceTimesteps)` -> `0` (field dropped) -> RED.
// Mutation: produce_http.go explicitTimesteps, drop the `*p < 1` bound (0 passes as default) -> RED on "steps zero".
func TestProduceHTTPLoudnessAndStepsOverrides(t *testing.T) {
	t.Parallel()
	f := newFakePorts(t)
	d, mux := produceMux(t, f)
	bad := []struct{ name, body, want string }{
		{"steps zero", `{"script":"Привет.","inference_timesteps":0}`, "inference_timesteps"},
		{"steps negative", `{"script":"Привет.","inference_timesteps":-1}`, "inference_timesteps"},
		{"steps too many", `{"script":"Привет.","inference_timesteps":51}`, "inference_timesteps"},
		{"steps fraction", `{"script":"Привет.","inference_timesteps":2.5}`, "inference_timesteps"},
		{"lufs too loud", `{"script":"Привет.","loudness_lufs":-3}`, "loudness_lufs"},
		{"lufs string", `{"script":"Привет.","loudness_lufs":"loud"}`, ""},
	}
	check := func(label string) {
		t.Helper()
		for _, c := range bad {
			rec := do(mux, http.MethodPost, "/v1/produce", c.body)
			if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), c.want) {
				t.Errorf("%s / %s: %d %s", label, c.name, rec.Code, rec.Body)
			}
		}
	}
	check("plain")
	f.unavailable = "Apple Silicon only"
	check("engine unavailable")
	f.unavailable = ""
	f.voiceErr = &requestError{"this voice's recording is 40 seconds long"}
	check("voice error")
	f.voiceErr = nil

	rec := do(mux, http.MethodPost, "/v1/produce", `{"script":"Привет.","loudness_lufs":-18,"inference_timesteps":8}`)
	if rec.Code != http.StatusAccepted {
		t.Fatalf("valid overrides: %d %s", rec.Code, rec.Body)
	}
	var s vproject.Summary
	if err := json.Unmarshal(rec.Body.Bytes(), &s); err != nil {
		t.Fatal(err)
	}
	waitTerminal(t, d.prod, s.ID)
	m, err := d.prod.manifest(s.ID)
	if err != nil || m.Settings.LUFS != -18 || m.Settings.Steps != 8 {
		t.Fatalf("settings %+v err %v", m.Settings, err)
	}
	for _, r := range f.renders {
		if r.Steps != 8 {
			t.Errorf("rendered with steps %d, want 8", r.Steps)
		}
	}
}

// The produce routes read integer knobs the way /v1/audio/speech does: any
// mathematically whole JSON number — 8, 8.0, 1e3 — is the integer; a fraction,
// a word or an out-of-range value is a plain 400 naming the field, never a
// Go struct name.
// Mutation: produce_http.go wholeField, `!r.IsInt()` -> `false` -> RED on the
// fraction rows, including the one-plus-epsilon ones a float64 cannot see.
func TestProduceHTTPWholeJSONNumbers(t *testing.T) {
	t.Parallel()
	f := newFakePorts(t)
	d, mux := produceMux(t, f)
	var lastID string
	for _, c := range []struct{ name, body string }{
		{"steps decimal", `{"script":"Привет.","inference_timesteps":8.0}`},
		{"steps exponent", `{"script":"Привет.","inference_timesteps":1e1}`},
		{"takes decimal", `{"script":"Привет.","takes":2.0}`},
		{"seed decimal", `{"script":"Привет.","seed":77.0}`},
		{"seed exponent", `{"script":"Привет.","seed":7e2}`},
	} {
		rec := do(mux, http.MethodPost, "/v1/produce", c.body)
		if rec.Code != http.StatusAccepted {
			t.Errorf("%s: %d %s", c.name, rec.Code, rec.Body)
			continue
		}
		var s vproject.Summary
		if err := json.Unmarshal(rec.Body.Bytes(), &s); err != nil {
			t.Fatal(err)
		}
		lastID = s.ID
		waitTerminal(t, d.prod, s.ID)
	}
	if lastID != "" {
		if m, err := d.prod.manifest(lastID); err != nil || m.Settings.Steps != 10 {
			t.Errorf("1e1 steps stored %+v, want 10 (%v)", m.Settings, err)
		}
	}
	for _, c := range []struct{ name, body, want string }{
		{"steps fraction", `{"script":"Привет.","inference_timesteps":2.5}`, "inference_timesteps"},
		{"steps word", `{"script":"Привет.","inference_timesteps":"eight"}`, "inference_timesteps"},
		{"takes fraction", `{"script":"Привет.","takes":2.5}`, "takes"},
		{"takes word", `{"script":"Привет.","takes":"two"}`, "takes"},
		{"takes decimal out of range", `{"script":"Привет.","takes":9.0}`, "takes"},
		{"seed fraction", `{"script":"Привет.","seed":1.5}`, "seed"},
		{"seed word", `{"script":"Привет.","seed":"lucky"}`, "seed"},
		// Nearer to 1 than a float64 can tell: Float64() rounds these to a whole 1.
		{"takes one-plus-epsilon", `{"script":"Привет.","takes":1.0000000000000001}`, "takes"},
		{"seed one-plus-epsilon", `{"script":"Привет.","seed":1.0000000000000001}`, "seed"},
		{"steps one-plus-epsilon", `{"script":"Привет.","inference_timesteps":8.0000000000000001}`, "inference_timesteps"},
		{"seed long fraction exponent", `{"script":"Привет.","seed":1.00000000000000000000001e1}`, "seed"},
		{"steps huge exponent", `{"script":"Привет.","inference_timesteps":1e999999999}`, "inference_timesteps"},
		{"steps range via decimal", `{"script":"Привет.","inference_timesteps":51.0}`, "inference_timesteps"},
	} {
		rec := do(mux, http.MethodPost, "/v1/produce", c.body)
		body := rec.Body.String()
		if rec.Code != http.StatusBadRequest || !strings.Contains(body, c.want) ||
			strings.Contains(body, "unmarshal") || strings.Contains(body, "Go struct") {
			t.Errorf("%s: %d %s", c.name, rec.Code, body)
		}
	}
	// The same integer rule holds on the chunk route: a whole decimal counts.
	id := createDone(t, mux, `{"script":"Раз. Два.\n\nТри.\n\nЧетыре.","voice":"nar","out_path":"`+filepath.Join(t.TempDir(), "v.wav")+`"}`)
	rec := do(mux, http.MethodPost, "/v1/produce/"+id+"/chunks/0", `{"action":"regenerate","takes":1.0}`)
	if rec.Code != http.StatusAccepted {
		t.Fatalf("chunk takes 1.0: %d %s", rec.Code, rec.Body)
	}
	waitDoneHTTP(t, mux, id)
}
