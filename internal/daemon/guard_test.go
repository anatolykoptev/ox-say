package daemon

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/anatolykoptev/go-mcpserver"
	"github.com/anatolykoptev/ox-say/internal/stt"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// The handler under test is the one `ox-say serve` runs: mcpserver.Build over
// d.ServerConfig, so dropping Guard from ServerConfig turns these red.
func servedHandler(t *testing.T) http.Handler {
	t.Helper()
	d := newTestDaemon(t, t.TempDir(), nil)
	cfg := d.ServerConfig("test")
	h, err := mcpserver.Build(mcpserver.NewServer(&mcp.Implementation{Name: "ox-say", Version: "test"}, cfg), cfg)
	if err != nil {
		t.Fatal(err)
	}
	return h
}

// The transcribe tool's MCP timeout must outlast the longest legal
// transcription: the duration-scaled budget on a max-length clip on the
// slowest engine, twice (a queued call can sit behind one in-flight
// run), plus slack. A flat 2×STTTimeout would cut a >3 h whisper clip
// before its own deadline fired.
// Mutation: revert the entry to 2*d.Cfg.STTTimeout + 2*time.Minute in
// ServerConfig -> RED.
func TestTranscribeToolTimeoutScales(t *testing.T) {
	t.Parallel()
	d := newTestDaemon(t, t.TempDir(), nil)
	// not the defaults, so a hardcoded entry cannot pass
	d.Cfg.STTTimeout = 30 * time.Second
	d.Cfg.STTMaxAudio = time.Hour
	got := d.ServerConfig("test").ToolTimeouts["transcribe"]
	want := 2*stt.WorstTimeout(d.Cfg.STTMaxAudio, d.Cfg.STTTimeout) + 2*time.Minute
	if got != want {
		t.Fatalf("transcribe tool timeout = %s, want %s", got, want)
	}
}

// A call can outlast any write deadline: the app's voice add waits up to 120 s for the daemon to normalise (and
// maybe transcribe) a clip, a transcription runs for hours. go-mcpserver turns an unset WriteTimeout into a disabled
// one (0) and builds its http.Server from it, so a value set here would cut those answers off mid-flight with the
// client seeing a dropped connection. The go-mcpserver version in go.mod has no per-route deadline either.
// Mutation: add `WriteTimeout: 30 * time.Second` to ServerConfig -> RED.
func TestServerSetsNoWriteDeadline(t *testing.T) {
	t.Parallel()
	d := newTestDaemon(t, t.TempDir(), nil)
	if got := d.ServerConfig("test").WriteTimeout; got != 0 {
		t.Fatalf("WriteTimeout = %s: the server would cut off any answer slower than that (voice add allows 120 s, transcribe hours)", got)
	}
}

// A transcription can run for hours (#16); progress notifications every
// 30 s keep its event stream from looking idle. They route only in SSE mode,
// so JSONResponse must stay off.
// Mutation: drop ToolKeepaliveInterval from ServerConfig, or set
// JSONResponse: true -> RED.
func TestLongToolCallsKeepTheStreamWarm(t *testing.T) {
	t.Parallel()
	d := newTestDaemon(t, t.TempDir(), nil)
	cfg := d.ServerConfig("test")
	if cfg.ToolKeepaliveInterval <= 0 {
		t.Fatal("no keepalive: a multi-hour transcribe call streams nothing until it ends")
	}
	if cfg.JSONResponse {
		t.Fatal("JSONResponse mode has no per-request stream: the keepalive would be a no-op")
	}
}

func TestGuard(t *testing.T) {
	t.Parallel()
	h := servedHandler(t)
	voiceBody := `{"name":"ben","audio_path":"/tmp/x.wav"}`
	// A well-formed multipart body (fields only, no file): reaching the
	// handler answers 400 "file is required"; being stopped by the guard
	// answers 415.
	mpBody := "--xx\r\nContent-Disposition: form-data; name=\"model\"\r\n\r\nparakeet\r\n--xx--\r\n"
	mpType := "multipart/form-data; boundary=xx"

	cases := []struct {
		name, method, path, host, ctype, body string
		header                                map[string]string
		want                                  int
	}{
		// DNS rebinding: the page's own hostname resolves to 127.0.0.1
		{"rebinding GET", "GET", "/status", "attacker.example:8094", "", "", nil, http.StatusForbidden},
		{"rebinding POST", "POST", "/v1/audio/voices", "attacker.example:8094", "application/json", voiceBody, nil, http.StatusForbidden},
		// cross-site "simple" request: no preflight, text/plain body
		{"text/plain POST", "POST", "/v1/audio/voices", "127.0.0.1:8094", "text/plain", voiceBody, nil, http.StatusUnsupportedMediaType},
		// cross-site JSON POST from a browser that sends Sec-Fetch-Site / Origin
		{"cross-site POST", "POST", "/v1/audio/voices", "127.0.0.1:8094", "application/json", voiceBody,
			map[string]string{"Sec-Fetch-Site": "cross-site", "Origin": "https://evil.example"}, http.StatusForbidden},
		{"cross-origin POST without Sec-Fetch-Site", "POST", "/v1/audio/speech", "127.0.0.1:8094", "application/json", `{"input":"x"}`,
			map[string]string{"Origin": "https://evil.example"}, http.StatusForbidden},
		// multipart is OpenAI-compatible ONLY on the transcriptions route:
		// accepted there (reaches the handler → 400), refused elsewhere (415)
		{"multipart transcriptions", "POST", "/v1/audio/transcriptions", "127.0.0.1:8094", mpType, mpBody, nil, http.StatusBadRequest},
		{"multipart voices refused", "POST", "/v1/audio/voices", "127.0.0.1:8094", mpType, mpBody, nil, http.StatusUnsupportedMediaType},
		{"multipart speech refused", "POST", "/v1/audio/speech", "127.0.0.1:8094", mpType, mpBody, nil, http.StatusUnsupportedMediaType},
		{"cross-site multipart transcriptions", "POST", "/v1/audio/transcriptions", "127.0.0.1:8094", mpType, mpBody,
			map[string]string{"Sec-Fetch-Site": "cross-site"}, http.StatusForbidden},
		// what the CLI and local clients send is still served
		{"loopback GET", "GET", "/status", "127.0.0.1:8094", "", "", nil, http.StatusOK},
		{"localhost GET", "GET", "/status", "localhost:8094", "", "", nil, http.StatusOK},
		{"ipv6 loopback GET", "GET", "/status", "[::1]:8094", "", "", nil, http.StatusOK},
		{"cli POST reaches the handler", "POST", "/v1/audio/speech", "127.0.0.1:8094", "application/json", `{}`, nil, http.StatusBadRequest},
		{"json with charset reaches the handler", "POST", "/v1/audio/speech", "127.0.0.1:8094", "application/json; charset=utf-8", `{}`, nil, http.StatusBadRequest},
		// PATCH /v1/audio/voices/{name} changes a voice's engine and style (#141.4)
		{"rebinding PATCH voice", "PATCH", "/v1/audio/voices/nobody", "attacker.example:8094", "application/json", `{"style":"x"}`, nil, http.StatusForbidden},
		{"cross-site PATCH voice", "PATCH", "/v1/audio/voices/nobody", "127.0.0.1:8094", "application/json", `{"style":"x"}`,
			map[string]string{"Sec-Fetch-Site": "cross-site"}, http.StatusForbidden},
		{"cross-origin PATCH voice without Sec-Fetch-Site", "PATCH", "/v1/audio/voices/nobody", "127.0.0.1:8094", "application/json", `{"style":"x"}`,
			map[string]string{"Origin": "https://evil.example"}, http.StatusForbidden},
		{"cli PATCH voice reaches the handler", "PATCH", "/v1/audio/voices/nobody", "127.0.0.1:8094", "application/json", `{"style":"x"}`, nil, http.StatusNotFound},
		{"cli DELETE reaches the handler", "DELETE", "/v1/audio/voices/nobody", "127.0.0.1:8094", "", "", nil, http.StatusNotFound},
		// produce: rebinding is refused for every method; CrossOriginProtection
		// refuses cross-site POST/DELETE but lets safe GETs through by design
		// (they are side-effect free and unreadable cross-site without CORS)
		{"rebinding produce", "POST", "/v1/produce", "attacker.example:8094", "application/json", `{}`, nil, http.StatusForbidden},
		{"text/plain produce", "POST", "/v1/produce", "127.0.0.1:8094", "text/plain", `{}`, nil, http.StatusUnsupportedMediaType},
		{"cross-site produce chunk", "POST", "/v1/produce/x/chunks/0", "127.0.0.1:8094", "application/json", `{}`,
			map[string]string{"Sec-Fetch-Site": "cross-site"}, http.StatusForbidden},
		{"rebinding produce GET", "GET", "/v1/produce/x", "attacker.example:8094", "", "", nil, http.StatusForbidden},
		{"rebinding produce DELETE", "DELETE", "/v1/produce/x", "attacker.example:8094", "", "", nil, http.StatusForbidden},
		{"cross-site produce DELETE", "DELETE", "/v1/produce/x", "127.0.0.1:8094", "", "",
			map[string]string{"Sec-Fetch-Site": "cross-site"}, http.StatusForbidden},
		{"cli produce reaches the handler", "POST", "/v1/produce", "127.0.0.1:8094", "application/json", `{}`, nil, http.StatusServiceUnavailable},
		{"cli produce DELETE reaches the handler", "DELETE", "/v1/produce/x", "127.0.0.1:8094", "", "", nil, http.StatusNotFound},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			req := httptest.NewRequest(c.method, c.path, strings.NewReader(c.body))
			req.Host = c.host
			if c.ctype != "" {
				req.Header.Set("Content-Type", c.ctype)
			}
			for k, v := range c.header {
				req.Header.Set(k, v)
			}
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, req)
			if rec.Code != c.want {
				t.Fatalf("%s %s Host=%s: status %d, want %d (body %s)", c.method, c.path, c.host, rec.Code, c.want, rec.Body.String())
			}
		})
	}
}

// POST /v1/transcripts takes a multipart upload like /v1/audio/transcriptions, and nothing else does: the exemption
// is the exact path, so a sibling path, another POST route, a different content type and any browser-sent form
// (cross-site, same-site, rebound host) stay refused.
func TestGuardTranscriptsMultipart(t *testing.T) {
	t.Parallel()
	h := servedHandler(t)
	mpBody := "--xx\r\nContent-Disposition: form-data; name=\"title\"\r\n\r\nx\r\n--xx--\r\n"
	mpType := "multipart/form-data; boundary=xx"
	cases := []struct {
		name, method, path, host, ctype string
		header                          map[string]string
		want                            int
	}{
		{"multipart transcripts reaches the handler", "POST", "/v1/transcripts", "127.0.0.1:8094", mpType, nil, http.StatusBadRequest},
		{"multipart transcripts child path refused", "POST", "/v1/transcripts/x", "127.0.0.1:8094", mpType, nil, http.StatusUnsupportedMediaType},
		{"multipart transcripts trailing slash refused", "POST", "/v1/transcripts/", "127.0.0.1:8094", mpType, nil, http.StatusUnsupportedMediaType},
		{"multipart encoded-slash path refused", "POST", "/v1%2Ftranscripts", "127.0.0.1:8094", mpType, nil, http.StatusUnsupportedMediaType},
		{"multipart produce refused", "POST", "/v1/produce", "127.0.0.1:8094", mpType, nil, http.StatusUnsupportedMediaType},
		{"multipart meetings refused", "POST", "/v1/meetings", "127.0.0.1:8094", mpType, nil, http.StatusUnsupportedMediaType},
		{"multipart voices refused", "POST", "/v1/audio/voices", "127.0.0.1:8094", mpType, nil, http.StatusUnsupportedMediaType},
		{"multipart speech refused", "POST", "/v1/audio/speech", "127.0.0.1:8094", mpType, nil, http.StatusUnsupportedMediaType},
		{"text/plain transcripts refused", "POST", "/v1/transcripts", "127.0.0.1:8094", "text/plain", nil, http.StatusUnsupportedMediaType},
		{"octet-stream transcripts refused", "POST", "/v1/transcripts", "127.0.0.1:8094", "application/octet-stream", nil, http.StatusUnsupportedMediaType},
		{"urlencoded transcripts refused", "POST", "/v1/transcripts", "127.0.0.1:8094", "application/x-www-form-urlencoded", nil, http.StatusUnsupportedMediaType},
		{"cross-site multipart transcripts", "POST", "/v1/transcripts", "127.0.0.1:8094", mpType, map[string]string{"Sec-Fetch-Site": "cross-site"}, http.StatusForbidden},
		{"same-site multipart transcripts", "POST", "/v1/transcripts", "127.0.0.1:8094", mpType, map[string]string{"Sec-Fetch-Site": "same-site"}, http.StatusForbidden},
		{"cross-origin multipart transcripts without Sec-Fetch-Site", "POST", "/v1/transcripts", "127.0.0.1:8094", mpType, map[string]string{"Origin": "https://evil.example"}, http.StatusForbidden},
		{"rebinding multipart transcripts", "POST", "/v1/transcripts", "attacker.example:8094", mpType, nil, http.StatusForbidden},
		{"cross-site DELETE transcript", "DELETE", "/v1/transcripts/20261001-000000-abcdef", "127.0.0.1:8094", "", map[string]string{"Sec-Fetch-Site": "cross-site"}, http.StatusForbidden},
		{"cross-site GET list", "GET", "/v1/transcripts", "127.0.0.1:8094", "", map[string]string{"Sec-Fetch-Site": "cross-site"}, http.StatusForbidden},
		{"cross-site GET one", "GET", "/v1/transcripts/20261001-000000-abcdef", "127.0.0.1:8094", "", map[string]string{"Sec-Fetch-Site": "same-site"}, http.StatusForbidden},
		{"rebinding GET list", "GET", "/v1/transcripts", "attacker.example:8094", "", nil, http.StatusForbidden},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			body := ""
			if c.method == "POST" {
				body = mpBody
			}
			req := httptest.NewRequest(c.method, "http://"+c.host+"/", strings.NewReader(body))
			req.URL.Path, req.URL.RawPath = "", ""
			if u, err := url.Parse(c.path); err == nil {
				req.URL = u
			}
			req.RequestURI = c.path
			req.Host = c.host
			if c.ctype != "" {
				req.Header.Set("Content-Type", c.ctype)
			}
			for k, v := range c.header {
				req.Header.Set(k, v)
			}
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, req)
			if rec.Code != c.want {
				t.Fatalf("%s %s: status %d, want %d (%s)", c.method, c.path, rec.Code, c.want, rec.Body.String())
			}
		})
	}
}
