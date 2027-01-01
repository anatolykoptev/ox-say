# Configuration
Environment variables (flags on `serve` override them):

| Variable | Default | Notes |
|----------|---------|-------|
| `OX_SAY_HOME` | `~/Library/Application Support/ox-say` | Engine, models, voices, run dir |
| `OX_SAY_ADDR` | `127.0.0.1:8094` | Daemon listen address; loopback only, refused otherwise |
| `OX_SAY_ENGINE_PORT` | `8095` | Loopback port for the engine child (see [Engine ports](#engine-ports)) |
| `OX_SAY_ENGINE_BIN` | `<engine dir>/tts-server` | |
| `OX_SAY_MODEL` | `$OX_SAY_HOME/models/qwen-talker-0.6b-base-Q8_0.gguf` | |
| `OX_SAY_CODEC` | `$OX_SAY_HOME/models/qwen-tokenizer-12hz-F32.gguf` | |
| `OX_SAY_MAX_BATCH` | `2` | |
| `OX_SAY_TTS_MODEL` | `qwen3-tts` | Engine for a speech request that names no model and whose voice has no preference: `qwen3-tts` or `voxcpm2` |
| `OX_SAY_VOXCPM2_BIN` | `<engine dir>/audiocpp_server` | The VoxCPM2 engine (audio.cpp's server); Apple Silicon only |
| `OX_SAY_VOXCPM2_MODEL` | `$OX_SAY_HOME/models/voxcpm2-q8_0.gguf` | VoxCPM2 weights (`OX_SAY_WITH_VOXCPM2=1` fetch) |
| `OX_SAY_VOXCPM2_PORT` | `8097` | Loopback port the VoxCPM2 child binds (see [Engine ports](#engine-ports)) |
| `OX_SAY_NOTES_BIN` | `<engine dir>/ox-llm` | The meeting-notes engine (llama.cpp's llama-server); on the GPU with unified memory (Apple Silicon), on the CPU otherwise |
| `OX_SAY_NOTES_MODEL` | unset (the catalog decides) | The operator's notes-model pin: an absolute path to a `.gguf`, written by the installer. It wins over the user's saved choice in every case. A file name the catalog knows (`Qwen3.5-9B-Q4_K_M.gguf`, `Qwen3.5-4B-Q4_K_M.gguf`, `Huihui-Qwen3.8-27B-abliterated-UD-Q5_K_XL.gguf`), or an MLX model folder the catalog knows (`Inkling-2-Mini-oQ4e-mtp`, `Inkling-2-Mini-oQ3e-mtp`, `Inkling-2-Mini-oQ2.5e-mtp`, `Qwen3.5-9B-MLX-4bit`, `Qwen3.5-4B-MLX-4bit`), pins that model; any other path is the user's own file — reported as `custom`, never downloaded over and never deleted by ox-say. Unset, the model is the saved choice or the automatic pick (see [Meetings](meetings.md)) |
| `OX_SAY_NOTES_PORT` | `8098` | Loopback port the notes engine binds (see [Engine ports](#engine-ports)) |
| `OX_SAY_NOTES_URL` | unset | The base URL of a notes model server already running on this Mac — loopback only (`127.0.0.1`, `::1`, `localhost`), without a path or query, refused otherwise. Set, notes calls go to that server and no child is spawned beside it; it needs `OX_SAY_NOTES_MODEL_ID` |
| `OX_SAY_NOTES_MODEL_ID` | unset | The model id `OX_SAY_NOTES_URL` serves. Required with the URL: the daemon never asks a pinned server for a model of its own choosing |
| `OX_SAY_NOTES_KEY_FILE` | unset | A file holding `OX_SAY_NOTES_URL`'s bearer token, read per call. Optional: a server without auth needs none |
| `OX_SAY_MODELS_FROM` | unset | One more directory the notes installer looks in for a model that is already on this Mac, as `<dir>/<model repo name>/` (beside the Hugging Face cache, LM Studio and the `notes_model_sources` setting). A file is used only with the catalog's exact size and sha256, cloned in on APFS instead of downloaded (never copied: from another drive a whole model is used in place) |
| `OX_SAY_COMMAND_URL` | unset | The base URL of the model server voice command turns (`POST /v1/command/turn`) call, apart from the notes model — a small local model, or a cloud model reached through a loopback gateway. Same rules as `OX_SAY_NOTES_URL` (loopback only, no path); needs `OX_SAY_COMMAND_MODEL_ID`. Unset, command turns use the notes model. A command server of its own is not held by dictation in flight, memory pressure, Low Power Mode or a running notes job, and does not wait for the notes request slot; pointing it at the notes URL itself keeps all of those, and then `OX_SAY_COMMAND_MODEL_ID` is ignored: the notes model answers |
| `OX_SAY_COMMAND_MODEL_ID` | unset | The model id `OX_SAY_COMMAND_URL` serves. Required with the URL. A comma-separated list is an ordered fallback: when a model answers 429/503 or refuses the connection before the turn's first line, the same turn goes to the next one at once; when every model is busy the turn waits and retries within the usual busy budget |
| `OX_SAY_COMMAND_KEY_FILE` | unset | A file holding `OX_SAY_COMMAND_URL`'s bearer token, read per call. Optional |
| `OX_SAY_NOTES_IDLE_STOP_SECS` | `120` | Stop the notes engine after N s idle |
| `OX_SAY_ASSUME_MEMORY_GB` | unset | Test and diagnostic knob. Makes the daemon decide as if the Mac had N GB for ONE thing: whether the large engines (fast voice, studio voice, notes model) take turns, which they do on Apple Silicon below 24 GB (`/status` `memory_mode` is `one_large_engine`, otherwise `shared`). It does not change the memory gates: the studio voice and the notes model still read the real memory. Use it to exercise the turn-taking on a bigger Mac |
| `OX_SAY_DIAR_BIN` | `<engine dir>/ox-diar` | The speaker diarization engine (meeting voices; Nemotron 3 Diarization on the Neural Engine); Apple Silicon, macOS 15 or later. A Mac whose model set is not fetched keeps one far-side label (`models_missing`) until `scripts/fetch-models.sh` has run. Calls up to 6 hours are separated; a longer recording keeps one far-side label. `OX_SAY_DIAR_ENGINE`, which used to pick the pyannote pipeline, is gone: an old value in a LaunchAgent is ignored, and the next install drops it |
| `OX_SAY_CLEAN_BIN` | `<engine dir>/ox-clean` | The voice-cleanup engine (MossFormer2 on Core ML); its model set (131 MB) is downloaded on first use |
| `OX_SAY_AEC_BIN` | `<engine dir>/ox-aec` | The meeting echo canceller (WebRTC AEC3), run on the microphone channel before transcription; the `meeting_aec` setting is on by default and only an explicit `"off"` skips it. A Mac without the binary transcribes the raw channel and the meeting carries `aec_missing` |
| `OX_SAY_IDLE_STOP_SECS` | `300` | Stop the idle engine after N s; 0 = never |
| `OX_SAY_STARTUP_TIMEOUT_SECS` | `180` | Covers the first-start Metal shader compile |
| `OX_SAY_LANG` | empty | Default language; empty = engine auto-detect |
| `OX_SAY_SEED` | empty | Default seed (0 to 4294967295) for a speech request that passes none, so the voice stays the same between requests; a `seed` in the request wins; empty = every request draws its own |
| `OX_SAY_ENGINE_LOG_DIR` | `~/Library/Logs/ox-say` | Child stdout/stderr go to `engine.log` here |
| `OX_SAY_CACHE_DIR` | `~/Library/Caches/ox-say` | Default output dir for `speak` |
| `OX_SAY_PRODUCE_OUT_DIR` | `~/Movies/ox-say` | Where `produce` publishes a finished voiceover when the request names no `out_path` (provisional default, pending the owner) |
| `OX_SAY_STT_BIN` | `<engine dir>/ox-stt` | Speech-to-text binary |
| `OX_SAY_STT_MODEL` | `$OX_SAY_HOME/models/ggml-parakeet-ultra-q8_0.bin` | Parakeet weights. `ggml-parakeet-ultra-f16.bin` in the same folder is the optional unquantised build (1.26 GB, about twice as slow per clip, slightly lower WER on accented English); see [the f16 weights](#parakeet-ultra-f16) below |
| `OX_SAY_STT_LANGUAGES` | the Mac's preferred languages | Your languages, comma separated (`ru,en`); picks the [speech recognizer](#speech-recognizers) and locks the choice made over the API |
| `OX_SAY_STT_PACK_BIN` | `<engine dir>/ox-tinyasr` | Speech-to-text binary for the TinyASR language packs |
| `OX_SAY_STT_PACK_PORT` | `8099` | Loopback port of the resident server of the selected language pack; see [Engine ports](#engine-ports) |
| `OX_SAY_STT_GIGAAM_BIN` | `<engine dir>/ox-gigaam` | Speech-to-text binary for GigaAM |
| `OX_SAY_STT_GIGAAM_MODEL` | `$OX_SAY_HOME/models/gigaam-v4-e2e-rnnt-Q8_0.gguf` | GigaAM weights (the installer fetches them when Russian is among your languages, `fetch-models.sh --with-gigaam`; choosing Russian over [`/v1/speech/language`](http-api.md#speech-language) downloads them too, unless this names a file of your own) |
| `OX_SAY_STT_VAD_MODEL` | `$OX_SAY_HOME/models/ggml-silero-v5.1.2.bin` | Silero VAD model; enables the streaming session routes when present at STT-server spawn |
| `OX_SAY_STT_WHISPER_MODEL` | `$OX_SAY_HOME/models/ggml-large-v3-turbo.bin` | Whisper weights (`--with-whisper` fetch) |
| `OX_SAY_STT_GPU` | `auto` | CLI device under the shared GPU lease: `auto` = GPU only for audio ≤ 5 min while the lease is free (TTS engine down, no GPU run in flight), else CPU (-ng); `on` = GPU whenever the lease is free, any length, else CPU (never waits); `off` forces CPU. With a discrete card the resident server is always CPU-only; with unified memory `auto`/`on` put the server and the CLI on the GPU and `off` puts both on the CPU |
| `OX_SAY_GPU_MEMORY` | `auto` | `auto` = `unified` on Apple Silicon, `discrete` elsewhere. `unified`: TTS and STT share the GPU with no lease. `discrete`: the GPU lease and the CPU-only resident STT server described above |
| `OX_SAY_STT_TIMEOUT_SECS` | `600` | Fixed part of the per-transcription budget: it bounds the HTTP upload and the ffmpeg conversion, and the engine run gets this base plus k×audio duration (k ≈ 0.5 s/s parakeet, 3 s/s whisper — ≥3× the measured CPU rates, GPU runs reuse them). An explicit value is a floor, not a hard cap. At most 86400 |
| `OX_SAY_STT_MAX_UPLOAD_MB` | `200` | `file` part cap on the transcriptions route |
| `OX_SAY_STT_MAX_AUDIO_SECS` | `14400` | Longer audio is refused with 400, not cut (a small compressed upload can expand to hours of PCM). At most 86400 |
| `OX_SAY_STT_SERVER` | `on` | Resident `ox-stt --serve` for parakeet clips ≤ 300 s; `off` = per-call CLI only |
| `OX_SAY_STT_PORT` | `8096` | Loopback port the STT server binds (see [Engine ports](#engine-ports)) |
| `OX_SAY_STT_IDLE_STOP_SECS` | `600` | Stop the STT server after N s idle; its idle cost is RAM, not VRAM |
| `OX_SAY_STT_BOOST_ALPHA` | `1.5` | Decoder boost of the active glossary terms (0-100; `0` turns it off) |

`<engine dir>` is the directory of the running daemon when it sits in an app
bundle's `Contents/Helpers`, so the engines travel with the daemon and share
its version; anywhere else it is `$OX_SAY_HOME/engine`. A user-set
`OX_SAY_ENGINE_BIN`, `OX_SAY_STT_BIN`, `OX_SAY_VOXCPM2_BIN`,
`OX_SAY_NOTES_BIN` or `OX_SAY_DIAR_BIN` overrides that for one engine and
defeats the co-versioning, and the installer carries such a variable over from
the installed agent. `GET /status` shows the path each engine resolved to
under `config` (`engine_bin`, `stt_bin`, `voxcpm2_bin`, `notes_bin`,
`diar_bin`).

Before OxSay spawns its own notes model, it looks for a model server that is
already running on this Mac and uses it: an oMLX owned by the same user, whose
executable path names oMLX and that listens on a loopback port, and whose
`settings.json` port is one of its listening ports. The call names the server's
`default_model` when that model is already **loaded**, else the first loaded
model — asking the server for a model it has not loaded would evict the user's —
or its `default_model` with nothing loaded. The process find is cached for 30 s,
while `/api/status` is re-read for every notes call so an evicted model is never
named again; a failure that says the server is gone discovers again.
`OX_SAY_NOTES_URL` pins one server explicitly instead (with
`OX_SAY_NOTES_MODEL_ID` and the optional
`OX_SAY_NOTES_KEY_FILE`). `/status` reports `notes.engine` as `external` with
the model id once such a server is pinned or discovered. With neither, the
daemon spawns its own child as before — never beside a model that is already
loaded.

## Engine ports

The five engines the daemon starts (speech `OX_SAY_ENGINE_PORT`, STT `OX_SAY_STT_PORT`, language pack
`OX_SAY_STT_PACK_PORT`, VoxCPM2 `OX_SAY_VOXCPM2_PORT`, notes `OX_SAY_NOTES_PORT`) follow one rule, applied each time an engine starts:

- **Port variable not set:** the default is used while it is free. When another program listens on it, the
  engine takes a free loopback port instead. The same happens when `OX_SAY_ADDR` uses the speech engine's
  default port, or another OxSay listener uses the notes default port. The daemon logs
  both ports, and the engine's `base_url` in `/status` names the one in use. The `config` block of
  `/status` keeps the configured number.
- **Port variable set:** the engine does not move. Taken, its start fails with `port N is in use by another
  process` (notes also report `port_blocked`).
- Some collisions stop the daemon at startup instead: the STT port equal to the speech engine port or the
  daemon's port; the VoxCPM2 port equal to the speech, STT or daemon port; a set notes port equal to any of
  those four. The first two count defaults, so for example `OX_SAY_ENGINE_PORT=8097` is refused.
- Nothing is sent to a listener until the daemon has seen that it is the engine it just started.

## Floating panels

The app draws three panels over other apps: the meeting plate (the recording clock and the record prompt), the
dictation pill, and the cue card (see [Meetings](meetings.md)). All three float over full-screen Spaces, never take
the typing focus, and follow **Hide OxSay overlays from screen sharing and recordings** (Settings, General; app
default `hideOverlaysFromShare`, on): best effort, since macOS 15.4 and later may still capture them. The cue card
keeps its state in the app's defaults: `cuecard.text` (the notes), `cuecard.textStep` (0–3: 13, 15, 17 or 20 pt),
`cuecard.backgroundAlpha` (0.4–1, the material behind the text), `cuecard.mode` (`notes` or `transcript`: what the card
shows; absent means `notes`) and `cuecard.frames` (its frame per display).

## Meeting settings file

The Settings pane and `PUT /v1/meetings/settings` write
`$OX_SAY_HOME/meetings/settings.json`. Keys that matter to the model endpoint:

| Key | Default | Notes |
|-----|---------|-------|
| `llm_endpoint` | unset = `off` | `on` serves the notes model to other apps at `http://<OX_SAY_ADDR>/v1` (OpenAI-compatible: `GET /v1/models`, `POST /v1/chat/completions`). While unset or `off` both routes answer 404 |
| `llm_endpoint_ctx` | unset = `131072` | Context the notes child is asked to run with while the endpoint is on: from the meeting-notes context to 1,048,576 tokens, stored rounded down to a multiple of 4096. When the asked value does not fit memory (the KV size is estimated from the model's own GGUF geometry) or the model's own limit, the daemon uses the largest multiple of 4096 that does and reports the effective value in `/status` (`llm_endpoint.context`) and the settings answer (`llm_endpoint_ctx_effective`) |
| `llm_endpoint_max_s` | unset = `600` | The longest one endpoint request may run, 10–1200 s; a stream that reaches it is ended cleanly |

The endpoint bearer is not in this file: it is generated per install at
`$OX_SAY_HOME/run/llm-endpoint.key` (mode 0600, the file is the source of truth —
the daemon authenticates without the app, so there is no Keychain copy), shown in
Settings and read and rotated through `GET`/`POST /v1/meetings/llm-endpoint/key`, which need the
owner token (`owner.token`) like turning the endpoint on does.


## Speech recognizers

| Your language | Main recognizer | Backup | English speech |
|---|---|---|---|
| Russian | GigaAM-v4 (Q8_0, `ox-gigaam`) | Parakeet | GigaAM |
| English, or another of Parakeet's 25 languages (Ukrainian included) | Parakeet (`ox-stt`) | none | Parakeet |
| any other language with a TinyASR pack | TinyASR (`ox-tinyasr`) | none | the pack, or Parakeet when the pack has no English |

The language is `OX_SAY_STT_LANGUAGES` when set, else the one chosen in **Settings** or over
[`PUT /v1/speech/language`](http-api.md#speech-language), else the Mac's preferred languages (System Settings,
Language & Region): the first one other than English. GigaAM knows Russian and English only, so the preferences pick
it only when none of Parakeet's other languages is listed (`uk,ru`, `ru,de` and `en,de,ru` stay on Parakeet, which has
Russian too): an update never takes away a language that worked before. Choosing Russian picks GigaAM. A `OX_SAY_STT_MODEL` you set
keeps meaning "this Parakeet file, no switching" while the language comes from the Mac's preferences; a language you
name, in the setting or over the API, overrides it, and the file is then Parakeet's part.

GigaAM's backup answers the same request when its model or binary is missing, its engine does not start or a decode
fails; it is loaded only then. `GET /status` shows which one answered and why, every result names it in `engine`
(`ox_json`, the MCP tool), and the daemon log says each cause once. GigaAM takes no glossary term boosting; the
glossary's text replacements still apply. That includes code-vocabulary packs: whatever in a pack relies on the
decoder boost does nothing with GigaAM, while its `safe` and fused-identifier spoken forms are still replaced in the
text. It does not report word probabilities (`p` is 0).

On its own GigaAM writes a word for a few seconds of room noise, a key click or hum. A live session is not
affected: its voice activity detector cuts the noise away. A one-shot clip of up to 30 s is answered with empty
text only when that detector (`OX_SAY_STT_VAD_MODEL`) hears no speech in it and a decode of the clip after two
seconds of silence writes nothing. Some key clicks and hum still produce a word. Without the detector's model every
clip is decoded as it is.

A language pack has no backup: Parakeet writes nonsense in the languages it does not know, so a missing or failing
pack is an error. A language pack is downloaded only when its language is chosen over the API; until then a Mac set to
that language keeps Parakeet, and `/status` and the API say that the language needs a pack. Packs take no glossary
term boosting.

A pack that identifies languages (every pack but `uz`) runs only on the resident server, which needs the voice activity
model: it is what tells the languages of one recording apart. There is no per-call fallback for it, so with
`OX_SAY_STT_SERVER=off`, without the VAD model or with a failing server the request fails instead of returning a
transcript in one language. A recording over 30 minutes is sent in 30-minute pieces.

The installer downloads GigaAM (255 MB) when the settings select it. If that download fails the install goes on,
Parakeet answers and `/status` reports `fallback: model_missing`; the next install or update tries again, and so does
choosing Russian in **Settings** or over the API, which downloads the file itself and resumes after a restart.

### English speech on a language pack

The pack recognizes its own language; a language identification model downloaded with it (all packs but `uz`) marks
English speech, which goes to the pack itself when it includes English and to Parakeet otherwise. Limits:

- English shorter than about 1 s is taken for the other language about a third of the time.
- A dictation, a file and a meeting are judged per spoken segment: each English stretch goes to Parakeet and the rest
  keeps the pack's text. If Parakeet fails on a stretch, the request fails rather than returning text with a gap. An
  engine answer with no language on its segments is judged once for the whole recording.
- The daemon keeps up to 10 minutes of its audio; a longer one with English
  in it fails at finish, and the client transcribes the recording as a file.
- While a dictation runs, its English segments are not previewed; they appear in the final text.

## Parakeet-ultra f16

The default speech-to-text weights are parakeet-ultra q8_0 (669 MB). The f16 file of the same model (1.26 GB) is
slightly more accurate on Russian-accented English on our synthetic set: WER 16.53% → 15.67%, a paired bootstrap
difference of −0.86 points (95% interval −1.57 to −0.26). Native English and Russian are unchanged, and it is about
twice as slow per clip. To use it, point `OX_SAY_STT_MODEL` at the file when you run the installer:

```sh
OX_SAY_STT_MODEL="$HOME/Library/Application Support/ox-say/models/ggml-parakeet-ultra-f16.bin" sh get.sh
```

(from a checkout, `scripts/install.sh` in place of `sh get.sh`; through the pipe form of the installer, put the variable
in front of the `sh`). The installer fetches and SHA-256 verifies the file first, then writes the setting into the
LaunchAgent and restarts the daemon, so the daemon never points at a file that is not there. Because the setting
carries over, every later update keeps the f16 file verified in place. The q8_0 file is always fetched as well: it is
the default and the fallback. `scripts/fetch-models.sh --with-parakeet-f16` fetches the f16 file on its own.

To go back to the default, drop the setting with an empty value: `OX_SAY_STT_MODEL= sh get.sh`. The f16 file stays on
disk, and an update no longer touches it; delete it to free the space.
