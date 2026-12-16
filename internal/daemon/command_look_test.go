package daemon

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/anatolykoptev/ox-say/internal/command"
	"github.com/anatolykoptev/ox-say/internal/meeting"
)

// cmdImage is a synthetic image of n decoded bytes that starts with the magic bytes of its type.
func cmdImage(mime string, n int) string {
	head := []byte{0xff, 0xd8, 0xff}
	if mime == "image/png" {
		head = []byte("\x89PNG\r\n\x1a\n")
	}
	raw := make([]byte, n)
	copy(raw, head)
	return base64.StdEncoding.EncodeToString(raw)
}

func cmdLookBody(extra string) string {
	return `{"request":"look here","observation":"e1 button","history":[],"state":[]` + extra + `}`
}

type lookChat struct {
	Messages []struct {
		Role    string          `json:"role"`
		Content json.RawMessage `json:"content"`
	} `json:"messages"`
	MaxTokens int            `json:"max_tokens"`
	Template  map[string]any `json:"chat_template_kwargs"`
	Temp      *float64       `json:"temperature"`
	Effort    any            `json:"reasoning_effort"`
	Budget    any            `json:"thinking_budget"`
}

func (r *cmdRig) lastChat(t *testing.T) lookChat {
	t.Helper()
	r.model.mu.Lock()
	defer r.model.mu.Unlock()
	var c lookChat
	if err := json.Unmarshal(r.model.bodies[len(r.model.bodies)-1], &c); err != nil {
		t.Fatal(err)
	}
	return c
}

func newLookRig(t *testing.T) *cmdRig {
	return newCmdRig(t, true, func(_ int, w http.ResponseWriter, _ *http.Request) { cmdDeltas(w, "say : ok\n") })
}

func TestCommandTurn_ImageIsAContentPartOfThisTurnOnly(t *testing.T) {
	rig := newLookRig(t)
	data := cmdImage("image/png", 64)
	readEvents(t, rig.post(t, context.Background(), cmdLookBody(`,"mode":"analyze","image":{"mime":"image/png","data":"`+data+`"}`)))
	c := rig.lastChat(t)
	last := c.Messages[len(c.Messages)-1]
	var parts []struct {
		Type     string `json:"type"`
		Text     string `json:"text"`
		ImageURL struct {
			URL string `json:"url"`
		} `json:"image_url"`
	}
	if err := json.Unmarshal(last.Content, &parts); err != nil || len(parts) != 2 {
		t.Fatalf("last message content = %s (%v), want a text part and an image part", last.Content, err)
	}
	if parts[0].Type != "text" || !strings.HasPrefix(parts[0].Text, command.ScreenshotMarker+"\nOBSERVATION\n") {
		t.Fatalf("text part = %q, want the screenshot marker then the observation", parts[0].Text)
	}
	if parts[1].Type != "image_url" || parts[1].ImageURL.URL != "data:image/png;base64,"+data {
		t.Fatalf("image part = %+v", parts[1])
	}
	for _, m := range c.Messages[:len(c.Messages)-1] {
		if strings.Contains(string(m.Content), "image_url") {
			t.Fatalf("an earlier message carries an image: %s", m.Content)
		}
	}

	// The next turn: the app's history keeps the placeholder text, never the bytes, and sends no new image.
	hist := fmt.Sprintf(`,"history":[{"role":"user","content":%q},{"role":"assistant","content":"say : ok"}]`, command.ScreenshotMarker+"\nREQUEST: look here")
	body := strings.Replace(cmdLookBody(""), `,"history":[]`, hist, 1)
	readEvents(t, rig.post(t, context.Background(), body))
	raw := string(rig.model.bodies[len(rig.model.bodies)-1])
	if strings.Contains(raw, "image_url") || strings.Contains(raw, data) {
		t.Fatalf("the second turn resent the image: %.200s", raw)
	}
	if !strings.Contains(raw, "[screenshot]") {
		t.Fatal("the history placeholder did not reach the model")
	}
}

func TestCommandTurn_ImageSizeCap(t *testing.T) {
	rig := newLookRig(t)
	over := cmdImage("image/jpeg", command.MaxImageBytes+1)
	resp := rig.post(t, context.Background(), cmdLookBody(`,"image":{"mime":"image/jpeg","data":"`+over+`"}`))
	body, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusRequestEntityTooLarge || strings.TrimSpace(string(body)) != `{"error":"image_too_large"}` {
		t.Fatalf("got %d %s, want 413 image_too_large", resp.StatusCode, body)
	}
	if n := rig.model.requests(); n != 0 {
		t.Fatalf("the model was called %d times for an oversized image", n)
	}
	ok := cmdImage("image/jpeg", command.MaxImageBytes)
	wantEvents(t, readEvents(t, rig.post(t, context.Background(), cmdLookBody(`,"image":{"mime":"image/jpeg","data":"`+ok+`"}`))),
		cmdEvent{"line", "say : ok"}, cmdEvent{"done", `{"lines":1}`})
}

func TestCommandTurn_BadImageOrMode(t *testing.T) {
	rig := newLookRig(t)
	png := cmdImage("image/png", 16)
	for name, extra := range map[string]string{
		"mime":          `,"image":{"mime":"image/gif","data":"` + png + `"}`,
		"base64":        `,"image":{"mime":"image/png","data":"!!not base64!!"}`,
		"empty":         `,"image":{"mime":"image/png","data":""}`,
		"mime mismatch": `,"image":{"mime":"image/jpeg","data":"` + png + `"}`,
		"mode":          `,"mode":"think"`,
		"unknown field": `,"image":{"mime":"image/png","data":"` + png + `","url":"x"}`,
	} {
		resp := rig.post(t, context.Background(), cmdLookBody(extra))
		if resp.StatusCode != http.StatusBadRequest {
			t.Errorf("%s: got %d, want 400", name, resp.StatusCode)
		}
	}
	if n := rig.model.requests(); n != 0 {
		t.Fatalf("the model was called %d times for bad requests", n)
	}
}

func TestCommandTurn_AnalyzeThinksActDoesNot(t *testing.T) {
	rig := newLookRig(t)
	png := `,"image":{"mime":"image/png","data":"` + cmdImage("image/png", 16) + `"}`
	readEvents(t, rig.post(t, context.Background(), cmdLookBody(`,"mode":"analyze"`+png)))
	a := rig.lastChat(t)
	if a.Template["enable_thinking"] != true || a.MaxTokens != command.AnalyzeMaxTokens || a.Effort != nil || a.Budget != nil {
		t.Fatalf("analyze request: thinking=%v max=%d effort=%v budget=%v, want thinking on, %d tokens, no thinking-off extras",
			a.Template["enable_thinking"], a.MaxTokens, a.Effort, a.Budget, command.AnalyzeMaxTokens)
	}
	if a.Temp == nil || *a.Temp != command.AnalyzeTemperature {
		t.Fatalf("analyze temperature = %v, want %v", a.Temp, command.AnalyzeTemperature)
	}
	for _, extra := range []string{"", `,"mode":"act"`, `,"mode":"act"` + png} {
		readEvents(t, rig.post(t, context.Background(), cmdLookBody(extra)))
		c := rig.lastChat(t)
		if c.Temp == nil || *c.Temp != 0 {
			t.Fatalf("act request %q: temperature = %v, want 0", extra, c.Temp)
		}
		if c.Template["enable_thinking"] != false || c.MaxTokens != command.MaxTokens {
			t.Fatalf("act request %q: thinking=%v max=%d, want thinking off and %d tokens", extra, c.Template["enable_thinking"], c.MaxTokens, command.MaxTokens)
		}
	}
}

// A command turn has priority over a live hint that holds the decode slot: the hint is cancelled and the turn gets
// the slot at once instead of waiting out hintExternalSlotWait and ending as held model_busy.
func TestCommandTurn_DisplacesAStreamingHint(t *testing.T) {
	hintStarted := make(chan struct{})
	hintCancelled := make(chan struct{})
	release := make(chan struct{}) // lets the fake model's handler return so a red run ends instead of hanging
	rig := newCmdRig(t, true, func(n int, w http.ResponseWriter, r *http.Request) {
		if n > 0 {
			cmdDeltas(w, "say : ok\n")
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, "data: {\"choices\":[{\"delta\":{\"content\":\"hint\"}}]}\n\n")
		w.(http.Flusher).Flush()
		close(hintStarted)
		select {
		case <-r.Context().Done():
			close(hintCancelled)
		case <-release:
		}
	})
	t.Cleanup(func() { close(release) })
	hintErr := make(chan error, 1)
	go func() {
		hintErr <- localHintProvider{d: rig.d}.Stream(context.Background(), "sys", "usr", func() {}, func(string) {})
	}()
	select {
	case <-hintStarted:
	case <-time.After(10 * time.Second):
		t.Fatal("the hint call never reached the model")
	}
	start := time.Now()
	wantEvents(t, readEvents(t, rig.post(t, context.Background(), cmdBody)),
		cmdEvent{"line", "say : ok"}, cmdEvent{"done", `{"lines":1}`})
	if took := time.Since(start); took >= hintExternalSlotWait {
		t.Fatalf("the turn took %v: it waited for the hint's slot", took)
	}
	select {
	case <-hintCancelled:
	case <-time.After(5 * time.Second):
		t.Fatal("the hint call was not cancelled")
	}
	var held meeting.ErrHintHeld
	if err := <-hintErr; !errors.As(err, &held) || held.Reason != "command" {
		t.Fatalf("displaced hint ended with %v, want held: command", err)
	}
}

func TestCommandTurn_BodyOverTheCap(t *testing.T) {
	rig := newLookRig(t)
	pad := strings.Repeat("a", commandBodyMax)
	resp := rig.post(t, context.Background(), `{"request":"`+pad+`","observation":"","history":[],"state":[]}`)
	body, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusRequestEntityTooLarge || strings.TrimSpace(string(body)) != `{"error":"body_too_large"}` {
		t.Fatalf("got %d %.80s, want 413 body_too_large", resp.StatusCode, body)
	}
}

// The body-size caps are a contract with the app: raising one must be a decision, so the numbers are pinned.
func TestCommandBodyCapsArePinned(t *testing.T) {
	if commandBodyMax != 6640980 || commandTextMax != 1<<20 || command.MaxImageBytes != 4<<20 {
		t.Fatalf("caps changed: body %d, text %d, image %d; want 6640980 (4 MiB of image in base64 plus 1 MiB of text), 1 MiB, 4 MiB",
			commandBodyMax, commandTextMax, command.MaxImageBytes)
	}
}

// Without an image the text fields keep the old 1 MiB bound; the large body limit is for a screenshot only.
func TestCommandTurn_TextOnlyBodyKeepsTheOldBound(t *testing.T) {
	rig := newLookRig(t)
	big := strings.Repeat("a", commandTextMax)
	resp := rig.post(t, context.Background(), `{"request":"x","observation":"`+big+`","history":[],"state":[]}`)
	body, _ := io.ReadAll(resp.Body)
	if resp.StatusCode != http.StatusRequestEntityTooLarge || strings.TrimSpace(string(body)) != `{"error":"body_too_large"}` {
		t.Fatalf("got %d %.80s, want 413 body_too_large", resp.StatusCode, body)
	}
	png := cmdImage("image/png", 1<<20) // the same text with a screenshot is a different request: 1 MiB of text is the cap
	resp = rig.post(t, context.Background(), `{"request":"x","observation":"`+big[:commandTextMax/2]+`","history":[],"state":[],"image":{"mime":"image/png","data":"`+png+`"}}`)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("a text-light turn with an image got %d", resp.StatusCode)
	}
}

// A screenshot turn allocates about twice its base64 on the way to the model (the body, and the request built around
// it), not once per decoding step. Before this bound a 4 MiB image cost 7x.
func TestCommandTurn_ImagePathAllocationBound(t *testing.T) {
	data := cmdImage("image/png", command.MaxImageBytes)
	body := []byte(`{"request":"look","observation":"e1","history":[],"state":[],"mode":"analyze","image":{"mime":"image/png","data":"` + data + `"}}`)
	run := func() int {
		r := httptest.NewRequest(http.MethodPost, "/v1/command/turn", bytes.NewReader(body))
		turn, rej := readCommandTurn(r)
		if rej != nil {
			t.Fatalf("rejected: %+v", rej)
		}
		if _, rej := checkCommandImage(turn.Image); rej != nil {
			t.Fatalf("rejected: %+v", rej)
		}
		raw, err := (meeting.HTTPChat{Extra: map[string]any{"reasoning_effort": "none"}}).Body(turn.Chat())
		if err != nil {
			t.Fatal(err)
		}
		return len(raw)
	}
	run() // warm up
	var m0, m1 runtime.MemStats
	runtime.GC()
	runtime.ReadMemStats(&m0)
	n := run()
	runtime.ReadMemStats(&m1)
	got := m1.TotalAlloc - m0.TotalAlloc
	t.Logf("base64 %d bytes: %d bytes allocated (%.2fx), %d allocs, request body %d", len(data), got, float64(got)/float64(len(data)), m1.Mallocs-m0.Mallocs, n)
	if limit := uint64(len(data)) * 5 / 2; got > limit {
		t.Fatalf("allocated %d bytes for a %d-byte image (%.1fx), want at most 2.5x", got, len(data), float64(got)/float64(len(data)))
	}
}

// An encoder that escapes "/" in the base64 still produces a request the model receives with the real base64.
func TestCommandTurn_EscapedSlashImageReachesTheModel(t *testing.T) {
	rig := newLookRig(t)
	raw := make([]byte, 64)
	copy(raw, []byte("\x89PNG\r\n\x1a\n"))
	for i := 8; i < len(raw); i++ {
		raw[i] = 0xff // base64 of 0xff bytes is rich in "/"
	}
	data := base64.StdEncoding.EncodeToString(raw)
	if !strings.Contains(data, "/") {
		t.Fatal("fixture has no slash")
	}
	escaped := strings.ReplaceAll(data, "/", `\/`)
	readEvents(t, rig.post(t, context.Background(), cmdLookBody(`,"image":{"mime":"image/png","data":"`+escaped+`"}`)))
	if got := string(rig.model.bodies[0]); !strings.Contains(got, "data:image/png;base64,"+data+`"`) {
		t.Fatalf("the model did not get the real base64: %.300s", got)
	}
}
