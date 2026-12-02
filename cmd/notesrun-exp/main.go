// notesrun-exp drives ox-say's real meeting.Composer over HTTPChat against an OpenAI-compatible server
// (llama-server, oMLX), records every call and writes the result JSON layout of the 2026-11 notes eval
// (results/<label>/<mid>.json; added fields only: reasoning_*, warning, tuning, glean_dedup). It is the eval's notesrun
// (source: reports/ox-say/notes-model-eval-2026-11/notesrun-main-omlx.go) with the NotesTuning options as flags.
// With no tuning flag the requests are the shipped pipeline's, byte for byte.
//
//	go build -o notesrun-exp ./cmd/notesrun-exp
package main

import (
	"bytes"
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/anatolykoptev/ox-say/internal/meeting"
)

type callRec struct {
	Path               string          `json:"path"`
	PromptN            int             `json:"prompt_n"`
	PromptMS           float64         `json:"prompt_ms"`
	PromptPerSecond    float64         `json:"prompt_per_second"`
	PredictedN         int             `json:"predicted_n"`
	PredictedMS        float64         `json:"predicted_ms"`
	PredictedPerSecond float64         `json:"predicted_per_second"`
	CacheN             int             `json:"cache_n"`
	WallMS             float64         `json:"wall_ms"`
	Status             int             `json:"status"`
	FinishReason       string          `json:"finish_reason"`
	RawContent         string          `json:"raw_content"`
	ReasoningChars     int             `json:"reasoning_chars"`
	ReasoningTokens    int             `json:"reasoning_tokens"`  // oMLX usage.completion_tokens_details
	Warning            string          `json:"warning,omitempty"` // oMLX Warning header: schema not enforced
	Usage              json.RawMessage `json:"usage,omitempty"`
}

type recorder struct {
	body   map[string]any // top-level request fields merged on the wire (oMLX requires "model", llama-server does not)
	kwargs map[string]any // merged into chat_template_kwargs on the wire (harness shim, see -kwargs)
	base   http.RoundTripper
	mu     sync.Mutex
	calls  []callRec
}

func (r *recorder) RoundTrip(req *http.Request) (*http.Response, error) {
	if (len(r.kwargs) > 0 || len(r.body) > 0) && req.Body != nil {
		b, err := io.ReadAll(req.Body)
		_ = req.Body.Close()
		if err != nil {
			return nil, err
		}
		var body map[string]any
		if json.Unmarshal(b, &body) == nil {
			tk, _ := body["chat_template_kwargs"].(map[string]any)
			if tk == nil {
				tk = map[string]any{}
			}
			for k, v := range r.kwargs {
				tk[k] = v
			}
			if len(r.kwargs) > 0 {
				body["chat_template_kwargs"] = tk
			}
			for k, v := range r.body {
				body[k] = v
			}
			if nb, err := json.Marshal(body); err == nil {
				b = nb
			}
		}
		req.Body = io.NopCloser(bytes.NewReader(b))
		req.ContentLength = int64(len(b))
		req.GetBody = nil
	}
	t0 := time.Now()
	resp, err := r.base.RoundTrip(req)
	if err != nil {
		return resp, err
	}
	data, rerr := io.ReadAll(resp.Body)
	_ = resp.Body.Close()
	resp.Body = io.NopCloser(bytes.NewReader(data))
	if rerr != nil {
		return resp, nil
	}
	c := callRec{Path: req.URL.Path, Status: resp.StatusCode, WallMS: float64(time.Since(t0).Microseconds()) / 1000}
	var out struct {
		Choices []struct {
			Message struct {
				Content          string `json:"content"`
				ReasoningContent string `json:"reasoning_content"`
			} `json:"message"`
			FinishReason string `json:"finish_reason"`
		} `json:"choices"`
		Timings struct {
			CacheN             int     `json:"cache_n"`
			PromptN            int     `json:"prompt_n"`
			PromptMS           float64 `json:"prompt_ms"`
			PromptPerSecond    float64 `json:"prompt_per_second"`
			PredictedN         int     `json:"predicted_n"`
			PredictedMS        float64 `json:"predicted_ms"`
			PredictedPerSecond float64 `json:"predicted_per_second"`
		} `json:"timings"`
		Usage json.RawMessage `json:"usage"`
	}
	var ou struct {
		Prompt int `json:"prompt_tokens"`
		Compl  int `json:"completion_tokens"`
		Cached struct {
			N int `json:"cached_tokens"`
		} `json:"prompt_tokens_details"`
		Det struct {
			R int `json:"reasoning_tokens"`
		} `json:"completion_tokens_details"`
		PEval  float64 `json:"prompt_eval_duration"`
		GenDur float64 `json:"generation_duration"`
		PTPS   float64 `json:"prompt_tokens_per_second"`
		GTPS   float64 `json:"generation_tokens_per_second"`
	}
	c.Warning = resp.Header.Get("Warning")
	if json.Unmarshal(data, &out) == nil {
		_ = json.Unmarshal(out.Usage, &ou)
		if len(out.Choices) > 0 {
			c.RawContent = out.Choices[0].Message.Content
			c.FinishReason = out.Choices[0].FinishReason
			c.ReasoningChars = utf8.RuneCountInString(out.Choices[0].Message.ReasoningContent)
		}
		t := out.Timings
		c.PromptN, c.PromptMS, c.PromptPerSecond = t.PromptN, t.PromptMS, t.PromptPerSecond
		c.PredictedN, c.PredictedMS, c.PredictedPerSecond, c.CacheN = t.PredictedN, t.PredictedMS, t.PredictedPerSecond, t.CacheN
		c.Usage = out.Usage
		if t.PredictedN == 0 && ou.Compl > 0 { // oMLX reports timings inside usage
			c.PromptN, c.PromptMS, c.PromptPerSecond = ou.Prompt, ou.PEval*1000, ou.PTPS
			c.PredictedN, c.PredictedMS, c.PredictedPerSecond, c.CacheN = ou.Compl, ou.GenDur*1000, ou.GTPS, ou.Cached.N
		}
		c.ReasoningTokens = ou.Det.R
	}
	r.mu.Lock()
	r.calls = append(r.calls, c)
	r.mu.Unlock()
	return resp, nil
}

type meetingIn struct {
	ID          string  `json:"id"`
	Lang        string  `json:"lang"`
	Me          string  `json:"me"`
	Them        string  `json:"them"`
	SpeakerWord string  `json:"speaker_word"`
	Voices      int     `json:"voices"`
	Turns       []tturn `json:"turns"`
}
type tturn struct {
	S    float64 `json:"s"`
	Spk  int     `json:"spk"`
	Text string  `json:"text"`
}

func main() {
	base := flag.String("base", "", "")
	keyfile := flag.String("keyfile", "", "")
	in := flag.String("in", "", "")
	out := flag.String("out", "", "")
	model := flag.String("model", "", "label")
	kw := flag.String("kwargs", "", "JSON object merged into chat_template_kwargs (Inkling: {\"reasoning_effort\":\"none\"})")
	bd := flag.String("body", "", "JSON object merged into the top-level request body (oMLX: {\"model\":\"<id>\"})")
	chunkChars := flag.Int("chunk-chars", 0, "NotesTuning.ChunkChars: target chunk size in characters (0 = shipped)")
	overlapTurns := flag.Int("overlap-turns", 0, "NotesTuning.OverlapTurns: last N turns of the previous chunk sent as context only")
	glean := flag.Int("glean", 0, "NotesTuning.GleanPasses: 1 sends one more call per chunk for what the answer missed")
	gleanDedup := flag.Bool("glean-dedup", false, "NotesTuning.GleanDedup: ask the model which glean items are new and drop the rest (needs -glean)")
	gleanDetails := flag.Bool("glean-details", false, "NotesTuning.GleanDetails: glean items go to a Details section, not the main sections (needs -glean)")
	gleanMaxItems := flag.String("glean-max-items", "", "NotesTuning.GleanMaxItems: per-field caps of the glean call's json_schema arrays only, e.g. points=83,action_items=12,numbers=82")
	handover := flag.Bool("handover-names", false, "NotesTuning.HandoverNames: name a speaker by the name they were given the floor with")
	summarySchema := flag.Bool("summary-schema", false, "NotesTuning.SummarySchema: send the summary merge with a {\"summary\"} json_schema")
	maxItems := flag.String("max-items", "", "NotesTuning.MaxItems: per-field caps of the map step's json_schema arrays, e.g. points=45,action_items=12,numbers=63")
	apiModel := flag.String("api-model", "", "the \"model\" field sent with every request (oMLX needs one; llama-server does not); -model is only the result label")
	flag.Parse()
	tuning := meeting.NotesTuning{ChunkChars: *chunkChars, OverlapTurns: *overlapTurns, GleanPasses: *glean, GleanDedup: *gleanDedup, GleanDetails: *gleanDetails, GleanMaxItems: parseCaps("glean-max-items", *gleanMaxItems), HandoverNames: *handover, SummarySchema: *summarySchema, MaxItems: parseCaps("max-items", *maxItems)}
	raw, err := os.ReadFile(*in)
	must(err)
	var m meetingIn
	must(json.Unmarshal(raw, &m))
	labels := meeting.Labels{Me: m.Me, Them: m.Them, Speaker: m.SpeakerWord, Names: map[string]string{}}
	var turns []meeting.Turn
	for _, t := range m.Turns {
		tt := meeting.Turn{S: t.S, Text: t.Text, Speaker: meeting.SpeakerMe}
		if t.Spk != 0 {
			tt.Speaker = meeting.SpeakerThem
			tt.Voice = fmt.Sprintf("them:%d", t.Spk)
			labels.Names[tt.Voice] = fmt.Sprintf("%s %d", m.SpeakerWord, t.Spk)
		}
		turns = append(turns, tt)
	}
	started := time.Date(2026, 11, 9, 10, 0, 0, 0, time.UTC)
	mf := meeting.Manifest{Version: 1, ID: m.ID, Started: started, Language: m.Lang, Labels: labels, Voices: m.Voices}
	text := meeting.PromptText(mf, turns)
	rec := &recorder{base: http.DefaultTransport}
	if *bd != "" {
		must(json.Unmarshal([]byte(*bd), &rec.body))
	}
	if *kw != "" {
		must(json.Unmarshal([]byte(*kw), &rec.kwargs))
	}
	chat := meeting.HTTPChat{
		BaseURL: *base,
		Model:   *apiModel,
		Key: func() (string, error) {
			b, err := os.ReadFile(*keyfile)
			return strings.TrimSpace(string(b)), err
		},
		Client: &http.Client{Transport: rec},
	}
	gleanDedupRecords := []meeting.GleanDedupRecord{}
	comp := meeting.Composer{Chat: chat, Tuning: tuning, GleanDedupReport: func(r meeting.GleanDedupRecord) {
		gleanDedupRecords = append(gleanDedupRecords, r)
	}}
	t0 := time.Now()
	notes, cerr := comp.Compose(context.Background(), text, labels, m.Lang)
	wall := time.Since(t0).Seconds()
	notes.Labels = labels.Names
	md := ""
	if cerr == nil {
		md = meeting.NotesMarkdown(mf, notes, m.Lang)
	}
	limit := meeting.ChunkChars
	if tuning.ChunkChars > 0 {
		limit = tuning.ChunkChars
	}
	chunks := len(meeting.Chunk(text, limit))
	res := map[string]any{
		"calls": rec.calls, "chunks": chunks, "meeting": m.ID, "model": *model, "notes": notes, "notes_md": md,
		"prompt_chars": utf8.RuneCountInString(text), "wall_s": wall, "tuning": tuning,
	}
	if tuning.GleanDedup {
		res["glean_dedup"] = gleanDedupRecords
	}
	if cerr != nil {
		res["error"] = cerr.Error()
	}
	b, err := json.MarshalIndent(res, "", " ")
	must(err)
	must(os.WriteFile(filepath.Join(*out, m.ID+".json"), b, 0o644))
	fmt.Printf("%s %s wall=%.1fs chunks=%d err=%v skipped=%v\n", *model, m.ID, wall, chunks, cerr, notes.SkippedChunks)
}

func must(err error) {
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

// parseCaps reads "field=N,field=N" into a per-field cap map (NotesTuning.MaxItems or GleanMaxItems).
func parseCaps(flagName, s string) map[string]int {
	if s == "" {
		return nil
	}
	m := map[string]int{}
	for _, kv := range strings.Split(s, ",") {
		k, v, ok := strings.Cut(kv, "=")
		n, err := strconv.Atoi(v)
		if !ok || err != nil || n <= 0 {
			fmt.Fprintf(os.Stderr, "-%s: %q is not field=N\n", flagName, kv)
			os.Exit(2)
		}
		m[k] = n
	}
	return m
}
