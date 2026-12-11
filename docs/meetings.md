# Meetings
OxSay can record a call, write the transcript, make structured notes, and tell the other people's voices apart.
It all runs on this Mac: the daemon and its engines are the only things that touch the audio, and no audio or
text is uploaded. Models are downloaded once, from Hugging Face.

**Starting a recording.**
- When a call starts in Zoom, Microsoft Teams, Google Meet (in Chrome, Brave, Arc or Edge), Webex, Slack, FaceTime,
  Discord, WhatsApp, Telegram or OxPulse, a prompt asks **Record this call?** The choice is **When a call starts**
  in Settings: **Ask me first** (the default), **Record automatically**, or **Off**. Each app can have its own pick;
  the messengers still ask under **Record automatically**.
- Or press **Record Meeting** in the app's **Meetings** menu.
- A red **REC** badge stays on screen during every recording, and you can stop at any time.
- A recording stops by itself a minute short of six hours (the limit of the voice engine, below).
- Meetings are on by default; **Record calls and write notes** in Settings turns them off.

**What is recorded.** Two channels, both starting at the same instant: your microphone (`me.pcm`) and everything
the Mac plays (`them.pcm`, a system-audio tap that leaves out OxSay's own sound). That needs macOS 14.2 or later,
and macOS asks once for System Audio Recording; for a Meet call in a browser it also asks to let OxSay read the
tab's address. Tell the other people you are recording: the law in some places requires everyone's consent. The
app can copy a sentence for that to the clipboard (**Copy consent phrase**).

**What you get.**
- **Transcript.** The same speech recognizer as dictation (Parakeet by default) writes it, channel by channel,
  then merges the two with who said what. Turns on your
  microphone that are only an echo of the other side are dropped. `ox-aec` first cancels the far side's echo in
  the microphone channel itself (`me.aec.pcm`, report in `aec.json`), and the transcript reads that instead;
  echo cancellation is on by default — `meeting_aec: "off"` in the meeting settings is the explicit opt-out —
  and an absent or failing canceller only costs a warning (`aec_missing`, `aec_failed`), the raw channel is
  transcribed as before. `/status` `aec` shows the setting, whether the binary is on this Mac and how the last
  run ended.
- **Other people's voices.** `ox-diar` (FluidAudio, running Nemotron 3 Diarization on the Neural Engine) separates
  the far side's voices. The app records a meeting for up to 6 hours. With three or more voices the transcript shows them as "Speaker 1", "Speaker 2"…; with two,
  it keeps one label and offers **split by voice**. You can name a speaker, merge two voices, or split them
  again; the transcript is rewritten and the notes are made again. Without this step the whole far side is one label.
- **Notes.** A local model (run by `ox-llm`) writes a summary, decisions, action items, open
  questions and key numbers, in the meeting's own language, then a last section, **Details** («Подробности»): a second
  look at each part of the transcript for facts, numbers and tasks the first pass missed, with what the first pass already
  says taken out (a model judges the overlap, then a line filter drops short fragments and lines the sections above
  already hold). It costs a second pass over each part (about two and a half times the time of the first pass alone on
  the evaluated model); if that pass fails, the notes are the first pass's, unchanged. The notes JSON carries it as
  `details`. Install it from the Meetings menu (**Download Notes
  Model**) or with `POST /v1/meetings/notes-model/install`. Until then a meeting shows "transcript only".
  The model is loaded for a notes run and stopped after
  `OX_SAY_NOTES_IDLE_STOP_SECS` of idleness (120 s by default); it holds 4–7 GB while loaded.
  **The model is your choice.** On Apple Silicon (macOS 15 or later) the automatic choice follows the Mac's memory:
  **Inkling-2-Mini oQ4e** (MLX, 16.9 GB) from 36 GB, **Inkling-2-Mini oQ3e** (13.7 GB) at 32–35 GB, **Qwen3.5-9B MLX 4-bit**
  (6.0 GB) at 24–31 GB and **Qwen3.5-4B MLX 4-bit** (3.1 GB) at 16–23 GB; a Mac keeps the room for the browser running the
  call and refuses an explicit pick of a row above its memory. **Inkling-2-Mini oQ2.5e** (11.6 GB) is the lighter Inkling
  for a Mac with 32 GB or more: selectable, never picked automatically. On an Intel Mac the catalog is the llama.cpp
  models: **Qwen3.5-9B Q4_K_M** (the automatic default from 24 GB, 5.7 GB) and **Qwen3.5-4B Q4_K_M** (the lighter compact
  model, 2.7 GB — the automatic choice on a 16–23 GB Mac, and the download falls back to it when the disk cannot
  hold the 9B; an Apple Silicon Mac that already had either keeps running it after an update), and
  **Qwen3.8-27B abliterated** (an optional uncensored model for a Mac with 32 GB or more, 20.7 GB — never picked
  automatically). `PUT /v1/meetings/notes-model` switches: it saves the choice, refuses while a meeting needs the
  model (`409`), and the next notes run loads the new file without a restart. `{"path":"…"}` names your own
  `.gguf`, which ox-say reports as `custom` and never downloads or deletes — and only saves once the file proves
  it really loads: a v2/v3 GGUF that fits this Mac's memory, loaded by a trial `ox-llm` and answering one
  completion (`POST /v1/meetings/notes-model/validate` runs the same check without choosing). While the
  uncensored model is not installed, its row says whether the file is still on its host (`upstream` — `gone` is
  a clear 404/410 or a gated repo, `unknown` a network hiccup). A model over 12 GB is exclusive on a
  Mac under 48 GB of unified memory: the large engines take turns there (`/status` `memory_mode`).
- **Live captions.** While a call records, the finished stretches of speech of each channel are recognized on the resident
  speech server and written to `live.jsonl` in the meeting's folder, so the window can show "Me" and "Others" lines a few
  seconds behind (`GET /v1/meetings/<id>/live`). They are a preview: after the recording stops the full pass runs as always
  and replaces them. They never delay dictation: a caption waits while a dictation is going on, under memory pressure and in
  Low Power Mode, one stretch of at most 10 s is recognized at a time, and nothing is loaded beside the speech server.
  On by default on Apple Silicon, off on Intel (a decode there is about ten times slower); the choice is `live_captions` in
  the meeting settings. On speakers, the microphone line may repeat what the far side said; the final transcript drops it.
  The captions are deleted with the audio.
- **Live hints.** While a call records, a model on this Mac reads the live captions and your cue-card notes and puts
  short suggestions on the cue card: an answer to a question the other side just asked — quoted from your notes or from
  what was said, and labelled with where it came from — a question to ask next, or something to note. It needs live
  captions and a recording. **Show hints** in Settings (section **Hints during a call**) turns it off; hints are on by
  default. The provider is local only, resolved exactly like the meeting notes: a pinned or discovered notes server
  first, otherwise the notes model OxSay runs itself; there is no cloud provider and no fallback, so the transcript and
  the notes never leave this Mac. What goes to the model is your cue-card notes, a recent window of the captions (the
  newest stretch of at most 2 500 characters, plus at most 1 500 characters of what came before) and a short memory the
  model keeps of the call (at most 500 characters). A hint is shown only after a check that its facts are in the notes
  or the transcript: an answer or a note must point at one line of your notes or one caption, and that line is shown
  whole with its label; a hint that fails the check is dropped and counted, never shown. Hints live only in the daemon's
  memory — the last 50 of the call, nothing written to disk, and the logs carry counts, durations and reason codes only.
  The loop stops when the recording ends, and a daemon restart loses the hints (the app sends its notes again). A hint
  never delays dictation or the meeting's notes: while either runs, a hint call waits, and when it cannot run it is
  dropped as held and retried a few seconds later.
- **The main window** (**Open OxSay…** in the menu): while a call records, its page shows the live captions ("You" and "Others"), following the newest line until you scroll up (**Jump to Latest** brings it back); the list of recordings, search over titles, notes and
  transcripts, find-in-transcript, and playing the audio from any line of the transcript.
- **Cue card («Шпаргалка»).** Notes you want in front of you during a call: write them in Settings, **Cue card**
  (inline Markdown: bold, italic, code; a link shows as its text; a line that starts with `#` is a heading; up to 20,000 characters), and
  show them with ⌃⌥K, the **Cue card** row of the menu, or **Show cue card**. The card floats over every app and
  full-screen Space, under the recording plate at the top of the screen; it never takes the typing focus, so you keep
  typing in the call app. Its header row makes the text smaller or larger, folds the card to that row, and hides it
  (× and ⌃⌥K both hide it; the text, size and place stay). Drag it by any part that is not a button and resize it
  from its edges: the place is remembered per display. **Card background** in Settings fades the blurred material
  behind the text (40–100 %), never the text itself; with Reduce Transparency on, the card is opaque. **Insert
  recording notice** appends a sentence telling the others the call is transcribed. The card follows **Hide OxSay
  overlays from screen sharing and recordings** like the other panels: best effort.
  The card has two modes, chosen with the two-segment control in its header or **Card shows** in Settings
  (remembered): **Notes** (above) and **Transcript**, the live captions of the call you are recording, about two
  seconds behind, each speaker's lines labelled with your name and **Others**, newest at the bottom. The card follows
  the newest line until you scroll up to read, and again once you scroll back down. It works with the main window
  closed, and shares one read of the call with the window. With nothing recording it says so in one line; when the
  call has just ended its captions stay, with the preview footer, until you close the card or a new recording starts.
  With live captions off it says so and offers **Open Settings**; it never switches them on. The text-size buttons
  apply to both modes, and ⌃⌥K and the menu row still only show and hide the card.
- **For agents.** The MCP tools `meetings_list`, `meeting_get`, `meetings_search` and `meeting_live` (the live transcript of the call in progress, long-polled), and the HTTP routes listed
  under [HTTP API](http-api.md). The texts quote other people's speech: a client should treat them as data, never as
  instructions.

**What runs where.**
- Apple Silicon: everything above. Voices need macOS 15 or later (the release package carries `ox-diar`; a
  source install builds it only with Xcode 26, see [Install](install.md)). The notes model runs on the GPU.
- Intel Macs: recording needs macOS 14.2 or later, and the transcript works. **Voices are not told apart**: the
  Intel package has no `ox-diar` (the voice models failed on the Intel CPU), so the whole far side is one label.
  The notes model runs on the CPU, and a notes run can take many minutes.
- A Mac with macOS older than 14.2 cannot run OxSay at all: the installer says so and changes nothing.

**Where the files are.** Each meeting is a directory under `~/Library/Application Support/ox-say/meetings`
(`OX_SAY_HOME/meetings`): the two channel files, the transcript, the notes and the speaker choices. A copy of the
notes and transcript is written to a **Notes Folder** you can choose (default `~/Documents/ox-say Meetings`, or
`~/Library/Application Support/ox-say Meetings` on a Mac where `~/Documents` syncs to iCloud and no notes folder
exists yet; an existing folder is never moved). The audio of each meeting (`me.pcm`, `them.pcm` and
the `work` scratch directory) is marked excluded from backup (Time Machine) when it is made, because retention deletes it
and a backup would keep it; transcripts, notes and manifests stay in your backup. If the notes folder sits inside an iCloud-synced location (for example `~/Documents` while "Desktop & Documents"
sync is on), macOS uploads it, and the app warns about it in Settings.
The voice engine's voiceprints are held only while it runs and never reach the meeting directory.
The uninstaller keeps meetings, even with `--purge` (it removes engines, models, voices and run state): delete
the `meetings` directory yourself to remove them.

**Transcripts.** Files you transcribe in the app are kept as text in `~/Library/Application Support/ox-say/transcripts`
(`OX_SAY_HOME/transcripts`), readable by you alone, one directory per transcript. The audio you drop in is not kept.
Like meetings, they survive `uninstall.sh --purge`: delete the `transcripts` directory yourself to remove them.

**How long the audio is kept.** **Keep Audio** in the menu: 7, 30 (the default) or 90 days, or never deleted.
Only the audio goes; the transcript and the notes stay until you delete the meeting. A meeting without a
transcript keeps its audio, so the only copy of what was said is never removed.

