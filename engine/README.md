# Engine

`build.sh` clones qwentts.cpp at the commit in `pins.env`, checks that its
ggml submodule is at the recorded commit, applies the patches below and
builds a static `tts-server`.

The pinned ggml commit is fetched from our fork (`GGML_REPO`,
anatolykoptev/ggml2), not upstream `ServeurpersoCom/ggml`: upstream
force-pushes `master` on every fork sync, which orphans the pinned commit for
GitHub's gc. The fork keeps it reachable via tag `ox-say-pin-<first 7 of the
commit>`; `build.sh` fails before the submodule fetch when that tag is absent
or points elsewhere, so bumping `GGML_COMMIT` starts with pushing the tag to
the fork.

## Metal shaders: precompiled libraries, embedded fallback

Every engine binary always embeds the Metal sources
(`GGML_METAL_EMBED_LIBRARY=ON`): a missing, stale or corrupt metallib can
never stop an engine. When the Metal toolchain works, the build additionally
compiles the same kernels ahead of time: a second, cheap configure of the
same patched ggml tree with `GGML_METAL_EMBED_LIBRARY=OFF` builds only the
`ggml-metal-lib` target, and its `default.metallib` is copied to `out/` under
the binary's own name — `tts-server.metallib`, `ox-stt.metallib`,
`ox-align.metallib`, `ox-llm.metallib` and, on arm64 with VoxCPM2,
`audiocpp_server.metallib`.
`GGML_METAL_MACOSX_VERSION_MIN=14.0` pins the ordinary library's AIR target:
it carries the bf16 kernels (`GGML_METAL_HAS_BF16`, patch `0005`,
`audiocpp/0004`, `llamacpp/0001`), which need Metal language 3.1 — the runtime source compile
defines the macro on every bfloat-capable device, so the precompiled library
must match or a bf16 op aborts on a missing function (`kernels/common.h`
`#undef`s the macro below Metal 3.1). The 14.0 floor is the library's, not
the app's: the engines' own deployment target stays 13.3 — a lower minimum
on a library is harmless, and raising it would rebuild ggml with different
code paths (the app's floor is 14.2; below the library's target the patched
ggml skips it and compiles the embedded sources instead). A macOS 26 SDK also
emits `<bin>-tensor.metallib`, the Metal4 kernel library, which
intentionally keeps its macOS 26 target (patch `0004`, `llamacpp/0001`).

The engines are built against different ggml trees whose kernel sources
differ, so one shared `default.metallib` cannot serve them all — each probes
`<argv[0] basename>.metallib` next to the binary, uses it only when it loads,
and otherwise falls back to the embedded source, compiling in-process on
first run (patch `0003`, `audiocpp/0003`, `llamacpp/0001`). The library is also refused on
macOS older than 14.0, where its AIR target cannot load, and on a
bfloat-capable device when `kernel_get_rows_bf16` is missing from its
function list — a library built without the bf16 define (a dev build, a flag
regression) falls back instead of aborting on the first bf16 op. Each
failure logs one line and is never fatal.

The toolchain check compiles and links a trivial kernel
(`xcrun -sdk macosx metal -c` + `metallib`), because on Xcode 26 `xcrun -f
metal` resolves a stub while the toolchain itself is a separate component
(`xcodebuild -downloadComponent MetalToolchain`). When the probe fails the
metallib build is skipped, says so on one line, and the engines still embed
their sources. `OX_SAY_METAL_EMBED=1` skips the metallib build even when the
toolchain is present (A/B tests).

## ox-aec (meeting echo cancellation)

A one-shot CLI that removes speaker echo from a meeting's microphone channel before
transcription: `ox-aec --capture me.pcm --render them.pcm --out me.aec.pcm [--report report.json]`.
Both inputs are raw s16le mono 16 kHz on one timeline; the output stays on the capture timeline —
same length, same index = same instant — with any unprocessed capture tail passed through.

It is the only engine not built with CMake: `build.sh` runs freedesktop's
webrtc-audio-processing (`WEBRTC_APM_*` pins) through its own Meson build —
`--default-library=static`, abseil forced to the bundled wrap subproject
(`--wrap-mode=forcefallback`, otherwise pkg-config picks a shared system abseil) — and links the
single `libwebrtc-audio-processing-2.a` it produces. Inside, `lag.h` estimates the render↔capture
lag per 10 s window by cross-correlation over voiced render (search ±500 ms), the capture is fed
to `ProcessStream` shifted so the render leads the echo by 15 ms (`set_stream_delay_ms` gets that
margin), and AEC3 does the cancellation at 160-sample frames. A wholly silent render copies the
capture through and the report says `"skipped":"no_render"`. `lag_test.cpp` runs in the engine
gate like the other pure-C++17 header tests; `test_cli.py` is the end-to-end fixture (synthetic
echo, ERLE assertions) and needs the built binary.

## ox-diar (speaker diarization)

A one-shot CLI that tells the voices of one recording apart: `ox-diar <pcm16k-mono-s16le> <out.json> --models DIR`,
where the input is a meeting's raw channel file (the format of `them.pcm`) and DIR holds the two model sets
`scripts/fetch-models.sh --diar-only` lays out: `nemotron-3-diarization/` (who speaks when) and `speaker-diarization/`
(pyannote community-1's WeSpeaker embedding model, 22 MB, CC-BY-4.0; only its embedding and FBank models run). Both are
required (exit 3 without either).
It is a Swift package (`engine/diar`) on FluidAudio 0.18.0 (pinned with `exact:` and a committed `Package.resolved`).
The model is Nemotron 3 Diarization (fast128) on Core ML: `.cpuAndNeuralEngine` on Apple Silicon, so the GPU
stays free for Parakeet (`probe_gpu.sh` proves it; `OX_DIAR_COMPUTE_UNITS=cpuOnly` can lower the units, for a machine
without a Neural Engine such as the CI runner, and never raises them). Its probabilities become an exclusive timeline,
and same-voice segments less than 1.5 s apart are merged. Nemotron has 8 output slots, so on a meeting of more than 8
people a slot is shared; when all 8 slots are in use (each holds at least 2 s and 3 % of the meeting's speech), the speaker-embedding step (`OxDiarCore/SlotSplit.swift` over our package [swift-slot-recluster](https://github.com/anatolykoptev/swift-slot-recluster), the rules of
eDIAR, arXiv 2611.18529, Apache-2.0) embeds the timeline's segments and splits each slot by spherical k-means into the
voices it holds, and every speaker of the answer carries its centroid `embedding` (the voiceprint `Decide`'s cosine join
reads). A meeting that fits the slots is never split, but two slots whose voiceprints match (cosine 0.7 or more) are still
merged into one voice, on every meeting. If the embedding step fails, the answer keeps Nemotron's own labels with no
embeddings (`timing_s.split_skipped`). The recording is mapped read-only and fed in 30 s chunks, so memory stays flat with the
length of the call (about 100 MB at 6 hours) and a call of up to 6 hours is accepted. The first run on a Mac, and the
first after a macOS update, compiles the model for the Neural Engine (tens of seconds; the cache is
`~/Library/Caches/ox-diar`), which the daemon's 5 minute floor on one run covers. `--engine nemotron` is
accepted and means nothing (an older daemon passes it); any other engine, the removed pyannote pipeline included, is a
usage error. There is no Intel build:
the models failed on `.cpuOnly` on the Intel CI runner (the smoke of plan Task 20a), so the x86_64 package carries none
and the daemon reports `cpu_unsupported`. The configuration is pinned in `OxDiarCore/Config.swift`, where `swift test`
reads it. The audio is never written to a temporary file. It never touches the network (`ModelHub.offlineMode`), and it
exits 5 on macOS older than 15, where Apple's BNNS bug can crash a prediction (FluidAudio issue 878). Exit 0 also for
silence (empty lists), 2 usage, 3 models, 4 input missing or empty.

The answer is `{version, duration_s, speakers:[{id, speech_s, embedding[256]}], segments:[{s, e, spk}], timing_s}`: the
exclusive timeline, ids 0..n-1 by descending speech (`embedding` is the speaker's centroid voiceprint from the slot split).
The daemon reads it once, inside the meeting's `work/`, and nothing of it reaches the meeting directory. Building it
needs Xcode 26 (Swift 6.2) and the engine only runs on macOS 15 or later, so `engine/build.sh` builds it when asked or
able (`engine/want-diar.sh`). `test_cli.py` pins the contract and runs in CI, `swift test` the
pure parts, `test_der.py` scores DER and speaker confusion on three AMI mixes and three Russian files against
their references plus two count-only cases (not in CI: it needs pyannote.metrics, the scorer, and the recordings).

## ox-clean (voice cleanup)

A one-shot CLI (`engine/clean`, a Swift package around a Core ML mask model; built for arm64 and x86_64, see
`engine/want-diar.sh` for the shared build gate). CI runs its stub suite, the build and the model-free half of
`test_cli.py` (`--no-models`) on hosted runners only: no hosted VM runs the real model (the macos-15 arm64 VM hung in
Core ML for 36 minutes, CI run 41886943007; the Intel VM cannot run Core ML). **Before a release**,
`engine/clean/release_check.sh <ox-clean> <models-dir>` must pass on a physical Apple Silicon Mac and, for the x86_64
package, on a physical Intel Mac: it runs the real-model tests, the full CLI contract and the speed probe.

## ox-llm (llama.cpp's llama-server)

The meeting-notes engine. `build.sh` builds `llama-server` from the llama.cpp
commit in `pins.env` and ships it as `ox-llm`: llama.cpp vendors a ggml newer
than whisper.cpp's, so none of `patches/ggml` applies — the same metallib
handling comes from `patches/llamacpp/0001` (the `0003`–`0005` port onto the
newer ggml), and the rename keeps the per-binary lookup
(`<argv[0]>.metallib`) working. The daemon starts it
with `-c <n> -fa on --jinja --no-ui -np 1 --cache-ram 0 --api-key-file …`
(`internal/daemon/meetings.go`), where `-c` is derived from the notes prompt
budget (`meeting.NotesContextTokens`); the build fails if the pinned
llama-server no longer lists those flags. The model is not part of the package:
`scripts/fetch-models.sh --notes <file> <sha256> <url>` downloads the resolved
catalog entry (Qwen3.5-9B by default, the 4B as the lighter fallback) on first
use.

## mlx/ (the notes MLX pack: oMLX in its own CPython)

The Apple Silicon notes engine for MLX models is oMLX run as a headless child server. It ships as a **pack**, a
tarball of a python-build-standalone CPython with oMLX and its dependencies installed into the interpreter's own
site-packages, arm64-only and ad-hoc signed. The launcher `bin/omlx` is
`exec "$here/python/bin/python3" -I -m omlx.cli "$@"`: `-I` ignores `PYTHON*` variables, the user site and the
working directory, so the tree behaves the same whatever the daemon's environment holds.

The pack is versioned apart from app releases. The workflow `notes-mlx-pack.yml` (dispatch only) publishes
`notes-mlx-{macos15,macos26}.tar.gz`, the four git-dependency wheels, `gitwheels.lock` and `SHA256SUMS` as one
release, tag `notes-mlx-omlx-<oMLX version>-r<N>`; a pack bump is a new tag. The build jobs hold a read-only token and
no credentials; one `publish` job, after both packs pass `check.sh`, puts every asset on a draft release and makes it
public only when the set is complete. A release or tag that exists is never overwritten (a tag with no release
counts): the run fails before any build, and the next revision is dispatched. `publish.sh` reserves the tag at the
built commit, creates a draft through the REST API, uploads every asset by that release's ID, checks the draft by ID
and publishes by ID, with `make_latest=false` throughout: the app's installer and updater read `releases/latest`,
which a pack release must never become. It deletes nothing, ever. A failed run leaves its draft and the reserved tag,
so the next revision is dispatched (dispatches of one revision are serialized by a concurrency group) and a leftover
draft is removed by hand. The variants differ only in the `mlx` and `mlx-metal` wheels, `macosx_15_0` or `macosx_26_0`
(`requirements-macos15.lock`, `requirements-macos26.lock`). The macosx_26_0 wheels are built with a deployment target
of 26.2 (`libmlx.dylib`, `libjaccl.dylib`, `core.so`), so dyld refuses them on 26.0 and 26.1: the daemon must offer
`macos26` only from macOS 26.2, not from 26.0. The pins (oMLX, CPython, mlx, the git commits, uv) are in `pins.env`
with their sources.

### Build recipe, and why

The recipe was chosen by trying both candidates on oMLX 0.8.4:

- `uv pip compile --generate-hashes --only-binary :all:` on the oMLX wheel fails at once on the first of its
  **four** direct git dependencies (`mlx-lm`, `mlx-embeddings`, `mlx-vlm`, `mlx-audio`; the wheel metadata names
  `mlx-audio` twice, the second time in its optional `audio` extra, which is not installed): a git requirement
  has no hash and cannot be built under `--only-binary`.
- oMLX's `packaging/venvstacks.toml` is not a layer we can reuse. It is a template with empty requirement lists;
  `packaging/build.py` fills them from the `bundle` extra (the audio stack: scipy, librosa, spacy, ...), builds the
  git dependencies into wheels itself and rewrites the requirements to local `file://` paths, and falls back to
  sdists for packages with no wheel. Its layers are also separate virtual environments, not the interpreter's own
  site-packages that `python -I` sees. So it needs the same wheels step, hashes less, and adds weight.

Chosen: build the git dependencies into wheels once, lock everything else by hash.

1. `build-wheels.sh` (the `wheels` job) reads the git dependencies from the oMLX wheel's own metadata, fails when
   they differ from `pins.env` (a new or moved one is not silently built), builds each at its pinned commit, and
   writes `gitwheels.lock` (`name==version` and the wheel's sha256). A build backend runs arbitrary code, so the
   backends (`setuptools`, `setuptools-scm`, `wheel`: `build-requires.in`) come from a hashed, binary-only lock
   (`build-requires.lock`) into a scratch environment and pip builds with `--no-build-isolation`. The wheels and
   the lock travel to the pack jobs as a same-run artifact; the lock's sha256 travels separately, as a job output,
   and each consumer verifies it before installing. Both end up as assets of the pack's tag. They are pure python;
   a git dependency that compiled fails the stage. A local
   version (`+g0d4d3d0`, which GitHub rewrites in an asset name) is suppressed with
   `SETUPTOOLS_SCM_OVERRIDES_FOR_<NAME>`.
2. `build.sh` (the `pack` job, once per variant) takes those wheels from the artifact and installs with
   `uv pip install --no-deps --require-hashes --only-binary :all:` from four locks: `requirements.lock` (the PyPI
   closure of oMLX with its `grammar` extra, generated by `lock.sh`), `gitwheels.lock`, the variant's mlx lock, and
   a one-line lock for the oMLX wheel built from `pins.env`. Each hash has one home. Once `gitwheels.lock` is
   committed in `engine/mlx/` (the pin PR after the tag exists), `build.sh` also requires the downloaded copy to be
   identical to it, so a replaced release asset cannot change the pack. The install is then patched with every
   `engine/mlx/patches/*.patch` in name order, and `pack-info.txt` records each patch's name and sha256.
3. Every fat Mach-O (only oMLX's custom kernels are) is `lipo -thin arm64`'d and re-signed ad hoc; any other
   Mach-O whose signature does not verify is signed too. Never `strip`. Bytecode is compiled with
   `unchecked-hash` (the tree is immutable once shipped).
4. Removed because a server never needs them, so the pack fits the size gate: pip and setuptools, tkinter and the
   Tcl/Tk it loads, IDLE, ensurepip, lib2to3, CPython's own test suite, the `tests` directories the wheels carry
   (about 35 MB compressed), oMLX's benchmark datasets for its accuracy eval (`omlx/eval/data`, 16 MB compressed;
   each benchmark loads its file inside its own run method), xgrammar's `.dSYM` debug bundle (a Mach-O that cannot
   be signed) and the console scripts uv writes (their shebangs hold the build machine's path). Without these the
   macos15 pack was 413 MiB.

torch is not in the pack. xgrammar declares it, but oMLX never uses its torch paths and ships a stub
(`omlx/_torch_stub.py`) for exactly this, as its own app does; its dependency pair is pinned in the oMLX wheel
(`xgrammar==0.2.9`, `apache-tvm-ffi==0.1.11`) and the lock follows the wheel's `grammar` extra.

`mlx` is 0.32.5, the exact pin of oMLX 0.8.5 (the same pin 0.8.4 carried; CPython 3.11 for the same reason: oMLX builds and tests its own app
on it and its wheel is cp311). A bump of any pin re-runs `lock.sh` and the whole recipe.

### Checks

`check.sh <tarball> <macos15|macos26>` unpacks the tarball as shipped and fails when: the pack does not carry exactly
one `variant=` stamp equal to the variant the caller names (the caller, not the pack, says what was built); a Mach-O
file is not arm64-only; a Mach-O fails `codesign --verify --strict`; a Mach-O's deployment target (major.minor.patch)
is newer than the variant's floor (15.0 for `macos15`, 26.2 for `macos26`); the compressed size is over 400 MiB;
the pack-info patch manifest is not exactly `engine/mlx/patches` byte-for-byte, or a patch does not reverse-cleanly
against the shipped Python sources; `bin/omlx serve --help` lacks one of
`--headless --base-path --port --model-dir --memory-guard --log-level` as a whole
option token (`--port-range` does not satisfy `--port`; `check_help_flags` matches tokens for every caller); the
pack's interpreter, with the launcher's `-I`, cannot import `mlx.core`, `omlx` and `xgrammar`. Imports only:
no model is loaded and no kernel runs, so CI needs no GPU. `ci.yml` builds the `macos15` variant and runs it on
a pull request that touches `engine/mlx/`, `engine/pins.env` or `engine/lib-check.sh` (what the scripts source),
judged from the PR's base SHA by a diff that must succeed; the real-model run is the notes smoke gate on a physical Mac.

### Measured sizes (oMLX 0.8.4, mlx 0.32.5, CPython 3.11.18; compressed = the published release `notes-mlx-omlx-0.8.4-r2`, built by CI with the patch; unpacked = a local macOS 26 arm64 build)

| variant | compressed | unpacked |
|---|---|---|
| macos15 | 355 MiB (372546663 bytes) | 1180 MiB |
| macos26 | 388 MiB (407072891 bytes) | 1249 MiB |

The unpacked tree is larger than a first estimate because oMLX's declared dependencies include the audio and
document stack (`mlx-vlm` pulls pyarrow, pandas, opencv and datasets; `mlx-audio` pulls scipy; `markitdown` pulls
onnxruntime). The compiled bytecode is about 75 MB of the compressed size. The macos26 pack is 12 MiB under the gate (its
mlx-metal wheel is 35 MB larger), so a dependency bump that grows the pack fails the check and has to prune.

## patches/ggml/0001-metal-amd-discrete-gpu.patch

Makes the ggml Metal backend correct and usable on GPUs without unified
memory and without simdgroup matrix multiply (Intel Macs with AMD GPUs):

- `memset_tensor` passed an end offset where `NSMakeRange` expects a length,
  overwriting the neighbouring tensors in private buffers.
- `set_tensor`/`get_tensor` wrapped arbitrary host pointers with
  `newBufferWithBytesNoCopy`, which needs page-aligned memory and returns nil
  otherwise; they now copy through a staging buffer and release it.
- Concurrent dispatch is disabled by default on non-UMA devices, where it
  produced wrong results; `GGML_METAL_CONCURRENCY_ENABLE` opts back in.
- A tiled threadgroup-memory GEMM kernel (`kernel_mul_mm_tg`) for devices
  without simdgroup matrix multiply, plus mat-vec and flash-attention
  routing that stays within what these devices compute correctly.

`patches/ggml` is shared by the ggml trees of qwentts.cpp and whisper.cpp, which sit on
different ggml revisions. A hunk goes in the shared patch only if it applies to both trees and
lands in the same function in each. The rest follows in `patches/ggml-qwentts/` and
`patches/ggml-whisper/` (`build.sh` applies them after the shared ones): the flash-attention
call site of `ggml_metal_op_flash_attn_ext_use_vec`, the `get_tensor` copy-back, and, for
whisper.cpp v1.9.5 only, the call sites that need the new `use_fwht(op, max_tg_mem)` and the
new tensor-API flash-attention branch. Checked on a clone of each pin: the qwentts tree after
the shared and `ggml-qwentts` patches is byte-identical to the tree the former single
`patches/ggml` produced.

## Apple Silicon

`build.sh` builds for the shell's architecture (`uname -m`). On arm64 the same pins and the same
patches apply. On unified memory with simdgroup matrix multiply (every M-series GPU),
`0001-metal-amd-discrete-gpu.patch` is inert:
- its kernel routing is gated on `!has_simdgroup_mm`;
- its dispatch default is gated on `!has_unified_memory`;
- its staging copies are on the private-buffer path, which unified memory does not use.

Two parts of it do apply on Apple Silicon:
- the `memset_tensor` range fix, a bug fix on the private-buffer path
  (`GGML_METAL_SHARED_BUFFERS_DISABLE`);
- a larger flash-attention scratch reservation.

`0002-metal-mps-mul-mat.patch` never runs there (`!has_unified_memory`).

Verified on an Apple M5 Pro (macOS 26.5) at qwentts.cpp `6fae929` / ggml `40e16e4` and
whisper.cpp `d1be6fd` (v1.9.5, the speech-to-text claim re-checked at this pin):
- `test-backend-ops test -b MTL0` for MUL_MAT, MUL_MAT_ID and FLASH_ATTN_EXT gives the same
  OK/FAIL set on the patched tree as on stock ggml (791, 796 and 4115 cases; FAIL: 0 on both).
  Cases that already flip between two stock runs (random inputs) are excluded — there were none.
- whisper.cpp's ggml has no test suite: there, `ox-stt` prints identical text for
  `samples/jfk.wav` on Metal and with `-ng`.

`OX_SAY_DIST=1` on arm64 targets the Apple M1 baseline (`-mcpu=apple-m1`, `GGML_NATIVE=OFF`;
dotprod, fp16). `scripts/check-arm64-baseline.sh` fails the build if the disassembly of a binary
has an i8mm (`smmla`, `usdot`, ...), BF16 (`bfdot`, `bfcvt`, ...), SME (`smstart`, `zero {za}`,
`rdsvl`, ZA tiles, `fmopa`, ...) or SVE (`addvl`, z- and p-registers) instruction, which a native
build on a newer chip emits. It also refuses anything the disassembler cannot decode (an older
Xcode's `otool` prints SME/SVE words as `.long 0x...`) and an empty disassembly, so a toolchain
that cannot see an instruction fails the build instead of passing it. `scripts/check-arm64-baseline_test.sh` assembles one probe per
instruction family (and M1-legal controls) and checks the guard against the real engine binaries.

## Speech length (#122, #91)

Measured on the pinned engine (qwentts `6fae929`, `qwen-talker-0.6b-base-Q8_0`, M-series Mac), sentences
of 1 to 55 text tokens, 5 voices per language (no voice, three same-language clones, one other-language
clone), seed 7, 315 requests. Speech runs at 12.5 frames/s.

| text, voices | takes | frames/token p50 | p99 | max | frames/char p50 | p99 | chars/token |
|---|---|---|---|---|---|---|---|
| en, en voices or none | 120 | 3.41 | 5.50 | 5.85 | 0.71 | 2.70 | 4.88 |
| en, ru voice | 30 | 4.37 | 16.40 | 20.00 | 0.88 | 7.83 | 4.88 |
| ru, ru voices or none | 132 | 2.70 | 5.53 | 10.00 | 0.94 | 3.23 | 2.94 |
| ru, en voice | 32 | 2.91 | 4.05 | 4.12 | 1.01 | 1.67 | 2.92 |

The high tails are 1 to 3 token texts ("Yes.", a name): a fixed lead and tail of silence dominates.
The shortest take that needed the most room was 20 frames per token at 2 tokens (40 frames, 3.2 s).
Long texts are slower per token than short ones are fast per frame: 600 to 3000 chars ran 2.0 to
2.8 frames/token (en 3002 chars: 1685 frames, 135 s; ru 2603 chars: 1805 frames, 144 s).

**Frame budget (patch 0003).** A request may emit at most `8 x text tokens + 60` frames (and never more
than `max_new_tokens`, default 2048). Every one of 314 normal takes ended at or under 57% of its
budget (the worst: 26 tokens, 152 frames, budget 268), so the bound is 1.76 times the slowest take
measured, and 8 frames/token is 1.4 times the slowest per-token rate of any sentence of 8 or more
tokens (5.85). The constant 60 frames (4.8 s) covers the lead and tail of a one-word take. A 3-word
request that runs away is stopped at under 7 s, not 164 s. The bound sits in the engine because only the
engine has the BPE token count and sees the talker not emitting EOS; the daemon can only guess from
characters (2.9 to 4.9 chars/token). Hitting the budget (or a `max_new_tokens` set by the caller) is an
error, not a short take: HTTP 502, type `generation_runaway` on the wav route, and a failed transfer on
the streaming (pcm) route, whose 200 has already gone out. The daemon counts both under
`/status` `tts_faults`. Natural runaways were seen twice in 630 requests (a Russian sentence with an
English voice ran the full 2048 frames = 163.84 s unpatched; with the patch one ru-voice sentence stopped
at 436 frames after 6 s). They are not reproducible on demand, so
`scripts/test-tts-frame-budget.sh` forces the same code path with `max_new_tokens: 5`.

**Long input.** Unpatched, a text the model cannot finish in 2048 frames comes back as a WAV of 163.84 s
with a 200 and no sign of the cut. Where it stops covering the text (transcribed with Parakeet, 16 kHz):

| text | chars | audio | EOS | words heard / in text | last words heard |
|---|---|---|---|---|---|
| en | 3002 | 134.8 s | yes | 542 / 542 | "...the animals out to the fields" (correct end) |
| en | 4165 | 163.84 s | no | 653 / 749 | "...the new version fixed the bridge" (mid-text) |
| ru | 1602 | 108.2 s | yes | 222 / 220 | correct end |
| ru | 2036 | 163.84 s | no | 279 / 279 | "...о цене на рыбку по линии" (end garbled) |
| ru | 2603 | 144.4 s | yes | 354 / 354 | correct end |
| ru | 3037 | 163.84 s | no | 368 / 413 | cut mid-text |
| ru | 4071 | 163.84 s | no | 343 / 554 | cut mid-text |

So Russian is cut or garbled from about 2000 chars and English from about 3300, both well under the
daemon's 5000-character limit; the point depends on the take's pace. The daemon therefore speaks
qwen3-tts input in pieces of at most 600 characters (`qwenChunkChars`, `internal/daemon/speak_split.go`),
cut at sentence ends, all on one seed, joined with 0.25 s of silence. 600 characters is 25 to 60 s of
audio, under a third of the cap.

## patches/qwentts/0003-frame-budget-runaway.patch

Adds `src/frame-budget.h` (`qt_frame_budget`, the constants above) and replaces the silent
`max_new_tokens` stop in `tts_engine_step` with a failed take: the request's budget is derived from
`PromptBuilderOutput::N_text` when the slot is admitted (logged as `Frame budget N (T text tokens, cap C)`),
and reaching it without EOS fails the take with `runaway: no end after N frames ...`. `tts-server`
answers that as `generation_runaway` (a typed error the daemon recognises) instead of a plain 502.
Verified by `scripts/test-tts-frame-budget.sh` against a built engine.

## patches/qwentts/0002-tts-server-local-only.patch

Upstream `tts-server` answers every origin (`Access-Control-Allow-Origin: *`),
so while it runs any web page can synthesize speech in a cloned voice, read
the audio and register voices. Here the ox-say daemon is its only client:
the CORS headers are gone and POST bodies must be JSON (no cross-site simple
request) — exactly `application/json`, case-insensitive, parameters allowed;
a prefix match would also accept `application/jsonx`. Methods other than GET,
HEAD, POST and DELETE are refused with 405 ahead of routing: the refusal
comes before the body is handled, but httplib still drains a framed body
afterwards, up to its 32 MB cap (httplib 0.46.1; ox-stt has no drain). The 405
carries `Allow: GET, HEAD, POST, DELETE`. A request
carrying Transfer-Encoding or a POST without Content-Length gets 411. When
bound to loopback, which is how ox-say always starts it, the Host must be a
loopback literal or `localhost` (DNS rebinding). A non-loopback bind (LAN
use) gets no Host check, so there a rebinding page is same-origin.

## patches/qwentts/0001-fused-qkv-gateup-and-threads-env.patch

- Fuses the Q/K/V and gate/up projections into single matmuls at load time.
- `OV_N_THREADS` overrides the CPU thread count (default: half of
  `std::thread::hardware_concurrency()`). It is not an `OX_SAY_*` variable, so the installers do not
  carry it into the LaunchAgent; it applies when you run `tts-server` yourself.

## patches/ggml/0002-metal-mps-mul-mat.patch

On GPUs without unified memory and without simdgroup matrix multiply, plain
2D fp32-output `MUL_MAT` with fp32 activations and m, n, k >= 64 runs through
`MPSMatrixMultiplication`. On a Radeon Pro 5500M, MPS reaches 3.4-3.7 TFLOPS
in fp32 (about 85% of peak), against 0.8-1.2 TFLOPS for the tiled kernel;
its fp16 path is slow, so fp16 weights are widened into a scratch region
after dst by a small kernel first, at most 4M elements (16 MiB) at a time,
each block multiplied into its own dst columns. The scratch is reserved
through `get_alloc_size`, so it lives as long as dst: measured on whisper
large-v3-turbo, decode +19 MB, encode +5 MB and cross +52 MB of compute
buffer against the tiled kernel (unbounded widening had cost +268 MB on the
vocabulary projection). MPS encodes straight into the command buffer, so the
compute encoder is ended and reopened around it, with any open debug groups
restored.

**The path is opt-in: set `GGML_METAL_MPS_ENABLE`.** Any value turns it on,
including `0`, following ggml's presence-only convention for these variables.
Unset it to turn the path off; `GGML_METAL_MPS_DISABLE` wins over it. During a
stretch of sustained full CPU load, on a Radeon Pro 5500M, the path gave
wrong output in 7 of 8 runs over about 12 minutes. It hit both Parakeet and
the wav2vec2 aligner, the results differed from run to run, and every run
exited 0. Without MPS, the same inputs came out correct. The failure has not
reproduced since, even at 16 busy threads on a throttled CPU, and its cause
is not known (#14). Until it is, correct-and-slower is the default.

Measured idle on a 347 s file, MPS off against on:

| Model | MPS off | MPS on |
|---|---|---|
| Parakeet (f16) | 18.2 s | 10.9 s |
| MMS aligner | 68.2 s | 49.6 s |

The transcript was the same, and the emissions agreed within 0.004.

The daemon's engines inherit the variable from the LaunchAgent environment.
`scripts/install.sh` writes only `OX_SAY_*` variables, so if you add
`GGML_METAL_MPS_ENABLE` to the plist by hand, the next reinstall drops it and the
engines quietly fall back to the slower path.

`patches/ggml-tests/` holds test-backend-ops cases that reach this path
(stock cases never do); `build.sh` does not apply it. Apply it to the ggml
tree when bumping the pins and run
`GGML_METAL_MPS_ENABLE=1 test-backend-ops -o MUL_MAT -b MTL0`. Without the
variable the path is off, and the cases pass without ever reaching it.

Measured with the path enabled, on the whisper large-v3-turbo encoder
(whisper.cpp): 3.14 -> 1.89 s per 30 s window, and 83 -> 60 s on a 347 s file,
with a byte-identical transcript. The TTS codec decode is ~3.5% faster per
frame; the talker is unchanged.

## stt/ox-stt.cpp

`ox-stt` is speech-to-text on the pinned whisper.cpp (`WHISPER_COMMIT`), whose
vendored ggml takes the same `patches/ggml`. It reads a 16 kHz mono WAV and
prints JSON: `text`, `segments` and `words` (`w`, `s`, `e`, `p`; seconds).

- `--engine parakeet` (default): Parakeet TDT 0.6B (the parakeet-ultra weights
  ship by default), 25 European languages,
  punctuation and word timings. Long audio is cut into chunks of at most
  `--chunk-s` (30) seconds at the quietest 10 ms frame near each window's end:
  one graph per chunk keeps each GPU command buffer under the macOS watchdog
  of a display GPU, and the encoder cost linear in length.
- Edge context (#123, `stt/edge_pad.h`): Parakeet drops words when a decode
  window has no quiet context at its edges (a tight 1.4 s clip decodes empty,
  a 12 s session segment cut mid-speech loses 25-100 % of its words). Every
  chunk is decoded as 1 s of comfort noise, the chunk, 1 s of comfort noise,
  the noise 12 dB under the chunk's level: the mean power of its 10 ms frames
  above -60 dBFS, each clamped to the 90th-percentile frame + 10 dB, so one
  click cannot lift it. Frames at or under -80 dBFS at the chunk's own edges
  (digital silence, a fade, dither) get the same noise added; that bound is
  absolute, so quiet speech at an edge (a far speaker before a near one) is
  never touched. Token times are shifted back by the pad and clamped to the
  chunk; they sit on parakeet's 80 ms token grid of the padded signal, 40 ms
  off an unpadded decode's (a 0.96 s pad keeps the grid but lost more cuts).
  Tokens more than 0.5 s out in a pad are taken for noise and dropped
  (stderr: `dropped N token(s) decoded from the edge pad`); punctuation right
  after a kept piece stays with it. A chunk with no frame above -60 dBFS is
  decoded as it is, so silence stays empty. Hence `--chunk-s` is at most
  47.99 s. The feature pipeline was compared with NeMo's
  `FilterbankFeatures` and the model's own preprocessor config first: no
  mismatch that changes a decode (dither is training-only in NeMo; the
  per-feature statistics use one frame fewer than NeMo 2.3, measured
  without effect), so the cure is context, not a library patch. Residual:
  one-shot cuts every 0.5 s across a speaker change lose the second speaker
  in 1 of 94 windows (four take pairs), against 30 of 70 unpadded (three). Measured on an M5 Pro GPU:
  +5 ms per short clip (29 -> 34 ms), +11 ms per 30 s chunk (158 -> 169 ms).
  The token loop is `edge_pad::map_segment`, unit-tested in CI
  (`edge_pad_test.cpp`); `scripts/test-stt-edges.sh` is the model test
  (skips without the model).
- `--engine whisper`: Whisper large-v3-turbo, 99 languages, one segment per
  word (`max_len` 1, split on word), beam search 5.
- `-ng` runs on the CPU.
- `--serve --port N -m <parakeet>` keeps the model resident on loopback HTTP:
  `GET /health` and `POST /transcribe` (WAV body). With `--vad <silero>` it
  also serves `/sessions` for streaming dictation: the client posts raw
  float32 16 kHz PCM chunks, a Silero VAD per session cuts the stream at
  pauses (`segmenter.h`, 512-sample windows, hysteresis, 400 ms close, 12 s
  cap) and a single background worker decodes finished pieces under the same
  `decode_mu` as `/transcribe`. `POST /sessions` (application/json), `POST
  /sessions/<id>/audio` (octet-stream, <= 30 s), `POST
  /sessions/<id>/finish` (drains and closes), `DELETE /sessions/<id>`; at
  most 4 sessions, idle >120 s reaped. The startup probe requires the VAD
  model's window to be 512 samples — anything else exits before listening.
  Failure contract: a failed segment decode fails the whole session
  (`/audio` and `/finish` then answer 500 `"decode failed"`; `/finish`
  deletes it) — a failed decode is never reported as an empty segment, so
  on any non-200 the client uploads the whole recording to `/transcribe` or
  the daemon's one-shot route. `/audio` also answers 429 `"decode backlog"`
  once a session has more than 8 segments queued or decoding; that audio is
  not taken and may be retried. Fairness: `decode_mu` is shared, so a long
  `/transcribe` delays session decodes and the other way round — a `/finish`
  can hit its 60 s bound queued behind a very long one-shot.
  Re-decode at release (#88): streamed VAD joins lose ~1.5–2 WER points, so
  `/finish` on a session that produced more than one segment and whose audio
  is at most `--redecode-max-s` seconds (15; 0 disables) decodes the whole
  recording once more — the same padded path `/transcribe` runs, under the
  same `decode_mu` — and answers that text with `"redecoded":true`
  (ox-tinyasr also sends that text's own word times). The
  session keeps its PCM while it can still qualify (the bound plus 1 s of
  slack; ~1 MB) and frees it the moment it runs longer. A failed or empty
  re-decode answers the streamed text instead (one stderr line). So does one
  that dropped a sentence: the whole-recording decode can lose a
  sentence in a second language, so every segment with words must still have
  re-decoded words of its own alphabet at its time (`covers()` in
  `redecode.h`). When one segment is mostly Cyrillic and another mostly
  Latin, no re-decode runs and the streamed text answers (`two_scripts()`
  there). A single-segment session never pays the extra decode. The re-decode also
  needs the session's own measured decode speed to predict it inside
  `--redecode-budget-ms` (500; 0 disables), so a slow CPU decode (Intel
  `-ng`) keeps the streamed text and logs why. The decision is
  unit-tested (`redecode_test.cpp`).
  HTTP guards (#65), as for tts-server's local-only patch: the server is for
  the daemon alone. A `Host` header that does not name loopback gets 403
  (DNS rebinding); a method other than GET, HEAD, POST and DELETE gets 405
  before any body is read (ox-stt does not drain it; the 405 carries
  `Allow: GET, HEAD, POST, DELETE`); a request with `Transfer-Encoding`, or a POST without
  `Content-Length`, gets 411; a POST whose `Content-Type` is not the route's
  exact media type (`audio/wav` for `/transcribe`, `application/json` or
  `application/octet-stream` for the session routes) gets 415; and the
  session routes answer 501 when the server runs without `--vad`.

Measured on a 347 s English interview (Radeon Pro 5500M, i9-9880H), with the
Parakeet f16 weights that were the default then: Parakeet 9.6 s on the GPU
(RTF 0.028) and 29.7 s on the CPU; Whisper turbo 60.5 s; faster-whisper
large-v3-turbo int8 (CPU) 103.6 s. Parakeet and Whisper share 853 and 858 words
in order with a reference transcript of 909.

## align/ox-align.cpp

`ox-align` is phase 1 of a forced aligner: it runs a wav2vec2 CTC checkpoint
on the same ggml tree as `ox-stt` and writes per-frame log-softmax emissions
(`[frames, vocab]` float32 `.npy`, 50 frames/s). Text normalization and the
Viterbi pass over the emissions stay outside the binary.

```
ox-align -m model.gguf -f audio.wav -o emissions.npy \
         [--window 30] [--context 2] [-t threads] [-ng] [--vocab vocab.json]
         [--no-normalize] [--dump-dir DIR]
ox-align -m model.gguf --info
```

`--window`/`--context` must be positive whole numbers of 20 ms frames
(window <= 600 s, context <= 10 s; a zero context can never satisfy the
conv stack's receptive field and is rejected at parse time).

**Normalization contract.** By default the input is zero-mean/unit-variance
normalized per window when the checkpoint's `do_normalize` says so — the HF
semantics. `--no-normalize` feeds raw samples instead. The production
aligner today feeds raw audio (`--no-normalize`; its ONNX export does not
normalize internally either — a x10 input gain changes 5% of frame argmaxes
there). Callers must pass the mode explicitly until an A/B on word-boundary
accuracy decides the default.

Outputs are write-or-nothing: content goes to `<path>.tmp` and is renamed
over `<path>` only on success. A run that exits non-zero leaves the
previous output file in place, so callers must check the exit code before
reading the emissions.

`--info` prints the hyperparameters and the checkpoint's
`ox_align.source_sha256` provenance hash as JSON without reading audio.
`--dump-dir DIR` writes the named stage activations of the first window as
`.npy` files for debugging; it is a flag, not an env var, so it cannot be
inherited by accident.

`engine/align/convert_wav2vec2.py` turns a Hugging Face `Wav2Vec2ForCTC`
checkpoint into the GGUF it reads (fp16/bf16 source tensors are upcast to
f32 at conversion; `ox_align.source_sha256` records a sha256 over every
file baked into the GGUF — `config.json`, `preprocessor_config.json`,
`vocab.json` and `model.safetensors`, each name+length framed, with a fixed
marker for files the converter can run without). `--ftype f16` stores the matmul
weights in f16. On the CPU backend they are upcast back to f32 at load —
ggml's f16 dot product would also quantize the activations — so CPU compute
is identical for both ftypes; f16 buys smaller files, not CPU speed. On
Metal the picture depends on the GPU. On the target AMD dGPU, every
mul_mat with more than 32 frames runs patch 0001's tiled kernel. That covers the
projections, the attention products and lm_head, and the kernel's tiles are
float. The exception is when patch 0002's opt-in MPS path takes the eligible 2D
projections: then it runs them in float32 after widening the f16 weights. A
short window falls back to mul_mv. Activations stay f32 on the tiled and MPS
paths, so f16 weights are kept as stored.
On Apple Silicon, `kernel_mul_mm_*` tiles the activations into `half`,
which is exactly the rounding the CPU upcast avoids. Two configurations
are supported:

- `feat_extract_norm: "layer"` + `do_stable_layer_norm: true` (pre-LN), e.g.
  `MahmoudAshraf/mms-300m-1130-forced-aligner`;
- `feat_extract_norm: "group"` + `do_stable_layer_norm: false` (post-LN),
  e.g. `facebook/wav2vec2-base-960h`.

### Model licenses — read before shipping

- `MahmoudAshraf/mms-300m-1130-forced-aligner` (MMS 300M, 24 layers,
  d = 1024): **CC-BY-NC-4.0 — non-commercial use only**.
- `facebook/wav2vec2-base-960h` (12 layers, d = 768): Apache-2.0.

Converting is a documented manual step; neither model is fetched by
`fetch-models.sh`. In a venv with `gguf`, `numpy` and `safetensors`:

```bash
python3 engine/align/convert_wav2vec2.py <hf-checkpoint-dir> out.gguf [--ftype f32|f16]
```

### Verification

`engine/align/test_oracle.py` compares emissions against HF transformers
`Wav2Vec2ForCTC` run in float64 on CPU. The gate is derived from the oracle
we did not choose: HF's own f32 forward deviates from its f64 result by
`hf32_err` (measured 2.3e-3-7.6e-3 across the cases on this aarch64 box,
3.2e-3 on the target Mac), so a fixed 2e-3 gate would sit below float32
noise — no correct implementation could meet it. Each case's gate is `max(base_tol, 2 * hf32_err)` with base
tolerances 2e-3 (f32) and 5e-3 (f16), argmax agreement >= 99.5%. Cached
references carry a sidecar (WAV sha256, `source_sha256`, windowing,
normalize mode); any mismatch fails instead of silently recomputing.
`--backend cpu|gpu` picks the backend; `--refs-only` runs without torch or
transformers on the host (numpy only), which is how the target Mac runs it.
`engine/align/test_cli.py` is the bad-input suite: corrupted GGUFs,
malformed `--window`/`--context`, empty WAV — each must fail cleanly with
the offending key named. Test audio is committed under `testdata/`
(LibriSpeech test-clean, CC-BY-4.0).

Measured on aarch64 Linux (CPU backend, `-t 4`; max Δ = max |log-prob
difference| vs the float64 oracle, argmax = per-frame argmax agreement):

| model | ftype | clip | max Δ | argmax | time |
|-------|-------|------|-------|--------|------|
| wav2vec2-base-960h | f32 | 10.4 s | 0.0016 | 1.000 | 39 s |
| wav2vec2-base-960h | f16 | 10.4 s | 0.0016 | 1.000 | 38 s |
| mms-300m-1130-forced-aligner | f32 | 10.4 s | 0.0003 | 1.000 | ~110-180 s |
| mms-300m-1130-forced-aligner | f16 | 10.4 s | 0.0003 | 1.000 | ~110-180 s |
| wav2vec2-base-960h | f32 | 70 s (3 windows) | 0.0020 | 1.000 | 116 s |

The f32/f16 rows run the same arithmetic on the CPU — f16 weights are
upcast at load — so identical times are expected; the earlier 184 s vs
106 s spread came from a contended box, not the dtype. For reference,
torch/transformers f32 runs the same 70 s clip in 44 s on this box — the
CPU backend is not faster than torch here; the win of this port is Metal
on the Mac and sharing the patched ggml stack with ox-stt.

Measured on the target Mac (Intel i9-9880H, Radeon Pro 5500M; max Δ vs
the float64 oracle, argmax = per-frame agreement):

| model | ftype | clip | backend | max Δ | argmax |
|-------|-------|------|---------|-------|--------|
| wav2vec2-base-960h | f32 | 10 s | Metal | 0.0045 | 1.000 |
| wav2vec2-base-960h | f32 | 10 s | CPU `-ng` | 0.0042 | 1.000 |
| mms-300m-1130-forced-aligner | f16 | 10 s | Metal | 0.0014 | 1.000 |
| wav2vec2-base-960h | f32 | 70 s | Metal | 0.0030 | 1.000 |

The Mac's own CPU backend sits at 0.0042 — above a fixed 2e-3 — because
HF float32 itself is 0.0032 away from HF float64 there. That is float32
noise on x86, not a Metal defect; the per-case `2 * hf32_err` gate
accounts for it.



## ox-tinyasr (TinyASR language packs)

`ox-tinyasr` is the `ox-stt` server built on [TinyASR](https://github.com/dkaraush/tinyasr): the same HTTP
contract and CLI, one downloaded language pack per process. It is the engine for languages the main recognizers
do not speak. The packs are listed in `internal/speechpacks/catalog.json` (`go generate
./internal/speechpacks`); unpack a pack with `gunzip` before use.

```sh
ox-tinyasr -m tr.tzf -f audio.wav
ox-tinyasr --serve -m en-ru-uk.tzf -l uk --lid tinylid.bin --vad ggml-silero.bin --port 8099
```

`-l` is the user's own language. With `--lid` (unpacked `tinylid.bin`) every decode first chooses between that
language and English and the JSON `language` says which was heard: English audio is decoded with the pack's
English when it has one, otherwise the answer is still labelled `en` so the caller can send it to an English
recognizer. Without `--lid` English speech comes out garbled when the own language is not English.

A stretch of speech under four seconds that the pass wrote nothing for is decoded once more on its own, then in
the neighbouring language: short replies are otherwise lost among long speech.

Speech the VAD (`--vad`) heard and the pack wrote nothing for still gets a segment, so the caller can send that
audio to another model: `{"s":86.36,"e":98.095,"text":"","language":"en"}`. It covers a whole stretch of speech
without a word, or two seconds and more without one inside a stretch. `language` is the label of that audio
("en" or the own code) and is not proof of what was spoken. Empty segments add nothing to `text` or `words`.
Without `--vad` there are none. A session reports such speech the same way: a piece holding it comes back as its
stretches in order, the unheard ones with empty text.

With `--vad` too, the server chooses per stretch of speech (cut as a session cuts its stream, short replies
included; a stretch the identifier cannot answer for takes its neighbour's language) and labels each segment with `language`; the top-level `language` is null
when the segments differ. A session heard in two languages is not re-decoded at finish.

Building needs Rust (`TINYASR_RUST` in `pins.env`); a source install without `cargo` skips the engine. The
binary is CPU only and picks its CPU kernels at run time, so the distribution baseline scans do not apply to it.
