package meeting

import (
	"context"
	"encoding/json"
	"flag"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"
)

var updateGolden = flag.Bool("update-golden", false, "rewrite testdata/notes_default_requests.golden from the current code")

const goldenFile = "testdata/notes_default_requests.golden"

// recordingServer answers an OpenAI chat endpoint with canned notes and keeps every request body, byte for byte.
// replies maps the request kind (see kindOf) to the content to send; a missing kind answers with empty JSON.
type recordingServer struct {
	*httptest.Server
	mu     sync.Mutex
	bodies []string
}

// kindOf tells the calls apart by what the request carries: the chunk schema has "points" (the glean call is the same
// schema continued with the glean prompt), the dedup call's has "keep", the pair schema "settles",
// and the summary merge's schema is the one-property {"summary"} object. Anything else is "unknown", which the server
// refuses (a new kind of request must be classified here on purpose, never answered as a summary by default).
func kindOf(body []byte) string {
	var b struct {
		RF *struct {
			JS struct {
				Schema struct {
					Props map[string]json.RawMessage `json:"properties"`
				} `json:"schema"`
			} `json:"json_schema"`
		} `json:"response_format"`
	}
	_ = json.Unmarshal(body, &b)
	switch {
	case b.RF == nil:
		return "unknown"
	case b.RF.JS.Schema.Props["keep"] != nil:
		return "dedup"
	case b.RF.JS.Schema.Props["points"] != nil && strings.Contains(string(body), gleanPrompt[:20]):
		return "glean"
	case b.RF.JS.Schema.Props["points"] != nil:
		return "chunk"
	case b.RF.JS.Schema.Props["settles"] != nil:
		return "pair"
	case len(b.RF.JS.Schema.Props) == 1 && b.RF.JS.Schema.Props["summary"] != nil:
		return "summary"
	default:
		return "unknown"
	}
}

func newRecordingServer(t *testing.T, reply func(kind string, n int, body []byte) (string, int)) *recordingServer {
	t.Helper()
	rs := &recordingServer{}
	rs.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		rs.mu.Lock()
		rs.bodies = append(rs.bodies, string(b))
		n := len(rs.bodies)
		rs.mu.Unlock()
		kind := kindOf(b)
		if kind == "unknown" {
			t.Errorf("the recording server met a request of no known kind: %.200s", b)
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = w.Write([]byte(`{"error":{"type":"test","message":"unknown request kind"}}`))
			return
		}
		content, status := reply(kind, n, b)
		if status != 0 && status != http.StatusOK {
			w.WriteHeader(status)
			_, _ = w.Write([]byte(`{"error":{"type":"x","message":"y"}}`))
			return
		}
		out, _ := json.Marshal(map[string]any{"choices": []any{map[string]any{
			"message": map[string]string{"role": "assistant", "content": content}, "finish_reason": "stop"}}})
		_, _ = w.Write(out)
	}))
	t.Cleanup(rs.Close)
	return rs
}

// goldenTranscript is a fixed three-chunk transcript: its first chunk holds an open question and a later one a
// decision, so the whole pipeline (map, reduce, summary merge) sends a request.
func goldenTranscript() string {
	var b strings.Builder
	for i := 0; i < 330; i++ {
		if i%100 == 0 { // every chunk holds the words a decided point quotes
			b.WriteString("[0:01] Me: happy to start with the status of the proposal\n")
		}
		b.WriteString("[0:02] Speaker 1: " + strings.Repeat("word ", 24) + "\n")
	}
	return b.String()
}

func goldenReply(kind string, n int, body []byte) (string, int) {
	switch kind {
	case "chunk":
		if strings.Contains(string(body), "part 1 of") {
			return `{"summary":"First part.","points":[{"text":"Who pays for the venue?","status":"open","quote":""}],"action_items":[],"numbers":["3 days"]}`, 0
		}
		return `{"summary":"Later part.","points":[{"text":"The client pays for the venue","status":"decided","quote":"happy to start with the status of the proposal"}],"action_items":[],"numbers":[]}`, 0
	case "glean":
		return `{"summary":"","points":[{"text":"The venue booking deadline moves to the first of March for every speaker on the panel","status":"open","quote":""}],"action_items":[],"numbers":[]}`, 0
	case "dedup":
		return `{"keep":[1]}`, 0
	case "pair":
		return `{"settles":[]}`, 0
	case "summary":
		return `{"summary":"One merged summary."}`, 0
	}
	return "", http.StatusInternalServerError
}

// The default pipeline's request bytes are pinned for a whole run, so a prompt or schema change is deliberate
// and reviewed as a request diff.
func TestDefaultTuningSendsTheSameRequestBytesAsBefore(t *testing.T) {
	rs := newRecordingServer(t, goldenReply)
	c := Composer{Chat: HTTPChat{BaseURL: rs.URL, Client: rs.Client()}} // the zero value: the shipped pipeline, second look on
	if _, err := c.Compose(context.Background(), goldenTranscript(), Labels{Me: "Me", Them: "Speaker"}, "en"); err != nil {
		t.Fatal(err)
	}
	got := strings.Join(rs.bodies, "\n=====\n") + "\n"
	if *updateGolden {
		if err := os.WriteFile(goldenFile, []byte(got), 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}
	want, err := os.ReadFile(goldenFile)
	if err != nil {
		t.Fatal(err)
	}
	if got != string(want) {
		i := 0
		for i < len(got) && i < len(want) && got[i] == want[i] {
			i++
		}
		t.Fatalf("request bytes differ from the golden at offset %d (got %d bytes, want %d); %d requests", i, len(got), len(want), len(rs.bodies))
	}
	if len(rs.bodies) < 5 {
		t.Fatalf("only %d requests: the fixture no longer reaches the reduce and merge calls", len(rs.bodies))
	}
}

// The map arrays are capped in the schema the server receives, not only in chunkSchema's Go value.
// Mutation: notes.go chunkSchema, delete one of the three maxItems keys -> RED.
func TestChunkSchemaCapsTheMapArraysOnTheWire(t *testing.T) {
	rs := newRecordingServer(t, goldenReply)
	c := Composer{NoGlean: true, Chat: HTTPChat{BaseURL: rs.URL, Client: rs.Client()}}
	if _, err := c.Compose(context.Background(), goldenTranscript(), Labels{Me: "Me", Them: "Speaker"}, "en"); err != nil {
		t.Fatal(err)
	}
	var chunk string
	for _, body := range rs.bodies {
		if kindOf([]byte(body)) == "chunk" {
			chunk = body
			break
		}
	}
	if chunk == "" {
		t.Fatalf("no map-step request in %d recorded requests", len(rs.bodies))
	}
	var wire struct {
		ResponseFormat struct {
			JSONSchema struct {
				Schema struct {
					Properties map[string]struct {
						MaxItems int `json:"maxItems"`
					} `json:"properties"`
				} `json:"schema"`
			} `json:"json_schema"`
		} `json:"response_format"`
	}
	if err := json.Unmarshal([]byte(chunk), &wire); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name string
		want int
	}{
		{"points", maxChunkPoints},
		{"action_items", maxChunkActionItems},
		{"numbers", maxChunkNumbers},
	} {
		prop, ok := wire.ResponseFormat.JSONSchema.Schema.Properties[tc.name]
		if !ok {
			t.Errorf("the wire schema has no %s array", tc.name)
			continue
		}
		if got := prop.MaxItems; got != tc.want {
			t.Errorf("%s maxItems on the wire = %d, want %d", tc.name, got, tc.want)
		}
	}
}
