// Package meeting stores recorded meetings and turns them into a transcript
// and notes. It holds no HTTP and no engine: the daemon injects the speech
// recognizer and the language model (see Deps), so every rule here is a plain
// function of its inputs.
package meeting

import "time"

// Status is where a meeting is in its life. A meeting only moves forward;
// failed and transcribed can be retried.
type Status string

const (
	StatusRecording    Status = "recording"
	StatusQueued       Status = "queued"
	StatusTranscribing Status = "transcribing"
	// StatusTranscribed: the transcript is ready and the notes are pending —
	// the notes model is not installed, or the notes run failed.
	StatusTranscribed Status = "transcribed"
	StatusSummarizing Status = "summarizing"
	StatusDone        Status = "done"
	StatusFailed      Status = "failed"
)

// Terminal reports a status the runner does not pick up again by itself.
func (s Status) Terminal() bool {
	return s == StatusDone || s == StatusFailed || s == StatusTranscribed
}

// Labels name the two channels in the transcript: Me is the microphone, Them
// is everything else the Mac played.
type Labels struct {
	Me   string `json:"me"`
	Them string `json:"them"`
	// Speaker is the word before a far-side voice's number ("Speaker", "Спикер"),
	// chosen by the app in the user's language; "" means DefaultSpeakerWord.
	Speaker string `json:"speaker,omitempty"`
	// Names is the display name of every far-side voice and of the single
	// far-side label: derived by Present from speakers.json, never stored.
	Names map[string]string `json:"-"`
}

// File names inside a meeting directory.
const (
	ManifestFile = "meeting.json"
	MePCM        = "me.pcm"
	ThemPCM      = "them.pcm"
	// MeAECPCM is the mic channel after echo cancellation (the aec stage's
	// output); AECJSON is the canceller's report. Both are written by ox-aec,
	// beside the audio they were made from.
	MeAECPCM       = "me.aec.pcm"
	AECJSON        = "aec.json"
	TranscriptJSON = "transcript.json"
	TranscriptMD   = "transcript.md"
	// RawTranscriptJSON is the turns as merged before the echo gate ran,
	// written only when DropEcho dropped turns: the way back from a turn that
	// was wrongly judged an echo.
	RawTranscriptJSON = "transcript.raw.json"
	// DiarizationJSON is ox-diar's answer. On the pyannote engine it carries the embedding of every voice: a voiceprint
	// of people who never agreed to one (the Nemotron engine has no embeddings, and writes none). It is written by the daemon inside WorkDir for the length of one diarization and read once;
	// the transcript keeps the voices (Turn.Voice), and nothing but WorkDir may ever hold an embedding.
	DiarizationJSON = "diarization.json"
	// SpeakersJSON is what the user decided about the voices (SpeakerState).
	SpeakersJSON = "speakers.json"
	// RosterJSON is what the call window told us about the participants; it is
	// observations and evidence, never a user edit.
	RosterJSON       = "roster.json"
	NotesJSON        = "notes.json"
	NotesMD          = "notes.md"
	WorkDir          = "work"
	ManifestVersion  = 1
	SampleRate       = 16000
	bytesPerSample   = 2
	DefaultRetention = 30
)

// Warning codes a meeting can carry; the app turns them into plain words.
const (
	WarnNoSystemAudio = "no_system_audio" // the "them" channel is silent or missing
	WarnNoMicAudio    = "no_mic_audio"
	WarnLanguage      = "language_unsupported" // speech in a script the recognizer does not read
	WarnEchoDropped   = "echo_dropped"         // DropEcho removed echo of the far side from "me" turns
	WarnNoDiarization = "diarization_failed"   // the diarizer ran and broke; one far-side label stands (Manifest.DiarReason says how)
	// WarnDiarUnavailable: this Mac cannot tell voices apart (an old macOS, an unsupported CPU, no engine or models);
	// one far-side label stands and Manifest.DiarReason says why. Not a failure: nothing was attempted.
	WarnDiarUnavailable = "diarization_unavailable"
	// WarnAECMissing: meeting_aec is on but the ox-aec binary is not on this
	// Mac; the "me" channel was transcribed with the far side's echo in it.
	WarnAECMissing = "aec_missing"
	// WarnAECFailed: ox-aec ran but its output could not be trusted (a failed
	// exit, an unreadable report, a diverged filter); the raw channel stands.
	WarnAECFailed = "aec_failed"
)

// WaitSTTModel is Manifest.WaitingFor while the recognizer's model file is
// missing: no retry can cure it, but installing the model does, so the meeting
// waits (its audio kept) instead of using up its automatic retries.
const WaitSTTModel = "stt_model_missing"

// Manifest is meeting.json: everything about a meeting except its audio and
// text.
type Manifest struct {
	Version int        `json:"version"`
	ID      string     `json:"id"`
	Title   string     `json:"title,omitempty"`
	Source  string     `json:"source,omitempty"` // zoom, meet, teams, manual...
	Started time.Time  `json:"started"`
	Ended   *time.Time `json:"ended,omitempty"`
	Status  Status     `json:"status"`
	Error   string     `json:"error,omitempty"`
	// FailReason is the code behind Error (the Fail* constants), "" when nothing failed or for a failure recorded
	// before codes existed. The app turns it into a sentence; Error stays English text for the log.
	FailReason string   `json:"fail_reason,omitempty"`
	Labels     Labels   `json:"labels"`
	EchoRisk   bool     `json:"echo_risk,omitempty"` // the Mac played the call on speakers
	Language   string   `json:"language,omitempty"`  // voices.Language of the speech, "" when unclear; picks the notes headings and names the language to the model
	DurationS  float64  `json:"duration_s,omitempty"`
	Warnings   []string `json:"warnings,omitempty"`
	// VoiceMode is VoicesAuto or VoicesOffer when the diarizer found several
	// substantial voices on the far side (Voices of them), "" otherwise.
	VoiceMode string `json:"voice_mode,omitempty"`
	// DiarReason is the code behind WarnNoDiarization or WarnDiarUnavailable (the Diar* constants), "" otherwise.
	// The app turns it into plain words.
	DiarReason string `json:"diar_reason,omitempty"`
	Voices     int    `json:"voices,omitempty"`
	// EchoDropped counts the "me" turns DropEcho removed or cut down; it goes with
	// WarnEchoDropped so the app can say more than "some echo was dropped".
	EchoDropped  int    `json:"echo_dropped,omitempty"`
	NotesPending string `json:"notes_pending,omitempty"` // model_missing | failed
	AudioDeleted bool   `json:"audio_deleted,omitempty"`
	// WaitingFor names what a failed meeting waits for instead of spending its
	// automatic retries: WaitSTTModel while the speech recognizer's model is
	// missing. Recover puts it back in the queue on every round, free of
	// charge; Retry clears it.
	WaitingFor string `json:"waiting_for,omitempty"`
	// FailedAt is when the meeting last failed; the automatic retries wait out a growing backoff from it.
	FailedAt *time.Time `json:"failed_at,omitempty"`
	// Attempts counts the times Recover put a failed meeting back in the
	// queue; Retry and a finished meeting reset it.
	Attempts int `json:"attempts,omitempty"`
	// Glossary lists the glossary pair ids active when the transcript was
	// written; a pair rejected later stays recorded here so an undo can name it.
	Glossary []string `json:"glossary,omitempty"`
}
