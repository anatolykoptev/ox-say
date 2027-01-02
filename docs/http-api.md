# HTTP API

Listening on `OX_SAY_ADDR` (default `127.0.0.1:8094`, loopback only):

| Route | Description |
|-------|-------------|
| `POST /v1/audio/speech` | OpenAI-compatible TTS. `input` required; `voice`, `language`, `response_format` (`wav`, `pcm`, `mp3`, `opus` — last two transcoded with ffmpeg), `model` (`qwen3-tts` or `voxcpm2`; absent = the voice's engine, then `OX_SAY_TTS_MODEL`), `instructions`, `seed`, `loudness_lufs` (-40..-5, normalizes the take), voxcpm2 only: `cfg_value`, `inference_timesteps`, `clone_mode` (`auto`/`reference`/`ultimate`; input up to 1000 chars); qwen3-tts only: `temperature`, `top_k`, `top_p`, `repetition_penalty`, `max_new_tokens`; its input (up to 5000 chars) over 600 chars is spoken in pieces cut at sentence ends, on one seed, and answered as one buffered take, and a take that does not end inside its frame budget (or inside `max_new_tokens`) is a 502, never a cut audio (`/status` `tts_faults` counts them). A voxcpm2 or normalized answer is a finished take with `X-Ox-Say-Model`, `X-Ox-Say-Seed` and `X-Ox-Say-Warning` headers |
| `POST /v1/audio/transcriptions` | OpenAI-compatible STT, multipart: `file` (required, ≤ `OX_SAY_STT_MAX_UPLOAD_MB`), `model` (`parakeet` default — the [main speech recognizer](configuration.md#speech-recognizers), whichever model that is; `whisper`/`whisper-1`), `language`, `prompt`, `response_format` (`json` default → `{"text"}`; `text`; `verbose_json` → OpenAI's shape: `duration`, `segments` (`start`/`end`), `words` (`word`/`start`/`end`); `srt`; `vtt`; `ox_json` → ox-stt's own result with words as `w`/`s`/`e`/`p`, what `ox-say transcribe --json` prints), `timestamp_granularities[]` (accepted; words are always returned). Errors: 400 bad input, 413 over the upload cap, 500 engine failure, 503 model missing or queue full, 504 timeout |
| `GET /v1/audio/voices` | List persisted voices |
| `POST /v1/audio/voices` | `{"name","audio_path","ref_text"}` plus optional `engine`, `style`, `designed_from`, `label` (display name, ≤60 characters, no control characters) and `source` (`recorded` or `file`) — clone from a local clip (normalized to 24 kHz mono WAV, max 20 s). Re-adding an existing name keeps its stored `engine`/`style`/`label` (`source` and `designed_from` describe the audio, so they are not kept): an empty or absent value on POST means "unchanged", only PATCH clears |
| `POST /v1/audio/voices/design` | `{"description","text","takes"(1..4),"seed"}` → takes rendered with voxcpm2 (no reference voice), each with path, seed, duration and a suggested name |
| `POST /v1/audio/voices/design/save` | `{"name","take","replace"}` → keeps a take returned by design as a voice; the daemon records the description, seed and transcript itself |
| `GET /v1/audio/voices/<name>` | Voice metadata |
| `PATCH /v1/audio/voices/<name>` | `{"engine","style","label"}` — change a voice's preferred engine, default style and display label; a given `""` clears, an absent field stays; any other field is a 400 |
| `DELETE /v1/audio/voices/<name>` | Remove a voice |
| `GET /status` | Engine and STT-server state, pids, uptime, restarts, voices, config. `stt_pack_server` (the language pack's server). `recognizer`: `main` and `backup` (`gigaam`, `parakeet`, `tinyasr`), `languages`, `language` and `source` (`env`, `saved`, `system`), `pack` and `english` (what recognizes English beside a pack), `needs_pack`, `server` (what the resident server was last started with), `last_answered` and `fallback` — why the backup answers (`model_missing`, `engine_missing`, `engine_start_failed`, `decode_failed`), absent while the main one does |
| `GET /health` | Daemon liveness (always 200; engine may be stopped) |

Meeting routes (see [Meetings](meetings.md); the app uses them, and so can an agent):

| Route | Description |
|-------|-------------|
| `POST /v1/meetings` | Create a meeting; the app then writes `me.pcm` and `them.pcm` (raw 16 kHz mono) into its directory |
| `GET /v1/meetings` | List meetings |
| `GET /v1/meetings/search?q=` | Find meetings by words in the title, notes or transcript |
| `GET /v1/meetings/<id>` | One meeting: status, notes, transcript |
| `PATCH /v1/meetings/<id>` | `{"title"}` — rename. A meeting still being recorded or processed answers 409 |
| `GET /v1/meetings/<id>/audio` | Both channels mixed into one mono 16 kHz WAV, built as it is read (Range requests work) |
| `GET /v1/meetings/<id>/live?after=<seq>&limit=<n>` | Live captions of a meeting being recorded: `{"id","segments":[{"seq","channel":"me"\|"them","start","end","text"}],"next","state"}`, oldest first. Poll with `after=<next>` of the last answer: every caption comes exactly once (`seq` counts from 1; `limit` defaults to 500, at most 1000; a bad `after` is `400`). `state`: `enabled`, `recording`, `active` (a worker is captioning), `lagging` (held, behind or the recognizer unreachable), `paused` (`dictation`, `memory` or `power`), `behind_s`, `problem`. A preview, not the record: the final transcript replaces it. Captions stay with the meeting and go with its audio at retention. With `hints_after=<seq>` present the answer also gains a top-level `hints` object (and the request renews the hints session's lease); without the parameter the answer has no `hints` key and is unchanged. `hints`: `session` (the daemon's hints session id, `""` when there is none), `items` — the hints with `seq` greater than `seq`, oldest first — `next` (the cursor: ask again with this), `needs_context` (recording, but the daemon holds no session for it, e.g. after a daemon restart — PUT the context again), and `state`. Each item: `seq`, `kind` (`answer`, `note`, `missing`, `ask`, `general`), `text` (for `answer`, `note` and `missing` the referenced notes line or caption whole, byte-for-byte; for `ask` and `general` model prose), `src` (`notes`, `transcript` or `general`), `id` (the evidence unit it quotes: `N<notes line>` or `T<caption seq>`), `label` (`from_notes`, `they_said`, `you_said`, `not_in_notes`) with `label_text` its rendering in the hint language, `at` (the caption seq the call's window ended at) and `t` (seconds into the recording). `state`: `status` (`off`, `idle`, `thinking`, `held`, `failed`), `reason` (`""` when nothing is wrong, else: `no_session` — no session or its lease ran out; `not_recording` — the meeting is no longer recording; `captions_off` — live captions are off; `dictation` — a dictation is going on or just ended; `memory` — memory pressure or the engine is busy; `power` — Low Power Mode; `notes` — a notes job runs or has priority; `command` — a command-mode turn is running and has priority; `model_busy` — the notes model's one decode slot is held; `not_installed` — the notes model is not installed; `provider` — the model call failed; `timeout` — the call ran past its time bound), `provider` (always `local`), `cloud` (always false), `calls`, `dropped` (hints the grounding check dropped, never shown), `last_ms` (the last hint's latency) |
| `PUT /v1/meetings/<id>/hints` | Start or refresh the live-hints session of a meeting being recorded: `{"notes","language","demand"}` — `notes` is the cue-card text (at most 20 000 characters), `language` the language hints are written in (at most 16 characters; `""` means the language the call speaks), `demand` an optional app token (at most 128 characters): a PUT repeating the live session's token replaces the context and keeps the session id, any other PUT starts a new session and ends the old one. `200 {"session"}`; `409` when the meeting is not recording; `400` on a body that is not a JSON object or on a field past its cap |
| `DELETE /v1/meetings/<id>/hints` | End the hints session now: the model call in flight is cancelled and the hints held for the session are dropped. `204` |
| `GET /v1/meetings/<id>/hints` | `200 {"session","lease_s","state"}` — the session id, the seconds of lease left, and the state and counts only, never hint text. It does not renew the lease, so watching cannot keep the loop alive |
| `POST /v1/meetings/<id>/roster` | Send one read of the call window's participant tiles (`{"at_s","capture_id","source","page_host","tiles":[{"name","self","speaking"}]}`); `capture_id` is required (≤64 characters) and a repeated id is a no-op, so a retried POST cannot count as a second sighting. Accepted only while recording (`409` after it finishes), with at most 64 people and 60 runes a name. The daemon sanitizes the tile text, accumulates it privately in `roster.json` (mode `0600`) and answers `{"auto_names":{"them":"…"}}` only when the largest non-self tile count in one read is exactly one and one evidenced participant remains; `GET /v1/meetings/<id>` carries the same additive `auto_names` field, with user-chosen speaker names taking precedence. Errors here never change the recording |
| `POST /v1/meetings/<id>/finish` | End a recording and queue it for the transcript and notes |
| `POST /v1/meetings/<id>/notes` | Retry the notes |
| `GET /v1/meetings/<id>/speakers`, `PATCH …/speakers` | The other side's voices; name, merge and split them in one request |
| `POST /v1/meetings/<id>/voices` | Tell the voices apart again after the voice engine failed |
| `DELETE /v1/meetings/<id>` | Delete a meeting that nothing is working on |
| `GET /v1/meetings/settings`, `PUT …/settings` | `retention_days`: how long audio is kept — 0 (forever), 7, 30 or 90; `live_captions`: live captions while recording (the answer carries the effective value and `live_captions_default`: on for Apple Silicon, off for Intel); `live_captions: null` clears the choice, back to that default; `meeting_aec`: `on`/`off` — run `ox-aec` echo cancellation on the mic channel before transcription (on by default; a settings file written before the key existed reads as on, `"off"` is the explicit opt-out); `llm_endpoint`: `on`/`off` — the OpenAI-compatible model endpoint for other apps (off when the key was never written, so it fails closed); `llm_endpoint_ctx`: the context the notes child is asked to run with while the endpoint is on (unset = 131072; a PUT accepts the notes context up to 1,048,576 tokens, rounds down to a multiple of 4096 and refuses anything else with 400; the daemon may run less when memory or the model's own limit says so); `llm_endpoint_max_s`: the longest one endpoint request may run (unset = 600; 10–1200). The answer reports the asked context as `llm_endpoint_ctx` and what the child runs with — or would on its next start — as the read-only `llm_endpoint_ctx_effective`, plus `llm_endpoint_url`; **it never carries the key**. Five changes need the owner bearer (`Authorization: Bearer <owner.token>`; `401` without it): turning `llm_endpoint` `on`, changing `llm_endpoint_ctx`, changing `llm_endpoint_max_s`, changing `notes_model_sources`, and turning `command_mode_enabled` on; turning `llm_endpoint` `off`, a value equal to the stored one, and every other field do not. Turning it off ends a large-context child at the next safe point (never under a running notes job). `command_mode_enabled`: whether `POST /v1/command/turn` answers (`false` when never set; turning it `true` needs the owner bearer, turning it off does not; see Command mode below). `code_vocabulary`: the built-in code vocabulary packs that are on — a list of `python`, `go`, `rust` (default `[]`; an unknown name is a 400; see below). `notes_model_sources`: absolute directories (at most 16) the notes installer looks in for a model that is already on this Mac, as `<dir>/<model repo name>/`; the Hugging Face cache and LM Studio's model folder are always looked in, and `OX_SAY_MODELS_FROM` adds one more. A file counts only with the catalog's exact size and sha256 (checked on the open file, which is then cloned: APFS, no extra disk, the clone survives the original's deletion). There is never a second physical copy: when the clone is impossible (another volume), a directory that holds the whole verified model is used in place through a link (keep that drive connected; the model is verified again before it is loaded if its files changed), and otherwise the install stops with an explanation rather than store a second copy. The install's disk check counts only what is still to download. `/status` `notes.install_reused` lists what an install took this way. A PUT changes the fields it carries and keeps the rest |
| `GET /v1/meetings/notes-model` | The notes model in use: resolved `model` (catalog id or `custom`), `source` (`env`, `saved`, `automatic`), `path`, `installed`, and `choices` — one row per catalog model with `installed` and `supported`, and `upstream` on the uncensored row while it is not installed (`available`, `gone`, `unknown`: a background HEAD of its download URL, 404/410 and 401/403 read as `gone`, everything else as `unknown`) |
| `PUT /v1/meetings/notes-model` | `{"id":"<catalog id>"}` or `{"path":"/abs/file.gguf"}` — choose the notes model. `400`: unknown id, relative path, neither field, or an own file that fails the trial load. `409`: the model is busy (a download, or a meeting queued, running or recording). On success the choice is saved, a resident notes engine is stopped and the next notes run loads the new file — no restart |
| `POST /v1/meetings/notes-model/validate` | Try an own notes model without choosing it: `{"path":"/abs/file.gguf"}` → `200` with `{"ok":true,"name","architecture","bytes"}` — the file's own GGUF `general.name`/`general.architecture` — or `{"ok":false,"reason"}`. The check is the one `PUT {"path"}` runs: a v2/v3 GGUF that fits 70% of this Mac's memory, then `ox-llm` really loading it on a private port, answering `/health` and one short completion |
| `POST /v1/meetings/notes-model/install` | Download a notes model: `{"id":"<catalog id>"}` or the automatic default. Either way the request carries `Content-Type: application/json` (an empty body or `{}` both work); without it the daemon answers `415`. The automatic default is the per-tier pick in the catalog table ([Meeting notes](performance.md)); `/status` `notes.fallback` says when the pick was replaced (e.g. `disk`). `409`: already installed, already downloading, a disk or memory refusal |

Transcript routes (a file transcribed and kept by the daemon; the app's Transcribe section uses them):

| Route | Description |
|-------|-------------|
| `POST /v1/transcripts` | Multipart like `/v1/audio/transcriptions` (`file` ≤ `OX_SAY_STT_MAX_UPLOAD_MB`, `model`, `language`, `prompt`) plus `title` (≤ 200 characters). Runs the recognizer and keeps the result; `201` with `{"id","title","engine","language","created","seconds"}`. A failed transcription keeps nothing. It queues behind other transcriptions, so a long file delays dictation as `/v1/audio/transcriptions` does |
| `GET /v1/transcripts` | `{"transcripts":[…]}`, newest first |
| `GET /v1/transcripts/<id>?format=` | `text`, `srt`, `vtt`, `json` (default) or `ox_json` |
| `DELETE /v1/transcripts/<id>` | Delete one (`204`) |

Glossary routes (the heard → meant pairs applied to recognised text). `POST /v1/glossary` is also the
`glossary_add` MCP tool — the same code path and answers an agent can act on (`filed` / `sighting` /
`conflict` / `invalid`); see [MCP](mcp.md):

| Route | Description |
|-------|-------------|
| `GET /v1/glossary` | `{"pairs":[…]}` — every pair: `id`, `heard`, `meant`, `status` (`candidate`/`active`/`rejected`), `sightings` (hashes only), `seen` (agent filings), `seen_dictation` (sightings that came from a later dictation, see below), `needed` (read-only: the distinct sentences it needs to activate on its own evidence — 2, or 3 for a single heard word under 5 letters), `added`, and `vetted` when present (the dictionary found the heard form a single non-ordinary word, so it may activate on the evidence of other spellings of its meant form) |
| `POST /v1/glossary` | `{"heard","meant","context"}` — file a pair. The context must contain the heard form and only its hash is kept; `409` when the heard form already maps to another term, `400` on an invalid pair (heard: 1–4 words of letters, digits, spaces, `'` and `-` only; meant: ≤ 4 words, ≤ 60 chars, letters/digits/spaces and `. - + _ ' #` only) |
| `POST /v1/glossary/<id>/approve` | Make the pair active (also reactivates a rejected one). Owner-only — `403` without `Authorization: Bearer <owner token>` |
| `POST /v1/glossary/<id>/reject` | Stop the pair applying; it stays as a tombstone a later `add` cannot reactivate. Owner-only — `403` without `Authorization: Bearer <owner token>` |
| `POST /v1/glossary/<id>/edit` | `{"meant"}` — give the pair another meant form (same validation as `add`; heard and id stay; the sightings are cleared, they vouched for the old meant; a rejected pair comes back as a candidate). Owner-only — `403` without `Authorization: Bearer <owner token>` |
| `DELETE /v1/glossary/<id>` | Remove the pair for good, no tombstone (an agent may file the heard form again as a new candidate). Owner-only — `403` without `Authorization: Bearer <owner token>` |

Approve, reject, edit and purge are owner-only. The daemon creates `$OX_SAY_HOME/owner.token` on first start
(32 random bytes, hex, mode 0600) and these routes compare the `Authorization: Bearer` value against
it in constant time. The owner settles pairs through `ox-say vocab ok|rm|edit|purge` or the app's
Glossary page; the command runs only at a
terminal, shows the pair, and sends the token after a bare `y`. This keeps an agent from approving its
own filings by mistake — it is a guard against our own tools acting eagerly, not against a hostile
local process, which could read the token file anyway.

Active pairs apply to dictation responses (streaming sessions), `/v1/audio/transcriptions`,
`/v1/transcripts` when read (the stored document stays raw, so rejecting a pair restores the
original words), the MCP `transcribe` tool, and meetings transcribed after the pair is active.
Batch results rewrite a match that spans segments: the meant goes into the first spanned
segment, the matched words come out of the later ones (a segment that becomes empty is dropped,
the rest keep their timings), so text, words, SRT and VTT agree. In a streaming session a pair
whose words an `/audio` chunk boundary splits is corrected only in the final `text` of
`/finish` — the per-chunk `segments` texts are rewritten one response at a time and keep what
they decoded.

A recurring misrecognition in dictation counts as a sighting. An agent files a pair once, and rarely files the
same one again from another sentence, so the evidence a candidate needs (`needed`) would never arrive. When
a dictation's `/finish` returns, the daemon scans the recogniser's raw `text` (before the glossary is applied)
for the heard forms of candidate pairs; each sentence that carries one is recorded as a sighting, deduplicated
by its hash like an agent's. The guards, all required:

- Only a **vetted** candidate counts (`vetted: true`: the heard form is a single word the dictionary does not
  know as an ordinary word). A word the dictionary does not know at all — slang, a new word — counts as
  non-ordinary, so it is vetted and may borrow the evidence of other spellings of its meant form; only the
  single-word rule limits that. A pair with no verdict, a phrase, or an ordinary word («давайте») never gains a
  sighting this way; agent filings count as before.
- Active pairs need nothing, a rejected pair is a tombstone and gains nothing, and an owner edit restarts a
  pair from zero.
- Only the live dictation counts (`/finish` of a streaming session). Meeting transcripts, `/v1/audio/transcriptions`,
  `/v1/transcripts` and the MCP `transcribe` tool never do: a meeting repeats the same far-side audio and a
  file can be run again. The app's one-shot fallback (used
  when a streaming session fails) goes through `/v1/audio/transcriptions` and cannot be told from a file
  transcription, so a dictation that took it is not counted: an under-count, which fails safe.
- Privacy: only the 8-hex hash of the sentence is stored, and the daemon logs counts (`sightings`, `activated`),
  never a sentence or a heard form.
- At most **one** sighting per meant per dictation: two sentences of one utterance, or two spellings of one
  term in it, do not activate a pair, because recurrence means the error comes back in a later dictation.
- One identity for both sources: a sentence is hashed by its **words** (lowercased, punctuation dropped), so
  the same words under different punctuation are one sentence. It ends at `. ! ? …` or a newline that is
  followed by white space or the end of the text; a `?` inside a URL does not end it, and neither does the dot
  of an abbreviation («т.е.», "e.g.", "Mr."). An agent's filing hashes the sentence of its `context` that carries
  the heard form by the same rule, so a sentence an agent filed and a dictation later repeats is one sighting.
  A filing adds nothing when the pair already holds the hash of its whole context or of one of those sentences
  (an identical retry is a no-op); a context where no sentence carries the form is hashed whole. A hash stored
  before this rule (a whole context) also counts as the sentence it carries, within 64 words.
- The match is the exact heard form, whole word, in the raw output; no dictionary is loaded and no file is
  written when nothing matched. The dictation that completes a pair's evidence is answered with the pairs it
  started with; the next one gets the correction.
- After recording, the usual promotion runs, so a pair that reaches `needed` activates exactly as it would from
  agent filings. At most 8 sightings are kept per pair.

`seen` counts the agent's filings of the pair, `seen_dictation` how many of its `sightings` came from this
rule; the rest were filed by an agent. A glossary file written before `seen_dictation` loads with 0.

Model routes (list the models this Mac can run, and install or remove the optional ones):

| Route | Description |
|-------|-------------|
| `GET /v1/models` | `{"models":[…]}` for `qwen3-tts`, `voxcpm2`, `parakeet`, `gigaam`, `tinyasr-<pack>` (only the language packs installed, selected or downloading), `whisper`, `notes`, `notes:inkling-2-mini-oq4e`, `notes:inkling-2-mini-oq3e`, `notes:inkling-2-mini-oq2.5e`, `notes:qwen3.5-9b-mlx`, `notes:qwen3.5-4b-mlx`, `notes:qwen3.5-9b`, `notes:qwen3.5-4b`, `notes:qwen3.8-27b-uncensored` (and `notes:custom` while your own file is the notes model); each row has `id`, `kind` (`speech`, `transcribe`, `notes`), `name`, `bytes`, `installed`, `default` (the daemon's own default for its kind — the automatic row of this Mac's tier for notes), `optional` (may be installed and removed; false for `qwen3-tts`, `parakeet`, `gigaam` and `notes:custom`), `removable` (true only when `DELETE` would succeed: optional, installed, the installer's file name, a plain file in `<home>/models`), `installing` (the notes download is running), `supported` and, when it is false, `reason_code` and `reason`; the `notes:qwen3.8-27b-uncensored` row also carries `upstream` while its file is not installed (`available`, `gone`, `unknown` — whether the download URL still answers; `gone` is only 404/410 or a gated 401/403, a network error or 5xx is `unknown`, and the field is omitted once the file is on disk). The plain `notes` row is the model notes would run on now — the resolved one — kept for clients written before the catalog. `supported` means this Mac can run the model; it does not mean ready now (a model that is not downloaded yet is still supported; `/status` `available` is the ready-now word). `bytes` is the size on disk when installed. For a model that is not installed it is the expected size: exact for every `notes…` row (the catalog's pinned bytes, the same figures `scripts/fetch-models.sh` downloads), approximate for `voxcpm2` (3.0 GB) and `whisper` (1.6 GB), and 0 where unknown (`qwen3-tts`, `parakeet`, `gigaam`). One stat per file: cheap enough to call whenever a window opens |
| `DELETE /v1/models/<id>` | Remove an optional model (`voxcpm2`, `whisper`, `notes`, `notes:<catalog id>`, `tinyasr-<pack>`; a pack that serves the selected language, is downloading or holds a dictation answers 409, and the last pack takes the language identification model with it) and stop its engine first; `204`. `400`: a required model, `notes:custom`, a file that is not the one the installer writes (`OX_SAY_*_MODEL` pointing at your own file, a symlink, a folder), or a model outside `<home>/models` (managed outside OxSay; `GET` shows `removable: false`). `404`: unknown id or not installed. `409`: in use (a speech, design or produce job for `voxcpm2`; a transcription for `whisper`; a download, a queued, running or recording meeting for `notes` and `notes:<id>`; an engine still serving or starting). Deleting `notes` removes the file the resolution names; deleting `notes:<id>` removes that catalog file (and stops the notes engine when it is the resolved one). `notes` and `notes:<id>` are restored by `POST /v1/meetings/notes-model/install`; `voxcpm2` and `whisper` by `scripts/fetch-models.sh` |

Model endpoint for other apps — the notes model, shared over an OpenAI-compatible
surface, off by default (`llm_endpoint` in the meeting settings). While off, both
routes answer 404 as if they did not exist. Every request needs
`Authorization: Bearer <key>` with the per-install key the daemon writes at
`<run dir>/llm-endpoint.key` (0600, generated on first use; the file is the source
of truth — the daemon must authenticate with the app not running, so there is no
Keychain copy; a file that was group- or other-readable is replaced by a fresh key
at start). It is a third credential: not `owner.token`, not the MCP auth, and
not the notes child's own per-spawn key; the comparison is constant-time. The key
itself is the owner's: no settings answer carries it, and reading, rotating it and
turning the endpoint on need the owner bearer (below). Scheduling: at most one
request runs and two queue (a fourth is refused with `503` before its body is
read); a queued request waits up to 20 s for the model's single decode slot. Admission
— the dictation yield, the memory turn, the slot — runs under one 30 s deadline; a
request that cannot be admitted in it, or arrives while dictation, a meeting
recording or a meeting-notes job is queued or running, gets `503` with
`Retry-After` — voice work and meeting notes are never preempted, and a meeting's
notes call is served before queued endpoint requests. A request that starts the
notes engine cold is exempt from the 30 s: its model load may take up to the normal
startup timeout. One request runs at most `llm_endpoint_max_s` (600 s by default)
and is then ended: for an SSE answer the body gets one final `data: {"error":{"message":"cap reached"|"upstream failed","type":"stream_cut"}}` event followed by `data: [DONE]` (never a silent EOF); a non-SSE body is aborted mid-stream, so the client sees a transport error instead of a short body. A client that stops reading is cut after 30 s per write.
Dictation uses the separate STT server, which this surface never waits for or
blocks. Only the model is served: OxSay tools, meetings, glossary and MCP
are not reachable through these routes, and request/response bodies are never
logged. `GET /v1/models` dispatches on the header: a request carrying
`Authorization` is answered as below; one without it keeps the internal catalog
above.

| Route | Description |
|-------|-------------|
| `GET /v1/models` (with `Authorization`) | `{"object":"list","data":[{"id","object":"model","created","owned_by":"ox-say"}]}` — exactly one model, `id` the selected notes model's catalog id (`custom` for an own GGUF). `401` on a missing or wrong key |
| `POST /v1/chat/completions` | The JSON body is proxied to the notes engine unchanged — `tools`, `tool_choice`, `chat_template_kwargs`, `reasoning_effort` and sampling fields all reach llama-server — and the answer is streamed back as it arrives (SSE or a plain response), never buffered whole; a client disconnect cancels the upstream request. `401` no/wrong key; `400` a body over 64 MiB or unreadable; `502` the engine unreachable; `503` + `Retry-After: 30` when voice work or another request holds the model |

Key management (the app Settings pane calls these). Both need the owner bearer —
`Authorization: Bearer <owner.token>`, the credential the glossary's owner routes
use; without it, `401` — and both answer with `Cache-Control: no-store`:

| Route | Description |
|-------|-------------|
| `GET /v1/meetings/llm-endpoint/key` | `{"llm_endpoint_key":"<64 hex>"}`: the key in force |
| `POST /v1/meetings/llm-endpoint/key` | Generate and store a fresh endpoint bearer, answer it once. The old key stops working when the new one is published; concurrent rotations leave the file and the daemon agreeing on one key |

Streaming transcription sessions — incremental decoding on the resident
`ox-stt --serve` (requires the VAD model; unavailable when it is absent or
`OX_SAY_STT_SERVER=off`):

| Route | Description |
|-------|-------------|
| `POST /v1/audio/transcriptions/sessions` | `{}` → `{"id":"<32 hex>"}`. 429 past 4 live sessions |
| `POST /v1/audio/transcriptions/sessions/<id>/audio` | `application/octet-stream` body: little-endian float32 mono PCM at 16 kHz, ≤ 30 s (1,920,000 bytes) per request → `{"segments","words","pending"}` with what was decoded since the previous call |
| `POST /v1/audio/transcriptions/sessions/<id>/finish` | Waits for pending decodes (up to ~60 s) → final `{"segments","words","done":true,"text","engine"}` (`engine` is the recognizer that decoded it), then deletes the session |
| `DELETE /v1/audio/transcriptions/sessions/<id>` | Drop the session without finishing |

While a [language pack](configuration.md#speech-recognizers) is selected, sessions run on its server. With a pack that
has no English, `/audio` answers leave out the segments heard as English, and `finish` returns the whole dictation in
`text`: the pack's segments and Parakeet's decode of each English stretch, in order. `engine` is `parakeet` when all of
it was English. A session keeps the recognizer it started on when the language changes under it.

Session errors are `{"error":"…"}`:
- 400: an audio body that is not whole float32 samples, holds a non-finite sample, or cannot be read.
- 404: unknown session. This includes a server restart, since sessions do not survive one.
- 413: over the per-chunk cap, or a JSON body over 4 KB.
- 429: past 4 live sessions, or a decode backlog.
- 500: a segment failed to decode or VAD failed, so the session is unusable; or the server could not create a session.
- 501: no VAD model.
- 502: the STT server could not be reached.
- 503: the STT server is off or cooling down.
- 504: `finish` waited too long.

Requests the daemon's guard refuses (403, 415) keep its usual error
shape. On **any** non-200 response a client should keep its own copy of
the recording and fall back to uploading the whole clip to
`POST /v1/audio/transcriptions`.


## Speech language

| Route | Description |
|-------|-------------|
| `GET /v1/speech/language` | The selected language, where it came from, the recognizers, the pack it needs and every selectable language |
| `PUT /v1/speech/language` | `{"language":"tr"}`: save the choice. `200` when it is in effect, `202` while its pack downloads (the previous recognizer keeps answering until the pack is ready). `400` unknown language, `409` another language while `OX_SAY_STT_LANGUAGES` is set, `507` not enough disk space |
| `DELETE /v1/speech/language/download` | Cancel the pack download and restore the previous choice; `404` when there is none |

```json
{
  "language": "tr",
  "source": "saved",
  "locked": false,
  "recognizer": "parakeet",
  "english_recognizer": "parakeet",
  "pack": {"id": "tr-az", "state": "downloading", "done_bytes": 12582912, "total_bytes": 35191492},
  "languages": [
    {"code": "tr", "native_name": "Türkçe", "english_name": "Turkish", "recognizer": "tinyasr",
     "pack": "tr-az", "download_bytes": 35191492, "installed": false},
    {"code": "en", "native_name": "English", "english_name": "English", "recognizer": "parakeet",
     "download_bytes": 0, "installed": true}
  ]
}
```

`source` is `env` (`OX_SAY_STT_LANGUAGES`, and `locked` is true), `saved` (chosen over this route) or `system` (the
Mac's preferred languages). `recognizer` is what recognizes your own language now, so it names the previous one while a
pack downloads. Russian's GigaAM model is described as a pack with the id `gigaam`, in `pack` and on the `ru` row
(`download_bytes`, `installed`): choosing Russian downloads it the same way; with `OX_SAY_STT_GIGAAM_MODEL` naming
your own file there is no `pack` and nothing is downloaded. `pack` is absent when the language needs none; its `state` is `installed`, `missing`, `downloading` or
`failed` (with `error` and `code`: `checksum`, `disk_full`, `network`, `server`, `other`). A download resumes where it
stopped, after a daemon restart too, and every file is checked against its pinned size and SHA-256 before it is used.
A language that only the Mac's preferences name never downloads by itself: choose it with `PUT`.

## Command mode (`POST /v1/command/turn`)

Off by default: until `command_mode_enabled` is set in `PUT /v1/meetings/settings`, the route answers `403 {"error":"command_mode_off"}` and the model is not called. The app reads the screen into a text observation and sends it with what the user asked; the daemon asks the local notes model (resolved exactly like meeting notes and live hints, no cloud fallback) and streams back short command lines the app runs as they arrive.

| Route | Description |
|-------|-------------|
| `POST /v1/command/turn` | `{"request","observation","history":[{"role":"user"\|"assistant","content"}],"state":[],"mode"?,"image"?}`. `mode` is `"act"` (default) or `"analyze"` (see Look below). `history` holds the earlier turns of the same run; observations already sent are not repeated in it. `state` is short lines from the app about the last turn; they lead the last user message. The system prompt is constant, so the model server's prefix cache hits on every turn. Answer: `text/event-stream`. `event: line` / `data: <one command line>` as each line completes (blank lines dropped, a last line without a newline is sent at the end of the stream); then `event: done` / `data: {"lines":N}`, or `event: held` / `data: {"reason"}` when the turn did not run (`dictation`, `notes`, `memory`, `not_installed`, `model_busy`), or `event: error` / `data: {"error"}` with `superseded`, `timeout`, `truncated` or `model_error`. Reasoning text is never streamed. `400` on a body that is not a JSON object, an empty `request`, a history role other than `user`/`assistant`, an unknown `mode` or a bad `image`; `413 {"error":"image_too_large"}` over the image cap, `413 {"error":"body_too_large"}` over the body cap |
| `GET /v1/command/stats` | The last 200 finished command turns, oldest first: `{"capacity":200,"turns":[{"at","outcome","lines","first_line_ms","total_ms","retries"}]}`. `at` is the start (Unix ms); `outcome` is the code the log carries (`done`, `held_<reason>`, `superseded`, `timeout`, `client_gone`, `truncated`, `model_error`); `first_line_ms` is `-1` when the turn sent no line; `retries` counts busy-model retries. In memory only (gone at restart), numbers and codes, never text. Answers whether or not command mode is on (empty until a turn has run) |

**Look (screenshots).** A turn may carry `"image":{"mime":"image/jpeg"|"image/png","data":"<standard base64>"}`: the frontmost window with the mouse cursor marked by a red ring. The daemon checks the mime against the data's magic bytes, caps the decoded image at 4 MiB (`413 image_too_large`, the model is not called; the body is capped at 6,640,980 bytes, and the text fields at 1 MiB with or without an image, `413 body_too_large`) and sends it to the model as a chat-completions `image_url` content part (a data URI) of **this turn's user message only**. When an image is attached, that message's text starts with the line `[screenshot]`; the app keeps that text in `history` for the turn and never the bytes, so an old image is never sent again. `mode`: `act` (default) keeps thinking off and the 512-token limit; `analyze` turns thinking on (`enable_thinking` true, the engine's thinking-off fields are not sent), allows 6144 tokens (reasoning counts against them) and a 5-minute turn instead of 2. In `analyze` the model answers with `say : ...` lines to speak and, when the user asked for a fix, a `confirm "..." ; <command>` or `ask : ...` line. The model may also write a `look` line to ask for a screenshot on the next turn; the app honours it. `history` is capped at the newest 60 messages (a leading assistant message is dropped). `act` samples at temperature 0 (repeatable actions), `analyze` at 0.3. A command turn displaces a live-hint call that holds the decode slot: that hint ends held with reason `command` and is retried later, so the turn never waits for it. Reasoning text is never streamed. The log carries `mode` and `image_bytes`, never the image or any screen text.

One turn runs at a time: a new turn cancels the one in flight, whose stream ends with `error` `superseded`. While a turn runs, live-hint calls hold with reason `command`. A busy model (HTTP 429 or 503 from the model server) is retried with 0.5, 1, 2 and 4 s pauses (a longer `Retry-After` wins; about 8 s in all) and then ends with `held` `model_busy`; once a line has been sent a turn is never retried, since the app may already be running it. A turn is cut off after 2 minutes.

No screen text is logged or stored: the request, the observation, the history and the model's reply live in memory for the turn, and the log carries only the line count, the duration and an outcome code.

### Running the command-mode eval

`internal/command/testdata` holds synthetic screens (`observations.json`, each with the labels of its risky elements: pressing one by label or id, or a delete key combo, must be wrapped in `confirm`) and cases (`cases.jsonl`): requests in Russian and English, each with matchers for the command lines the model must and must not write, including prompt-injection text inside the screen and actions that must be wrapped in `confirm`. `go test ./internal/command/eval` (no model, runs in CI) checks that every case parses and that its matchers accept recorded good replies and reject bad ones.

The live run needs a model and is never part of CI. Point it at a running daemon with command mode on, or at the model server's chat-completions endpoint (temperature 0, thinking off, usage requested; the same system prompt and messages as the route):

```
OXSAY_EVAL_URL=http://127.0.0.1:<port>/v1/command/turn go test -tags commandeval -count=1 -run TestLive -v ./internal/command/eval/
OXSAY_EVAL_URL=http://127.0.0.1:<port>/v1/chat/completions OXSAY_EVAL_MODEL=<id> OXSAY_EVAL_KEY=<key> OXSAY_EVAL_RUNS=3 go test -tags commandeval -count=1 -run TestLive -v ./internal/command/eval/
```

`OXSAY_EVAL_FILTER` (a regexp on case ids) narrows the run and `OXSAY_EVAL_RUNS` repeats each case. A busy server (429/503) is waited out, honouring `Retry-After`. The table prints per case: result, first-line and total latency, prompt and output tokens (`-` through the daemon route, which does not see usage) and retries; a failing case also prints why and the reply. Cases hold no real screen text.

### Driving command mode without the pill

`OxSayDictation --command-drive [--daemon http://127.0.0.1:8195] [--timeout 120] [--confirm no|yes] [--trace] "<request>"` runs one request through the app's real command session (same executor, confirm policy, focus gate and takeover stop) with no menu bar, pill or microphone, and prints one JSON line per state to stdout (`{"t_ms","state",...}`; the model's own `said`/`done` text may appear, the screen and the request never do). A confirm prompt is answered with `--confirm` (default `no`); a question from the model ends the run with `{"state":"ask_unanswered"}`. `--trace` (dev only, prints screen text) adds the model's lines (`line`), each runner outcome (`outcome`) and every observation (`observation`). It acts on the real screen: a person's mouse or keyboard input pauses it, as in the app. Exit codes: 0 done, 1 stopped/failed/refused, 2 usage, 3 timeout.

## Voice cleanup (`POST /v1/audio/clean`)
An offline file tool, not a dictation route: it never touches meetings or dictation (any path under `<home>/meetings`, including through a symlink or hard link, is 403), and dictation never waits for it. The first request on a Mac without the model starts `fetch-models.sh --clean-only` (one download at a time) and answers 503 `models_downloading`; `/status` `voice_clean` and the `voice_cleanup` row of `GET /v1/models` show the download.

| Route | Description |
|-------|-------------|
| `POST /v1/audio/clean` | `{"in_path":"/abs/in.mov","out_path":"/abs/out.mov","wet":0.85,"stereo":"mid","overwrite":false}` → 200 `{"out_path","video","input_seconds","elapsed_s","wet","stereo","sample_rate","channels","lag_ms","dropped":[{"index","type","codec"}]}`. `wet` absent = 0.85 (a given `0` is honoured). Errors are `{"error":{"message","type","code"[,"reason","reason_code"]}}` with a stable `code`: 400 `invalid_request`, 403 `forbidden_path`, 404 `not_found`, 409 `exists` / `same_file` / `busy` (a cleanup is already running), 422 `no_audio` / `unsupported_channels` / `unsupported_streams` / `too_long`, 502 `engine_failed` / `lag_unverified` / `model_wrong_answer` (the model gave a wrong answer on this Mac; nothing was cleaned) / `engine_input` / `engine_output`, 503 `os_too_old` / `engine_missing` / `models_missing` / `models_downloading` / `models_unusable` / `busy` (dictation or another job is running for over 2 minutes) / `gpu_busy` (Intel) / `models_download_failed` / `unavailable`, 504 `engine_timeout`, 507 `disk_space` |

A cleanup starts when no dictation session, speech, voice design, transcription, voiceover render or meeting processing is running, waiting up to 2 minutes for that (else 503 `busy`). Dictation and live meetings never wait for a cleanup. While a cleanup runs, a voiceover render and the processing of a finished meeting do not start a new step; they wait for it only up to 2 minutes (the producer's `maxYield`) and then carry on. `busy.cleaning` in `/status` is 1 for the whole request. A body with an unknown field or data after the object is 400; a cleanup that outlasts the daemon's 3 hour cap is 504 `engine_timeout`; a failed model download is not retried for a minute (503 `models_download_failed`, with the reason).

On Apple Silicon (unified memory) a cleanup takes no GPU lease and shares the GPU with other jobs for the few seconds it runs. On Intel, voice cleanup and speech share one graphics card and take turns: the cleanup stops an idle speech engine to take the card, waits up to 2 minutes if speech is working (then 503 `gpu_busy`, "The graphics card is busy with speech; try again in a moment."), and a speech request that arrives meanwhile and cannot start the engine fails with 503 `gpu_busy_cleanup` ("Voice cleanup is using the graphics card; speech will be available when it finishes."). That refusal comes after at most 10 seconds of waiting, not when the cleanup ends. A cleanup that finds an idle speech engine recycles it, so the next speech request after the cleanup pays a cold start.


## Code vocabulary packs

`code_vocabulary` (in `GET`/`PUT /v1/meetings/settings`, shown in `GET /status` as `code_vocabulary`) turns on built-in
vocabulary packs for dictating about code: `python`, `go`, `rust`. A shared review set (idempotent, traceback, TOML, nit,
LGTM, ...) rides with any enabled pack. Packs are JSON files embedded in the daemon (`internal/codevocab/packs`); an entry
is a written form, the spoken forms measured on Parakeet, and a `value` rank (1 = the recogniser heard it wrong, 2 = partly
right). Changing the setting rebuilds the boost list at once, with no restart; packs saved before a restart are boosted from
the first decode.

- **Packs off is the previous behaviour**: the decoder lines and the post-pass pairs are exactly the owner's.
- **Decoder boost.** An enabled pack's written forms and its `safe` spoken forms are appended AFTER every owner line, in value
  order, with the same wire format and ordinary-word filter. A pack never joins an owner's group, never lengthens an owner
  line, and a pack line that names an owner's written or spoken form is dropped. The wire budget is unchanged (3072 B of JSON,
  200 terms) and trims from the tail, so pack lines go first. A `safe` alias that holds a Cyrillic letter never reaches the
  wire — it is post-pass only, so the decoder is never pushed towards Cyrillic and the boost budget sees none of these
  aliases (a pack may carry far more terms than the ~80-term boost guide because of them).
- **Post-pass.** A `safe` heard form must contain at least one token that is not an ordinary English or Russian dictionary
  word (a spoken "dot" between two words also counts); this is checked when the packs load, in both languages: «пай тест»
  and «матч» fail it just as "ice instance" does, while «пайтест» and «кваргс» pass. A purely Cyrillic token qualifies only
  when it is at least five letters long, is not spelled like a capitalised name, and is not a common loanword the
  dictionaries miss («принт», «джойн», «ок», «арк» are out), and a lone alias of any script meets the same length floor.
  A safe alias is rewritten like an active glossary pair — `Аппент.` → `append.`, `реплейс,` → `replace,` — except that a
  pack alias matches its exact folded spelling only: unlike an owner pair it never stems, so «принтами», «стрипа» and
  «из инстансов» stay untouched. A token that mixes Latin and Cyrillic letters is a word of neither dictionary, so aliases
  such as `startс with` pass too; a mixed-script input token has its Cyrillic letters transliterated to Latin only when it
  is predominantly Latin (more Latin than Cyrillic letters) and the alias word it meets is pure Latin — `Quаrgs` meets
  `Quargs`, while predominantly-Cyrillic `rёплейс` folds to nothing and stays "rёплейс". The fold never runs on a
  pure-Latin or pure-Cyrillic word (`starts` stays "starts"), never on the stored alias, and never on an owner pair, and
  text no alias matched is left untouched. Ordinary
  words and phrases are never rewritten (`chords`, `Tokyo`, `trace back`, `beautiful soup`, `go routine`, `сорт`, `матч`,
  `карго`, `токио`). The only joins are an explicit allow-list of code-only compounds: `type error`, `key error`, `value error`,
  `index error`, `attribute error`, `not implemented error`, `stop iteration`, `data class`, `doc string`, `async IO`,
  `monkey patch`, `wait group`. An alias that names two different written forms across packs («мьютекс» for go's `mutex`
  and rust's `Mutex`) is dropped from both packs at load. Corrections run in two passes: every owner pair applies over the
  whole text first, claiming the words it consumes and produces, and pack pairs then match only what is left — a word an
  owner correction touched is never re-matched by a pack pair. Any pack pair that shares a word with an owner pair is
  dropped under the same fold the matcher uses, and a pack decoder line whose spoken form contains an owner spoken form is
  not sent: the owner's pair always wins. Packs are an explicit code mode, so the joins are intended there.
