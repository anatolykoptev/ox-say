package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/anatolykoptev/ox-say/internal/codevocab"
	"github.com/anatolykoptev/ox-say/internal/meeting"
)

const (
	maxTitleChars   = 200
	maxLabelChars   = 80
	maxSourceChars  = 40
	defaultMeLabel  = "Me"
	defaultThemName = "Other"
)

func (d *Daemon) meetingRoutes(mux *http.ServeMux) {
	mux.HandleFunc("POST /v1/meetings", d.handleMeetingCreate)
	mux.HandleFunc("GET /v1/meetings", d.handleMeetingList)
	mux.HandleFunc("GET /v1/meetings/settings", d.handleMeetingSettings)
	mux.HandleFunc("PUT /v1/meetings/settings", d.handleMeetingSettingsSet)
	mux.HandleFunc("GET /v1/meetings/search", d.handleMeetingSearch)
	mux.HandleFunc("GET /v1/meetings/{id}", d.handleMeetingGet)
	mux.HandleFunc("PATCH /v1/meetings/{id}", d.handleMeetingRename)
	mux.HandleFunc("GET /v1/meetings/{id}/audio", d.handleMeetingAudio)
	mux.HandleFunc("GET /v1/meetings/{id}/live", d.handleMeetingLive)
	mux.HandleFunc("PUT /v1/meetings/{id}/hints", d.handleMeetingHintsPut)
	mux.HandleFunc("DELETE /v1/meetings/{id}/hints", d.handleMeetingHintsDelete)
	mux.HandleFunc("GET /v1/meetings/{id}/hints", d.handleMeetingHintsGet)
	mux.HandleFunc("POST /v1/meetings/{id}/roster", d.handleMeetingRoster)
	mux.HandleFunc("POST /v1/meetings/{id}/finish", d.handleMeetingFinish)
	mux.HandleFunc("POST /v1/meetings/{id}/notes", d.handleMeetingNotes)
	mux.HandleFunc("DELETE /v1/meetings/{id}", d.handleMeetingDelete)
	mux.HandleFunc("GET /v1/meetings/notes-model", d.handleNotesModelGet)
	mux.HandleFunc("GET /v1/meetings/notes-model/reachable", d.handleNotesModelReachable)
	mux.HandleFunc("PUT /v1/meetings/notes-model", d.handleNotesModelPut)
	mux.HandleFunc("POST /v1/meetings/notes-model/install", d.handleNotesModelInstall)
	mux.HandleFunc("POST /v1/meetings/notes-model/validate", d.handleNotesModelValidate)
	d.speakersRoutes(mux)
}

// meetingRetryRefusals are the runner's wordings for "the meeting's own state
// refuses this request". They map to 409 and are answered in the plain words
// listed here, because the raw error names the internal meeting id.
var meetingRetryRefusals = []struct{ match, text string }{
	{"cannot be retried while", "This meeting is still being processed; retry it when it is done."},
	{"no transcript and its audio is gone", "This meeting cannot be retried: there is no transcript and its audio is gone."},
	{"has no failed diarization to retry", "This meeting has no voice problem to retry, or its audio is gone."},
}

// meetingErrText is a meeting error in plain words: no internal meeting id
// and no absolute path — those stay in the log (see writeMeetingErr).
func (d *Daemon) meetingErrText(err error) string {
	switch {
	case errors.Is(err, meeting.ErrNotFound):
		return "no such meeting"
	case errors.Is(err, ErrNotesInstall):
		// The refusal's plain reason follows the sentinel: "notes model
		// download: <reason>". A wrapped filesystem error still names the
		// absolute path behind it — serve its path-free words; a plain
		// reason gets the path scrub either way (#514).
		var pe *fs.PathError
		var le *os.LinkError
		if errors.As(err, &pe) || errors.As(err, &le) {
			return publicMessage(err, d.Cfg.Home)
		}
		return publicMessage(errors.New(strings.TrimPrefix(err.Error(), ErrNotesInstall.Error()+": ")), d.Cfg.Home)
	}
	for _, r := range meetingRetryRefusals {
		if strings.Contains(err.Error(), r.match) {
			return r.text
		}
	}
	return publicMessage(err, d.Cfg.Home)
}

// writeMeetingErr answers a meeting error: 404 when the id is unknown, 409
// when the meeting's state refuses the request or the install cannot start,
// else 500. The text never carries a transcript, an internal id or an
// absolute path.
func (d *Daemon) writeMeetingErr(w http.ResponseWriter, err error) {
	code := http.StatusInternalServerError
	switch {
	case errors.Is(err, meeting.ErrNotFound):
		code = http.StatusNotFound
	case errors.Is(err, ErrNotesInstall):
		code = http.StatusConflict
	default:
		for _, r := range meetingRetryRefusals {
			if strings.Contains(err.Error(), r.match) {
				code = http.StatusConflict
				break
			}
		}
	}
	level := slog.LevelDebug
	if code >= http.StatusInternalServerError {
		level = slog.LevelWarn
	}
	// An install refusal wraps the OS error that names the absolute destination: log its path-free words, the
	// ones the response carries (#514).
	reason := err.Error()
	if errors.Is(err, ErrNotesInstall) {
		reason = d.meetingErrText(err)
	}
	d.log.Log(context.Background(), level, "meeting request failed", slog.Int("status", code), slog.String("error", reason))
	writeErr(w, code, d.meetingErrText(err))
}

type createMeetingRequest struct {
	Title    string         `json:"title"`
	Source   string         `json:"source"`
	Labels   meeting.Labels `json:"labels"`
	EchoRisk bool           `json:"echo_risk"`
}

// createMeetingResponse is the manifest plus the directory the app writes
// me.pcm and them.pcm into.
type createMeetingResponse struct {
	meeting.Manifest
	Dir string `json:"dir"`
}

func (d *Daemon) handleMeetingCreate(w http.ResponseWriter, r *http.Request) {
	var in createMeetingRequest
	if err := decodeStrict(r, &in); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	title, source := cleanText(in.Title), cleanText(in.Source)
	me, them, speaker := cleanText(in.Labels.Me), cleanText(in.Labels.Them), cleanText(in.Labels.Speaker)
	for _, f := range []struct {
		name, text string
		max        int
	}{{"title", title, maxTitleChars}, {"source", source, maxSourceChars}, {"labels.me", me, maxLabelChars}, {"labels.them", them, maxLabelChars}, {"labels.speaker", speaker, maxLabelChars}} {
		if msg := checkText(f.name, f.text, f.max); msg != "" {
			writeErr(w, http.StatusBadRequest, msg)
			return
		}
	}
	if me == "" {
		me = defaultMeLabel
	}
	if them == "" {
		them = defaultThemName
	}
	m, dir, err := d.Meet.Store.Create(meeting.Manifest{
		Title: title, Source: source, Labels: meeting.Labels{Me: me, Them: them, Speaker: speaker}, EchoRisk: in.EchoRisk,
	}, time.Now())
	if err != nil {
		d.writeMeetingErr(w, err)
		return
	}
	d.live.ensure(m.ID)
	writeJSON(w, http.StatusCreated, createMeetingResponse{Manifest: d.publicManifest(m), Dir: dir})
}

// checkText is the refusal of a cleaned caller-chosen text (title, label, source), "" when it passes: at most max
// characters and no text-direction control character.
func checkText(name, text string, max int) string {
	if utf8.RuneCountInString(text) > max {
		return name + " is too long"
	}
	if meeting.HasBidiControl(text) {
		return name + " holds a text-direction control character"
	}
	return ""
}

// handleMeetingRename is PATCH /v1/meetings/{id} with {"title": "..."}: the same cleaning, caps and refusals as at
// create, then meeting.Runner.Rename (manifest and the headings of transcript.md and notes.md, under the meeting's
// speakers lock). A meeting being recorded or processed is refused with 409, as a speakers edit is.
func (d *Daemon) handleMeetingRename(w http.ResponseWriter, r *http.Request) {
	// A pointer: an absent title must not read as "", which clears it.
	var in struct {
		Title *string `json:"title"`
	}
	if err := decodeStrict(r, &in); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	if in.Title == nil {
		writeErr(w, http.StatusBadRequest, "title is required")
		return
	}
	title := cleanText(*in.Title)
	if msg := checkText("title", title, maxTitleChars); msg != "" {
		writeErr(w, http.StatusBadRequest, msg)
		return
	}
	m, err := d.Meet.Rename(r.PathValue("id"), title)
	if errors.Is(err, meeting.ErrSpeakersBusy) {
		writeErr(w, http.StatusConflict, "this meeting is still being recorded or processed; rename it when it is done")
		return
	}
	if err != nil {
		d.writeMeetingErr(w, err)
		return
	}
	writeJSON(w, http.StatusOK, d.publicManifest(*m))
}

// cleanText is a caller-chosen name (title, label, source) with every control
// character — newline, tab, escape, NUL — turned into a space, and the ends
// trimmed. These texts end up in markdown files and in a model prompt, where
// a line break would start a new line of someone else's choosing.
func cleanText(s string) string {
	return strings.TrimSpace(strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return ' '
		}
		return r
	}, s))
}

// publicManifest is m as it is served: the stored Error is the raw text of a
// failed run and can name an absolute path (the home directory, a model
// file), so it is cleaned here, where every route and tool that serves a
// manifest passes, not where the runner stores it — meetings already on disk
// carry the raw text too, and the stored text stays whole for the log.
func (d *Daemon) publicManifest(m meeting.Manifest) meeting.Manifest {
	if m.Error != "" {
		m.Error = publicMessage(errors.New(m.Error), d.Cfg.Home)
	}
	return m
}

// meetingSummary is a meeting in a list: everything the app shows at a
// glance, and none of the texts (they belong to meeting_get and the detail).
type meetingSummary struct {
	ID           string         `json:"id"`
	Title        string         `json:"title,omitempty"`
	Started      time.Time      `json:"started"`
	DurationS    float64        `json:"duration_s,omitempty"`
	Status       meeting.Status `json:"status"`
	Language     string         `json:"language,omitempty"`
	HasNotes     bool           `json:"has_notes"`
	NotesPending string         `json:"notes_pending,omitempty"`
	Warnings     []string       `json:"warnings,omitempty"`
	Error        string         `json:"error,omitempty"`
	FailReason   string         `json:"fail_reason,omitempty"`
	Voices       int            `json:"voices,omitempty"`
	VoiceMode    string         `json:"voice_mode,omitempty"`
	DiarReason   string         `json:"diar_reason,omitempty"`
	// AudioDeleted: retention removed the recording, so a voices retry (which transcribes it again) cannot run.
	AudioDeleted bool `json:"audio_deleted,omitempty"`
	// VoicesRetryable: whether POST .../voices would be accepted now, for a meeting with a voices problem (unavailable for
	// a reason a retry can fix with diarization ready now, or a diarizer that broke) whose audio is here. A pointer, so
	// that a "no" is served as false while a meeting with no voices problem, and a daemon that predates the field for
	// the failed kind, serve nothing: the app tells the two apart.
	VoicesRetryable *bool `json:"voices_retryable,omitempty"`
}

// summarizer is summarize for a whole list: the diarizer's readiness is asked once for all of it.
func (d *Daemon) summarizer() func(meeting.Manifest) meetingSummary {
	retryable := d.Meet.VoicesRetryer()
	return func(m meeting.Manifest) meetingSummary { return d.summary(m, retryable(m)) }
}

func (d *Daemon) summary(m meeting.Manifest, retryable bool) meetingSummary {
	m = d.publicManifest(m)
	return meetingSummary{
		ID: m.ID, Title: m.Title, Started: m.Started, DurationS: m.DurationS, Status: m.Status,
		Language: m.Language, HasNotes: m.Status == meeting.StatusDone, NotesPending: m.NotesPending,
		Warnings: m.Warnings, Error: m.Error, FailReason: m.FailReason, Voices: m.Voices, VoiceMode: m.VoiceMode, DiarReason: m.DiarReason, AudioDeleted: m.AudioDeleted,
		VoicesRetryable: voicesField(m, retryable),
	}
}

// voicesField is the served voices_retryable: the answer for a meeting that has a voices problem, nothing for one that
// has none.
func voicesField(m meeting.Manifest, retryable bool) *bool {
	if !slices.Contains(m.Warnings, meeting.WarnNoDiarization) && !slices.Contains(m.Warnings, meeting.WarnDiarUnavailable) {
		return nil
	}
	return &retryable
}

func (d *Daemon) handleMeetingList(w http.ResponseWriter, _ *http.Request) {
	list, err := d.Meet.Store.List()
	if err != nil {
		d.writeMeetingErr(w, err)
		return
	}
	out := make([]meetingSummary, 0, len(list))
	summarize := d.summarizer()
	for _, m := range list {
		out = append(out, summarize(m))
	}
	writeJSON(w, http.StatusOK, map[string]any{"meetings": out})
}

// meetingDetail is one meeting with the texts the caller asked for.
type meetingDetail struct {
	meeting.Manifest
	VoicesRetryable *bool             `json:"voices_retryable,omitempty"` // see meetingSummary
	NotesMD         string            `json:"notes_md,omitempty"`
	TranscriptMD    string            `json:"transcript_md,omitempty"`
	AutoNames       map[string]string `json:"auto_names,omitempty"`
}

func (d *Daemon) handleMeetingGet(w http.ResponseWriter, r *http.Request) {
	m, err := d.Meet.Store.Load(r.PathValue("id"))
	if err != nil {
		d.writeMeetingErr(w, err)
		return
	}
	out := meetingDetail{Manifest: d.publicManifest(*m), VoicesRetryable: voicesField(*m, d.Meet.VoicesRetryable(*m))}
	if dir, derr := d.Meet.Store.Dir(m.ID); derr == nil {
		out.AutoNames = autoNamesForMeeting(dir)
	}
	include := includeSet(r.URL.Query().Get("include"))
	if include["notes"] {
		if out.NotesMD, err = d.Meet.Store.Text(m.ID, meeting.NotesMD); err != nil {
			d.writeMeetingErr(w, err)
			return
		}
	}
	if include["transcript"] {
		if out.TranscriptMD, err = d.Meet.Store.Text(m.ID, meeting.TranscriptMD); err != nil {
			d.writeMeetingErr(w, err)
			return
		}
	}
	writeJSON(w, http.StatusOK, out)
}

// includeSet is the names in a comma-separated ?include= value.
func includeSet(q string) map[string]bool {
	set := map[string]bool{}
	for _, name := range strings.Split(q, ",") {
		set[strings.TrimSpace(name)] = true
	}
	return set
}

func (d *Daemon) handleMeetingFinish(w http.ResponseWriter, r *http.Request) {
	m, err := d.Meet.Finish(r.PathValue("id"), time.Now())
	if err != nil {
		d.writeMeetingErr(w, err)
		return
	}
	writeJSON(w, http.StatusAccepted, d.publicManifest(*m))
}

func (d *Daemon) handleMeetingNotes(w http.ResponseWriter, r *http.Request) {
	m, err := d.Meet.Retry(r.PathValue("id"))
	if err != nil {
		d.writeMeetingErr(w, err)
		return
	}
	writeJSON(w, http.StatusAccepted, d.publicManifest(*m))
}

// errDeleteRefused is a meeting whose state forbids deleting it; the text is
// the plain-words answer.
type errDeleteRefused string

func (e errDeleteRefused) Error() string { return string(e) }

// handleMeetingDelete removes a meeting that nothing is working on. The state
// check and the removal are one step under the store lock: the runner's
// status changes take the same lock, so a meeting cannot be queued between
// the check and the removal.
func (d *Daemon) handleMeetingDelete(w http.ResponseWriter, r *http.Request) {
	err := d.Meet.Store.DeleteIf(r.PathValue("id"), func(m meeting.Manifest) error {
		switch m.Status {
		case meeting.StatusRecording:
			return errDeleteRefused("this meeting is still recording; finish it before deleting")
		case meeting.StatusQueued, meeting.StatusTranscribing, meeting.StatusSummarizing:
			return errDeleteRefused("this meeting is still being processed; delete it when it is done")
		}
		return nil
	})
	var refused errDeleteRefused
	if errors.As(err, &refused) {
		writeErr(w, http.StatusConflict, refused.Error())
		return
	}
	if err != nil {
		d.writeMeetingErr(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// meetingSettingsAnswer is the meeting settings as the app reads them: the stored retention and the live-captions
// choice resolved against this Mac's default (LiveCaptionsDefault says which that is). AEC is the effective
// meeting_aec choice, "on" or "off"; a meeting setting that was never made reads as on.
type meetingSettingsAnswer struct {
	RetentionDays       int      `json:"retention_days"`
	LiveCaptions        bool     `json:"live_captions"`
	LiveCaptionsDefault bool     `json:"live_captions_default"`
	AEC                 string   `json:"meeting_aec"`
	CodeVocabulary      []string `json:"code_vocabulary"`
	// NotesModelSources are the directories the notes installer looks in for a model already on this Mac.
	NotesModelSources []string `json:"notes_model_sources"`
	// LLMEndpoint is the effective llm_endpoint choice, "on" or "off" (a setting never made reads as off).
	// LLMEndpointCtx is the context the settings ASK for (stored, or the default); LLMEndpointCtxEffective is
	// what the notes child runs with — or would on its next start — after the fit and the model's own limit,
	// read-only. LLMEndpointURL is the loopback base. The per-install key is NOT here: it is served only to the
	// owner, at GET /v1/meetings/llm-endpoint/key.
	LLMEndpoint             string `json:"llm_endpoint"`
	LLMEndpointCtx          int    `json:"llm_endpoint_ctx"`
	LLMEndpointCtxEffective int    `json:"llm_endpoint_ctx_effective"`
	LLMEndpointMaxS         int    `json:"llm_endpoint_max_s"`
	LLMEndpointURL          string `json:"llm_endpoint_url"`
	// CommandModeEnabled is command_mode_enabled: whether POST /v1/command/turn answers (off when never set).
	CommandModeEnabled bool `json:"command_mode_enabled"`
}

func (d *Daemon) settingsAnswer() meetingSettingsAnswer {
	st := d.Meet.Store.Settings()
	aec, ep := meeting.AECOff, meeting.LLMEndpointOff
	if st.AECEnabled() {
		aec = meeting.AECOn
	}
	if st.LLMEndpointEnabled() {
		ep = meeting.LLMEndpointOn
	}
	return meetingSettingsAnswer{
		RetentionDays:           st.RetentionDays,
		LiveCaptions:            d.liveEnabled(),
		LiveCaptionsDefault:     d.liveDefault(),
		AEC:                     aec,
		CodeVocabulary:          d.codePacks(),
		NotesModelSources:       append([]string{}, st.NotesModelSources...),
		LLMEndpoint:             ep,
		LLMEndpointCtx:          st.LLMEndpointCtxTokens(),
		LLMEndpointCtxEffective: d.notesCtxEffective(),
		LLMEndpointMaxS:         st.LLMEndpointMaxSeconds(),
		LLMEndpointURL:          d.llmEndpointURL(),
		CommandModeEnabled:      st.CommandModeEnabled,
	}
}

func (d *Daemon) handleMeetingSettings(w http.ResponseWriter, _ *http.Request) {
	d.writeLLMJSON(w, http.StatusOK, d.settingsAnswer())
}

// liveChoice carries a live_captions PUT: set is false when the key is absent (a PUT that changes nothing),
// true when it is present — and val is nil when the value is JSON null, which clears the stored choice and
// puts the Mac's default back in force. A plain *bool cannot tell an absent key from a null one.
type liveChoice struct {
	set bool
	val *bool
}

func (c *liveChoice) UnmarshalJSON(b []byte) error {
	c.set = true
	if bytes.Equal(bytes.TrimSpace(b), []byte("null")) {
		c.val = nil
		return nil
	}
	var v bool
	if err := json.Unmarshal(b, &v); err != nil {
		return err
	}
	c.val = &v
	return nil
}

// meetingSettingsIn is the body of PUT /v1/meetings/settings. Pointers: an absent retention_days must not read as
// 0, which is "never delete", and an absent live_captions must not read as "off".
type meetingSettingsIn struct {
	RetentionDays  *int       `json:"retention_days"`
	LiveCaptions   liveChoice `json:"live_captions"`
	AEC            *string    `json:"meeting_aec"`
	CodeVocabulary *[]string  `json:"code_vocabulary"`
	// NotesModelSources replaces the list; owner-only (it widens what the daemon reads).
	NotesModelSources *[]string `json:"notes_model_sources"`
	LLMEndpoint       *string   `json:"llm_endpoint"`
	LLMEndpointCtx    *int      `json:"llm_endpoint_ctx"`
	LLMEndpointMaxS   *int      `json:"llm_endpoint_max_s"`
	// CommandModeEnabled lets the app drive the Mac from a spoken request; turning it on is owner-only.
	CommandModeEnabled *bool `json:"command_mode_enabled"`
	// What GET answers beside the settings: a client that sends the answer back is not refused as long as it
	// changes nothing the owner guards (changesOwnerFields). Read, never stored.
	LiveCaptionsDefault     *bool   `json:"live_captions_default"`
	LLMEndpointURL          *string `json:"llm_endpoint_url"`
	LLMEndpointCtxEffective *int    `json:"llm_endpoint_ctx_effective"`
}

func (in *meetingSettingsIn) empty() bool {
	return in.RetentionDays == nil && !in.LiveCaptions.set && in.AEC == nil && in.CodeVocabulary == nil &&
		in.NotesModelSources == nil &&
		in.LLMEndpoint == nil && in.LLMEndpointCtx == nil && in.LLMEndpointMaxS == nil &&
		in.CommandModeEnabled == nil
}

// errOwnerRequired is a settings change that only the owner may make.
var errOwnerRequired = errors.New("the owner token is required for this change")

// changesOwnerFields reports whether applying the request to cur would open the endpoint or resize what it may
// take from the Mac — the owner's calls. Turning it off needs nobody (that only closes a door), and a value equal
// to the stored one changes nothing, so a client that echoes the GET answer back is not refused. (Gating ctx and
// max_s goes beyond the key itself: an unauthenticated process could otherwise ask for a 1 Mi context.)
func (in *meetingSettingsIn) changesOwnerFields(cur meeting.Settings) bool {
	return (in.LLMEndpoint != nil && *in.LLMEndpoint == meeting.LLMEndpointOn && !cur.LLMEndpointEnabled()) ||
		(in.LLMEndpointCtx != nil && *in.LLMEndpointCtx != cur.LLMEndpointCtxTokens()) ||
		(in.LLMEndpointMaxS != nil && *in.LLMEndpointMaxS != cur.LLMEndpointMaxSeconds()) ||
		(in.CommandModeEnabled != nil && *in.CommandModeEnabled && !cur.CommandModeEnabled) ||
		(in.NotesModelSources != nil && !slices.Equal(cleanNotesSources(*in.NotesModelSources), cur.NotesModelSources))
}

// maxNotesModelSources bounds the notes_model_sources list.
const maxNotesModelSources = 16

// cleanNotesSources is the list as stored: each path cleaned, duplicates dropped, order kept. A path that is not
// absolute stays as given so validate can name it.
func cleanNotesSources(in []string) []string {
	var out []string
	seen := map[string]bool{}
	for _, p := range in {
		if filepath.IsAbs(p) {
			p = filepath.Clean(p)
		}
		if !seen[p] {
			seen[p] = true
			out = append(out, p)
		}
	}
	return out
}

// validate refuses a value outside what the setting means, with the sentence the client reads, and normalizes
// llm_endpoint_ctx to a multiple of 4096 (rounded down). "" is valid.
func (in *meetingSettingsIn) validate() string {
	if in.AEC != nil && *in.AEC != meeting.AECOn && *in.AEC != meeting.AECOff {
		return "meeting_aec must be \"on\" or \"off\""
	}
	if in.CodeVocabulary != nil {
		for _, name := range *in.CodeVocabulary {
			if !codevocab.ValidName(name) {
				return fmt.Sprintf("code_vocabulary %q is not one of %v", name, codevocab.Names)
			}
		}
	}
	if in.NotesModelSources != nil {
		list := cleanNotesSources(*in.NotesModelSources)
		if len(list) > maxNotesModelSources {
			return fmt.Sprintf("notes_model_sources holds at most %d directories", maxNotesModelSources)
		}
		for _, p := range list {
			if !filepath.IsAbs(p) || len(p) > 4096 || strings.ContainsRune(p, 0) || p == "/" {
				return fmt.Sprintf("notes_model_sources entry %q must be an absolute directory path (not /)", p)
			}
		}
	}
	if in.LLMEndpoint != nil && *in.LLMEndpoint != meeting.LLMEndpointOn && *in.LLMEndpoint != meeting.LLMEndpointOff {
		return "llm_endpoint must be \"on\" or \"off\""
	}
	if c := in.LLMEndpointCtx; c != nil {
		if *c < meeting.NotesContextTokens() || *c > meeting.LLMEndpointMaxCtx {
			return fmt.Sprintf("llm_endpoint_ctx must be between %d and %d tokens", meeting.NotesContextTokens(), meeting.LLMEndpointMaxCtx)
		}
		// Rounded down to llama.cpp's allocation step, but never under the notes context itself (which is not
		// a multiple of it): that floor is a valid ask, and the lowest one.
		*c = max(*c/meeting.LLMEndpointCtxStep*meeting.LLMEndpointCtxStep, meeting.NotesContextTokens())
	}
	if m := in.LLMEndpointMaxS; m != nil && (*m < meeting.LLMEndpointMinMaxS || *m > meeting.LLMEndpointMaxMaxS) {
		return fmt.Sprintf("llm_endpoint_max_s must be between %d and %d seconds", meeting.LLMEndpointMinMaxS, meeting.LLMEndpointMaxMaxS)
	}
	return ""
}

// applyTo sets the fields the request carries on cur.
func (in *meetingSettingsIn) applyTo(cur meeting.Settings) meeting.Settings {
	if in.RetentionDays != nil {
		cur.RetentionDays = *in.RetentionDays
	}
	if in.LiveCaptions.set {
		cur.LiveCaptions = in.LiveCaptions.val
	}
	if in.AEC != nil {
		cur.AEC = *in.AEC
	}
	if in.CodeVocabulary != nil {
		cur.CodeVocabulary = codevocab.Enabled(*in.CodeVocabulary)
	}
	if in.NotesModelSources != nil {
		cur.NotesModelSources = cleanNotesSources(*in.NotesModelSources)
	}
	if in.LLMEndpoint != nil {
		cur.LLMEndpoint = *in.LLMEndpoint
	}
	if in.LLMEndpointCtx != nil {
		cur.LLMEndpointCtx = *in.LLMEndpointCtx
	}
	if in.LLMEndpointMaxS != nil {
		cur.LLMEndpointMaxS = *in.LLMEndpointMaxS
	}
	if in.CommandModeEnabled != nil {
		cur.CommandModeEnabled = *in.CommandModeEnabled
	}
	return cur
}

// handleMeetingSettingsSet changes the fields it is given and keeps the rest.
func (d *Daemon) handleMeetingSettingsSet(w http.ResponseWriter, r *http.Request) {
	var in meetingSettingsIn
	if err := decodeStrict(r, &in); err != nil {
		writeErr(w, http.StatusBadRequest, err.Error())
		return
	}
	if in.empty() {
		writeErr(w, http.StatusBadRequest, "retention_days, live_captions, meeting_aec, code_vocabulary, notes_model_sources, llm_endpoint, llm_endpoint_ctx, llm_endpoint_max_s or command_mode_enabled is required")
		return
	}
	if msg := in.validate(); msg != "" {
		writeErr(w, http.StatusBadRequest, msg)
		return
	}
	owner := d.ownerOK(r)
	// One read-modify-write (UpdateSettings): the base is the file as stored, not Settings(), which shows the default
	// when the file is unusable — writing that back would restart a retention sweep that is paused on purpose — and a
	// concurrent request for the other field cannot be overwritten by what this one read.
	err := d.Meet.Store.UpdateSettings(func(cur meeting.Settings, loadErr error) (meeting.Settings, error) {
		if loadErr != nil {
			// An explicit retention choice still repairs an unusable file, as it always did; a live-captions-only
			// change has no valid retention to write beside it, so it is refused.
			if in.RetentionDays == nil {
				return cur, loadErr
			}
			cur = meeting.Settings{}
		}
		// Judged against the settings as stored, under the store's own lock: no race between the check and the write.
		if !owner && in.changesOwnerFields(cur) {
			return cur, errOwnerRequired
		}
		return in.applyTo(cur), nil
	})
	if errors.Is(err, errOwnerRequired) {
		d.requireOwner(w, r) // answers 401
		return
	}
	if err != nil {
		if errors.Is(err, os.ErrInvalid) {
			writeErr(w, http.StatusBadRequest, "retention_days must be one of 0, 7, 30, 90")
			return
		}
		d.writeMeetingErr(w, err)
		return
	}
	if in.CodeVocabulary != nil {
		// The boost list's input changed: rebuild now, on this goroutine, so the first dictation after the
		// toggle is boosted with the new packs and the answer reflects what is on.
		d.refreshBoost()
	}
	d.live.reconcile()
	if in.LLMEndpoint != nil && *in.LLMEndpoint == meeting.LLMEndpointOff {
		go d.llmEndpointOffRecycle() // the large-context child ends at the next safe point, not at its idle stop
	}
	d.writeLLMJSON(w, http.StatusOK, d.settingsAnswer())
}

// handleNotesModelInstall starts the download of a notes model. The app's
// bodiless POST installs the automatic default; {"id":"<catalog id>"} names
// the model to download.
func (d *Daemon) handleNotesModelInstall(w http.ResponseWriter, r *http.Request) {
	var req struct {
		ID string `json:"id"`
	}
	if err := decodeStrict(r, &req); err != nil {
		writeErr(w, http.StatusBadRequest, "The request body must be a JSON object like {\"id\":\"qwen3.5-9b\"} or empty.")
		return
	}
	if err := d.InstallNotesModel(req.ID); err != nil {
		d.writeMeetingErr(w, err)
		return
	}
	writeJSON(w, http.StatusAccepted, d.notesStatus())
}
