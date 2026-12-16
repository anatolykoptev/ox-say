package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math/big"
	"net/http"
	"strconv"

	"github.com/anatolykoptev/ox-say/internal/vproject"
)

// Every produce GET is side-effect free: the guard (CrossOriginProtection)
// lets safe methods through by design, and a cross-site page cannot read the
// answers without CORS headers. Keep it that way.

const produceBodyLimit = 1 << 20

// produceRequest is POST /v1/produce. Tuning knobs are preset, seed, takes, clone_mode, loudness_lufs and inference_timesteps (never cfg_value).
// Seed, Takes and InferenceTimesteps stay raw so a whole JSON number in any
// spelling — 8, 8.0, 1e3 — is judged like /v1/audio/speech's, not rejected by
// the decoder with a Go struct name.
type produceRequest struct {
	Script       string          `json:"script"`
	Title        string          `json:"title,omitempty"`
	Voice        string          `json:"voice,omitempty"`
	Style        string          `json:"style,omitempty"`
	Preset       string          `json:"preset,omitempty"`
	Seed         json.RawMessage `json:"seed,omitempty"`
	Takes        json.RawMessage `json:"takes,omitempty"`
	CloneMode    string          `json:"clone_mode,omitempty"`
	OutPath      string          `json:"out_path,omitempty"`
	Overwrite    bool            `json:"overwrite,omitempty"`
	AllowBattery bool            `json:"allow_battery,omitempty"`
	// LoudnessLUFS and InferenceTimesteps override the preset's loudness and the
	// default sampling steps; absent and an explicit value are told apart —
	// an explicit 0 is judged, not defaulted.
	LoudnessLUFS       *float64        `json:"loudness_lufs,omitempty"`
	InferenceTimesteps json.RawMessage `json:"inference_timesteps,omitempty"`
}

type resumeRequest struct {
	AllowBattery bool `json:"allow_battery,omitempty"`
}

type chunkRequest struct {
	Action     string          `json:"action"`
	Takes      json.RawMessage `json:"takes,omitempty"`
	Take       string          `json:"take,omitempty"`
	Text       string          `json:"text,omitempty"`
	Style      *string         `json:"style,omitempty"`
	PauseAfter *float64        `json:"pause_after,omitempty"`
	Pace       *float64        `json:"pace,omitempty"`
}

// deliveryRequest is POST /v1/produce/{id}/delivery: one batch of chunk
// changes applied under a single launch. LoudnessLUFS re-targets the whole
// file's loudness without a render; a pointer, so absent and an explicit
// value are told apart — and the only change an empty chunks list may carry.
type deliveryRequest struct {
	Chunks       []deliveryEntry `json:"chunks"`
	LoudnessLUFS *float64        `json:"loudness_lufs,omitempty"`
}

func (d *Daemon) produceRoutes(mux *http.ServeMux) {
	mux.HandleFunc("POST /v1/produce", d.handleProduceCreate)
	mux.HandleFunc("GET /v1/produce", d.handleProduceList)
	mux.HandleFunc("GET /v1/produce/{id}", d.handleProduceStatus)
	mux.HandleFunc("GET /v1/produce/{id}/chunks", d.handleProduceChunks)
	mux.HandleFunc("GET /v1/produce/{id}/chunks/{n}", d.handleProduceChunkDetail)
	mux.HandleFunc("POST /v1/produce/{id}/resume", d.handleProduceResume)
	mux.HandleFunc("POST /v1/produce/{id}/cancel", d.handleProduceCancel)
	mux.HandleFunc("POST /v1/produce/{id}/chunks/{n}", d.handleProduceChunk)
	mux.HandleFunc("POST /v1/produce/{id}/delivery", d.handleProduceDelivery)
	mux.HandleFunc("DELETE /v1/produce/{id}", d.handleProduceDelete)
}

// decodeStrict decodes a small JSON body, refusing unknown fields (#141.3).
func decodeStrict(r *http.Request, v any) error {
	return decodeStrictFrom(io.LimitReader(r.Body, produceBodyLimit), v)
}

// decodeStrictFrom is decodeStrict over any reader: one JSON object, unknown fields refused.
func decodeStrictFrom(body io.Reader, v any) error {
	dec := json.NewDecoder(body)
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		if errors.Is(err, io.EOF) {
			return nil // an empty body is {}
		}
		return &requestError{"invalid JSON body: " + err.Error()}
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return &requestError{"invalid JSON body: unexpected data after the JSON object"}
	}
	return nil
}

// produceStatusCode maps producer errors; the rest go through synthStatus.
func produceStatusCode(err error) int {
	var be *busyError
	var ce *cancellingError
	var nve *noSavedVoiceError
	switch {
	case errors.As(err, &be), errors.As(err, &ce), errors.Is(err, errNotRunning):
		return http.StatusConflict
	case errors.Is(err, errNoProject):
		return http.StatusNotFound
	case errors.Is(err, errProducerStopped):
		return http.StatusServiceUnavailable
	case errors.As(err, &nve):
		return http.StatusBadRequest
	}
	return synthStatus(err)
}

// writeProduceErr answers err in plain words with no internal path (#154.5);
// the detail goes to the log.
func (d *Daemon) writeProduceErr(w http.ResponseWriter, err error) {
	code := produceStatusCode(err)
	level := slog.LevelDebug
	if code >= http.StatusInternalServerError {
		level = slog.LevelWarn
	}
	d.log.Log(context.Background(), level, "produce request failed", slog.Int("status", code), slog.Any("error", err))
	var be *busyError
	if errors.As(err, &be) {
		writeJSON(w, http.StatusConflict, map[string]any{"error": map[string]any{"message": be.Error(), "type": "Conflict"}, "running_id": be.id})
		return
	}
	var ce *conflictError
	if errors.As(err, &ce) && ce.code != "" {
		writeJSON(w, http.StatusConflict, map[string]any{"error": map[string]any{"message": d.prod.public(err), "type": "Conflict", "code": ce.code}})
		return
	}
	var nve *noSavedVoiceError
	if errors.As(err, &nve) {
		writeJSON(w, code, map[string]any{"error": map[string]any{"message": d.prod.public(err), "type": noSavedVoiceCode, "code": noSavedVoiceCode}})
		return
	}
	writeErr(w, code, d.prod.public(err))
}

func (d *Daemon) handleProduceCreate(w http.ResponseWriter, r *http.Request) {
	var in produceRequest
	if err := decodeStrict(r, &in); err != nil {
		d.writeProduceErr(w, err)
		return
	}
	takes, err := explicitTakes(in.Takes)
	if err != nil {
		d.writeProduceErr(w, err)
		return
	}
	steps, err := explicitTimesteps(in.InferenceTimesteps)
	if err == nil {
		err = explicitLoudness(in.LoudnessLUFS)
	}
	var seed *int64
	if err == nil {
		seed, err = wholeField(in.Seed)
		if err != nil {
			err = seedError()
		}
	}
	if err != nil {
		d.writeProduceErr(w, err)
		return
	}
	s, err := d.prod.create(produceInput{Script: in.Script, Title: in.Title, Voice: in.Voice, Style: in.Style,
		Preset: in.Preset, OutPath: in.OutPath, Seed: seed, Takes: takes, Overwrite: in.Overwrite, AllowBattery: in.AllowBattery,
		CloneMode: in.CloneMode, LoudnessLUFS: in.LoudnessLUFS, Timesteps: steps})
	if err != nil {
		d.writeProduceErr(w, err)
		return
	}
	writeJSON(w, http.StatusAccepted, s)
}

func (d *Daemon) handleProduceList(w http.ResponseWriter, _ *http.Request) {
	list, err := d.prod.list()
	if err != nil {
		d.writeProduceErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"projects": list})
}

func (d *Daemon) handleProduceStatus(w http.ResponseWriter, r *http.Request) {
	s, err := d.prod.status(r.PathValue("id"))
	if err != nil {
		d.writeProduceErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, s)
}

// errNotWhole marks a JSON value that is no whole number — a fraction, a word,
// or a magnitude past the integers' reach.
var errNotWhole = errors.New("not a whole number")

// maxWholeLiteral bounds the literal wholeField parses exactly, so a hostile
// exponent cannot make the exact conversion expensive.
const maxWholeLiteral = 64

// wholeField reads an optional integer knob a JSON author may write as 8, 8.0
// or 1e3 — every mathematically whole number, the way /v1/audio/speech reads
// its fields through number(). Absent and null are "not given"; any other
// malformed shape is errNotWhole for the caller to word.
func wholeField(raw json.RawMessage) (*int64, error) {
	if len(raw) == 0 || string(raw) == "null" {
		return nil, nil
	}
	var n json.Number
	if err := json.Unmarshal(raw, &n); err != nil {
		return nil, errNotWhole
	}
	if i, err := n.Int64(); err == nil {
		return &i, nil
	}
	// Exact decimal value, never a float64: 1.0000000000000001 rounds to a whole
	// 1 as a float but is not one.
	if len(n) > maxWholeLiteral {
		return nil, errNotWhole
	}
	r, ok := new(big.Rat).SetString(string(n))
	if !ok || !r.IsInt() || r.Num().BitLen() > 53 {
		return nil, errNotWhole
	}
	i := r.Num().Int64()
	return &i, nil
}

// explicitTakes turns the optional takes field into the producer's value (0 =
// the preset's): a given 0 or negative number is refused, not read as "default",
// and a fractional or non-numeric one is refused with the same words.
func explicitTakes(raw json.RawMessage) (int, error) {
	p, err := wholeField(raw)
	if err != nil {
		return 0, &requestError{fmt.Sprintf("takes must be an integer in 1..%d", maxTakesPerChunk)}
	}
	return judgeTakes(p)
}

// judgeTakes applies the takes range to a value already read (the MCP tool's
// decoder hands the int straight over).
func judgeTakes(p *int64) (int, error) {
	if p == nil {
		return 0, nil
	}
	if *p < 1 || *p > int64(maxTakesPerChunk) {
		return 0, &requestError{fmt.Sprintf("takes must be 1..%d", maxTakesPerChunk)}
	}
	return int(*p), nil
}

// explicitTimesteps judges inference_timesteps at the boundary, where "absent"
// and "0" can still be told apart: absent is the default (0 in produceInput),
// an explicit value outside 1..50, 0 included, is a refusal.
func explicitTimesteps(raw json.RawMessage) (int, error) {
	p, err := wholeField(raw)
	if err != nil {
		return 0, timestepsError()
	}
	if p == nil {
		return 0, nil
	}
	if *p < 1 || *p > maxTimesteps {
		return 0, timestepsError()
	}
	return int(*p), nil
}

// explicitLoudness refuses a loudness target outside the range before the
// engine or the voice is looked at.
func explicitLoudness(p *float64) error {
	if p == nil {
		return nil
	}
	return validLUFS(*p)
}

func chunkIndex(r *http.Request) (int, error) {
	n, err := strconv.Atoi(r.PathValue("n"))
	if err != nil || n < 0 {
		return 0, &requestError{"the chunk number must be a whole number, 0 or more"}
	}
	return n, nil
}

func (d *Daemon) handleProduceChunkDetail(w http.ResponseWriter, r *http.Request) {
	n, err := chunkIndex(r)
	if err == nil {
		var out chunkDetailOut
		if out, err = d.prod.chunkDetail(r.PathValue("id"), n); err == nil {
			writeJSON(w, http.StatusOK, out)
			return
		}
	}
	d.writeProduceErr(w, err)
}

func (d *Daemon) handleProduceChunks(w http.ResponseWriter, r *http.Request) {
	all, err := d.prod.chunksDetail(r.PathValue("id"))
	if err != nil {
		d.writeProduceErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"chunks": all})
}

func (d *Daemon) handleProduceResume(w http.ResponseWriter, r *http.Request) {
	var in resumeRequest
	if !vproject.ValidID(r.PathValue("id")) {
		d.writeProduceErr(w, errNoProject)
		return
	}
	if err := decodeStrict(r, &in); err != nil {
		d.writeProduceErr(w, err)
		return
	}
	s, err := d.prod.resume(r.PathValue("id"), in.AllowBattery)
	if err != nil {
		d.writeProduceErr(w, err)
		return
	}
	writeJSON(w, http.StatusAccepted, s)
}

func (d *Daemon) handleProduceCancel(w http.ResponseWriter, r *http.Request) {
	if err := d.prod.cancel(r.PathValue("id")); err != nil {
		d.writeProduceErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "cancelling"})
}

func (d *Daemon) handleProduceChunk(w http.ResponseWriter, r *http.Request) {
	if !vproject.ValidID(r.PathValue("id")) {
		d.writeProduceErr(w, errNoProject)
		return
	}
	n, err := chunkIndex(r)
	var in chunkRequest
	var takes int64
	if err == nil {
		err = decodeStrict(r, &in)
	}
	if err == nil {
		var p *int64
		if p, err = wholeField(in.Takes); err != nil {
			err = &requestError{fmt.Sprintf("takes must be an integer in 1..%d", maxTakesPerChunk)}
		} else if p != nil {
			takes = *p
		}
	}
	var s vproject.Summary
	if err == nil {
		op := chunkOp{Action: in.Action, Takes: int(takes), Take: in.Take, Text: in.Text,
			Style: in.Style, PauseAfter: in.PauseAfter, Pace: in.Pace}
		s, err = d.prod.chunk(r.PathValue("id"), n, op)
	}
	if err != nil {
		d.writeProduceErr(w, err)
		return
	}
	writeJSON(w, http.StatusAccepted, s)
}

func (d *Daemon) handleProduceDelivery(w http.ResponseWriter, r *http.Request) {
	if !vproject.ValidID(r.PathValue("id")) {
		d.writeProduceErr(w, errNoProject)
		return
	}
	var in deliveryRequest
	err := decodeStrict(r, &in)
	var s vproject.Summary
	if err == nil {
		s, err = d.prod.delivery(r.PathValue("id"), in.Chunks, in.LoudnessLUFS)
	}
	if err != nil {
		d.writeProduceErr(w, err)
		return
	}
	writeJSON(w, http.StatusAccepted, s)
}

func (d *Daemon) handleProduceDelete(w http.ResponseWriter, r *http.Request) {
	if err := d.prod.remove(r.PathValue("id"), r.URL.Query().Get("delete_outputs") == "true"); err != nil {
		d.writeProduceErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "removed"})
}
