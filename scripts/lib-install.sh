#!/usr/bin/env bash
# Shared steps of the two installers: scripts/install.sh (build from source) and
# scripts/install-release.sh (a prebuilt release). Source it; it defines the
# variables
#   label uid logdir plist
# and functions; oxs_settings also sets bindir, addr and home.
#
# launchd does not read your shell environment. Every OX_SAY_* variable the
# daemon reads (see `ox-say env-keys`) that is set when an installer runs is
# written into the LaunchAgent, so the daemon runs with the settings the
# installer used. On a re-run, those settings carry over from the installed
# agent unless set again; set one to an empty value to drop it. Paths must be
# absolute (the daemon's cwd is /).
#
# Variables that steer the installer itself are never written to the agent,
# because the daemon does not read them: OX_SAY_BINDIR (where the ox-say
# binary goes, default ~/.local/bin), OX_SAY_WITH_WHISPER (also fetch Whisper
# large-v3-turbo), OX_SAY_WITH_VOXCPM2 (also fetch the VoxCPM2 model; Apple
# Silicon with 24 GB or more), OX_SAY_MODELS_FROM (copy models from a local dir),
# OX_SAY_GET_URL, OX_SAY_NO_MCP, OX_SAY_NO_SELFTEST, OX_SAY_TOOL_PREFIXES
# (get.sh's Homebrew prefix list; the daemon never sees it). The allowlist is the
# daemon's own env-keys table, not a hand-maintained list that can forget one.

label=io.github.anatolykoptev.ox-say
uid=$(id -u)
logdir="$HOME/Library/Logs/ox-say"
plist="$HOME/Library/LaunchAgents/$label.plist"

oxs_require() {
    local hint=$1 tool
    shift
    for tool in "$@"; do
        if ! command -v "$tool" >/dev/null; then
            echo "ox-say install: $tool not found ($hint)" >&2
            exit 1
        fi
    done
}

# oxs_env_keys holds the newline-separated names of the OX_SAY_* variables
# the daemon reads. oxs_settings and oxs_render_agent refuse to run before it
# is set: an empty allowlist would silently drop every carried-over setting.
oxs_env_keys=
oxs_bin=

oxs_env_keys_from() {
    oxs_bin=$1
    oxs_env_keys=$("$1" env-keys)
}

oxs_env_keys_ready() {
    if [ -z "$oxs_env_keys" ]; then
        echo "ox-say install: run oxs_env_keys_from <ox-say binary> first" >&2
        exit 1
    fi
}

# Is $1 a variable the daemon reads (and therefore may reach the agent)?
oxs_daemon_var() {
    local k
    for k in $oxs_env_keys; do
        if [ "$k" = "$1" ]; then
            return 0
        fi
    done
    return 1
}

# Settings of the installed agent carry over unless set now; then every path
# setting must be absolute (the installer would resolve a relative one against
# the current directory, the daemon against /). Sets bindir, addr and home.
oxs_settings() {
    local name
    oxs_env_keys_ready
    if [ -f "$plist" ]; then
        for name in $(plutil -extract EnvironmentVariables xml1 -o - "$plist" 2>/dev/null |
            sed -n 's|.*<key>\(OX_SAY_[A-Z0-9_]*\)</key>.*|\1|p'); do
            if [ -n "${!name+set}" ]; then
                continue
            fi
            if oxs_daemon_var "$name"; then
                export "$name=$(plutil -extract "EnvironmentVariables.$name" raw -o - "$plist")"
                echo "keeping $name from the installed agent"
            else
                echo "dropping $name from the installed agent (the daemon does not read it)"
            fi
        done
    fi
    for name in $(compgen -e | grep '^OX_SAY_' || true); do
        case "$name" in
            # A model NAME, not a file: the engine to speak with (qwen3-tts or
            # voxcpm2). Every other *_MODEL key is a weights path (OX_SAY_MODEL,
            # OX_SAY_STT_MODEL, OX_SAY_STT_VAD_MODEL, OX_SAY_STT_WHISPER_MODEL,
            # OX_SAY_VOXCPM2_MODEL) and OX_SAY_CODEC a path too.
            OX_SAY_TTS_MODEL) ;;
            *_HOME | *_DIR | *_BIN | *_MODEL | *_CODEC | OX_SAY_BINDIR)
                if [ -n "${!name}" ] && [ "${!name#/}" = "${!name}" ]; then
                    echo "ox-say install: $name must be an absolute path (got '${!name}')" >&2
                    exit 2
                fi
                ;;
        esac
    done
    bindir=${OX_SAY_BINDIR:-"$HOME/.local/bin"}
    addr=${OX_SAY_ADDR:-127.0.0.1:8094}
    home=${OX_SAY_HOME:-"$HOME/Library/Application Support/ox-say"}
}

# VoxCPM2 (OX_SAY_WITH_VOXCPM2=1) runs on Apple Silicon with >= 24 GB only (a
# 16 GB Mac is unmeasured; Metal wires at most about 2/3 of RAM): its 2B model
# sits next to the speech engines in unified memory. Elsewhere the opt-in is
# refused before any download.
oxs_voxcpm2_min_bytes=25769803776 # 24 GiB
oxs_voxcpm2_ok() {
    local mem
    # arm64 hardware, not just an arm64 shell: a Rosetta shell says x86_64 while the Mac is Apple
    # Silicon — hw.optional.arm64 reads the hardware, the same test get.sh makes for its own arch.
    if [ "$(uname -m)" != arm64 ] && [ "$(sysctl -n hw.optional.arm64 2>/dev/null || echo 0)" != 1 ]; then
        echo "ox-say: VoxCPM2 runs on Apple Silicon only; not fetching its model on this Mac" >&2
        return 1
    fi
    # Fail closed: no readable memory size is no proof of 24 GB.
    mem=$(sysctl -n hw.memsize 2>/dev/null) || mem=
    case $mem in
        '' | *[!0-9]*)
            echo "ox-say: cannot read this Mac's memory size; not fetching the VoxCPM2 model" >&2
            return 1
            ;;
    esac
    if [ "$mem" -lt "$oxs_voxcpm2_min_bytes" ]; then
        echo "ox-say: VoxCPM2 needs 24 GB of memory; this Mac has $((mem / 1073741824)) GB — not fetching its model" >&2
        return 1
    fi
}

oxs_fetch_models() {
    local fetch=$1 args=()
    if [ "${OX_SAY_WITH_WHISPER:-0}" = 1 ]; then
        args+=(--with-whisper)
    fi
    if [ "${OX_SAY_WITH_VOXCPM2:-0}" = 1 ] && oxs_voxcpm2_ok; then
        args+=(--with-voxcpm2)
    fi
    # The daemon's own rule says which speech models these settings need (GigaAM for users with Russian). Captured
    # first: under pipefail `| grep -q` can close the pipe early, and a failing command must not read as "no GigaAM".
    if [ -n "$oxs_bin" ]; then
        local ids
        if ids=$("$oxs_bin" recognizers); then
            case $'\n'$ids$'\n' in
                *$'\ngigaam\n'*) args+=(--with-gigaam) ;;
            esac
        else
            echo "ox-say: warning: '$oxs_bin recognizers' failed; not fetching the GigaAM model (the next install or update asks again)" >&2
        fi
    fi
    "$fetch" ${args[@]+"${args[@]}"}
}

# Render the LaunchAgent from its template into $2 — a path inside a temp dir
# the caller already made and trapped. Rendering into a caller-owned path, as
# a plain statement, keeps `set -e` working: inside `tmp=$(oxs_render_agent)`
# command substitution bash 3.2 has no inherit_errexit, so a failing plutil
# would not stop the installer. plutil does the XML escaping; the result is
# linted before the caller swaps it in. Only the variables the daemon reads
# are written — installer knobs must not ride into the agent's environment.
oxs_render_agent() {
    local template=$1 tmp=$2 name
    oxs_env_keys_ready
    mkdir -p "$(dirname "$plist")" "$logdir" "$bindir"
    cp "$template" "$tmp"
    # replace the whole array: -replace on an array index inserts instead of replacing
    plutil -replace ProgramArguments -array "$tmp"
    plutil -insert ProgramArguments -string "$bindir/ox-say" -append "$tmp"
    plutil -insert ProgramArguments -string serve -append "$tmp"
    plutil -replace StandardOutPath -string "$logdir/ox-say.log" "$tmp"
    plutil -replace StandardErrorPath -string "$logdir/ox-say.log" "$tmp"
    for name in $(compgen -e | grep '^OX_SAY_' || true); do
        if [ -z "${!name}" ] || ! oxs_daemon_var "$name"; then
            continue
        fi
        plutil -replace "EnvironmentVariables.$name" -string "${!name}" "$tmp"
    done
    plutil -lint "$tmp" >/dev/null
}

# oxs_put <src> <dst> [mode]: copy <src> to <dst> through <dst>.new and a rename, so a running process keeps its
# old inode and a read-only <dst> (a 0400 file an earlier install left) is replaced, not opened for writing: mv
# needs a writable directory, not a writable file. The copy gets <mode> (default: owner-writable, otherwise as the
# source). Safe for names with spaces.
oxs_put() {
    oxs_stage "$1" "$2" "${3:-u+w}" || return 1
    mv "$2.new" "$2"
}

# oxs_stage <src> <dst> <mode>: the first half of oxs_put, leaving <dst>.new. The rm first clears a .new an
# interrupted run left read-only: cp could not open it for writing.
# Explicit returns: callers use it in `|| ...`, where bash switches `set -e` off inside the function.
oxs_stage() {
    # mv would move the copy INTO a directory at <dst> and report success
    if [ -d "$2" ] && [ ! -L "$2" ]; then
        echo "ox-say install: $2 is a directory, not a file ox-say installed" >&2
        return 1
    fi
    rm -f "$2.new"
    if ! cp "$1" "$2.new" || ! chmod "$3" "$2.new"; then
        rm -f "$2.new"
        return 1
    fi
}

# Staged installs: oxs_stage_add queues one step, oxs_stage_commit runs the queue. A step is "mv" (rename the
# staged copy over <dst>), "say" (the same, announced) or "rm" (drop a stale file). Everything that can fail on a
# disk, a permission or a bad source happens while staging; the commit is renames and removals only.
oxs_staged_kind=()
oxs_staged_dst=()
oxs_stage_add() {
    oxs_staged_kind+=("$1")
    oxs_staged_dst+=("$2")
}

# On a failed stage, drop every .new written so far: the installed files were never touched.
oxs_stage_abort() {
    echo "ox-say install: could not stage the engines; nothing installed was changed" >&2
    oxs_stage_abort_quiet
}
# oxs_lic_stage: while engine/licenses is a symlink, the licences are staged in this real directory and swapped in
# for the link only once everything staged (#508); an abort drops it and the link stays.
oxs_lic_stage=
oxs_stage_abort_quiet() {
    local i=0
    if [ -n "${oxs_lic_stage:-}" ]; then
        find "$oxs_lic_stage" -depth -delete 2>/dev/null || true
        oxs_lic_stage=
    fi
    while [ "$i" -lt "${#oxs_staged_dst[@]}" ]; do
        rm -f "${oxs_staged_dst[$i]}.new"
        i=$((i + 1))
    done
    oxs_staged_kind=()
    oxs_staged_dst=()
}

# The renames run first and the queued removals of stale files after them: a rename that fails must not leave an old
# library deleted while its binary is still the old one. A failed rename stops the install (no rollback: the files
# already renamed stay), says which file and that the install is incomplete, and removes the remaining .new files.
oxs_stage_commit() {
    local i=0 dst
    while [ "$i" -lt "${#oxs_staged_dst[@]}" ]; do
        dst=${oxs_staged_dst[$i]}
        case ${oxs_staged_kind[$i]} in
            mv | say)
                if ! mv "$dst.new" "$dst"; then
                    echo "ox-say install: could not replace $dst; the install is incomplete (files before it were already replaced, nothing was rolled back). Run the installer again." >&2
                    oxs_stage_abort_quiet
                    exit 1
                fi
                [ "${oxs_staged_kind[$i]}" = say ] && echo "installed $dst"
                ;;
        esac
        i=$((i + 1))
    done
    i=0
    while [ "$i" -lt "${#oxs_staged_dst[@]}" ]; do
        [ "${oxs_staged_kind[$i]}" = rm ] && rm -f "${oxs_staged_dst[$i]}"
        i=$((i + 1))
    done
    oxs_staged_kind=()
    oxs_staged_dst=()
}

# Stage and switch over: every file is copied to <dst>.new first (licenses included), and only when all of them
# are in place does the first rename replace anything. A failure while staging leaves the installed engines and
# licenses exactly as they were, instead of the half-replaced mix a failure in the middle used to leave.
oxs_install_engines() {
    local out=$1 bin lib f
    for bin in tts-server ox-stt ox-align ox-llm; do
        if [ ! -x "$out/$bin" ]; then
            echo "ox-say install: no $bin in $out" >&2
            case $out in
                */build/engine/out) echo "ox-say install: that build is older than this checkout; re-run engine/build.sh" >&2 ;;
            esac
            exit 1
        fi
    done
    if [ ! -d "$out/licenses" ]; then
        echo "ox-say install: no licenses/ in $out" >&2
        exit 1
    fi
    # ox-say owns engine/licenses: a symlink there would carry the staged licences into its target outside the
    # home. They are staged in a real directory beside it instead, and that directory replaces the link only
    # after everything staged and committed: a failed stage leaves the link and its target as they were (#508).
    local lic="$home/engine/licenses" licdir="$home/engine/licenses"
    if [ -L "$lic" ]; then
        oxs_lic_stage="$home/engine/.licenses.stage"
        find "$oxs_lic_stage" -depth -delete 2>/dev/null || true
        mkdir -p "$oxs_lic_stage"
        licdir=$oxs_lic_stage
    else
        mkdir -p "$lic"
    fi
    oxs_staged_kind=()
    oxs_staged_dst=()
    # Each engine's precompiled Metal library travels next to it under its own
    # name (<bin>.metallib, plus <bin>-tensor.metallib on Metal4-capable
    # builds). Per engine, its libraries go in before its binary, so a new
    # binary never starts without its new library and pays no embedded-source
    # compile. That is all the order buys: the pair is not atomic. An old
    # binary respawned between the two renames meets the new library
    # (#207). What keeps a mismatched or missing library harmless is the
    # runtime guards (OS floor, bf16 and tensor kernels — the patched ggml
    # skips a library it cannot safely use) and the embedded shader sources
    # that keep an engine running with no library at all. A stale library left
    # by an older install must still go — the guards cannot tell it is stale.
    # The cleanup runs for audiocpp_server even when this package carries no
    # binary for it.
    # ox-diar is no ggml engine: no Metal library to pair with, so it comes after the loop. Optional, like
    # audiocpp_server: a package without it still installs (the daemon then reports the diarizer as engine_missing)
    # and release.yml pins which architectures must carry it. ox-clean (voice cleanup) is the same kind of
    # optional Swift helper, but both architectures' packages carry it. Its models are not installed here: the
    # daemon fetches them on the first cleanup. ox-aec (meeting echo cancellation) is neither ggml nor
    # model-bound — a static binary both packages must carry — and lands at the path the daemon reads
    # by default ($home/engine/ox-aec, OX_SAY_AEC_BIN aside). ox-tinyasr (TinyASR language packs) is CPU only and
    # optional too: a source install without Rust builds none.
    for bin in tts-server ox-stt ox-gigaam ox-align ox-llm audiocpp_server; do
        for lib in "$bin.metallib" "$bin-tensor.metallib"; do
            if [ -f "$out/$lib" ]; then
                oxs_stage "$out/$lib" "$home/engine/$lib" u+w || { oxs_stage_abort; exit 1; }
                oxs_stage_add mv "$home/engine/$lib"
            else
                oxs_stage_add rm "$home/engine/$lib"
            fi
        done
        # Optional: only the arm64 package carries the VoxCPM2 server, and a build older than ox-gigaam has none.
        [ -x "$out/$bin" ] || continue
        oxs_stage "$out/$bin" "$home/engine/$bin" u+w || { oxs_stage_abort; exit 1; }
        oxs_stage_add say "$home/engine/$bin"
    done
    for bin in ox-diar ox-clean ox-aec ox-tinyasr; do
        if [ -x "$out/$bin" ]; then
            oxs_stage "$out/$bin" "$home/engine/$bin" u+w || { oxs_stage_abort; exit 1; }
            oxs_stage_add say "$home/engine/$bin"
        fi
    done
    # Licenses: the SwiftPM checkouts they are copied from are read-only, so a package can carry them 0400, and an
    # install of such a package leaves 0400 files behind. Staged like the binaries (the rename replaces a
    # read-only file) and installed 0644.
    for f in "$out"/licenses/*; do
        [ -f "$f" ] || continue
        oxs_stage "$f" "$licdir/${f##*/}" 0644 || { oxs_stage_abort; exit 1; }
        oxs_stage_add mv "$licdir/${f##*/}"
    done
    oxs_stage_commit
    if [ -n "$oxs_lic_stage" ]; then
        # The link is renamed aside, never followed: mv of a directory onto a symlink to a directory moves INTO it.
        mv "$lic" "$lic.old-link"
        if mv "$oxs_lic_stage" "$lic"; then
            rm -f "$lic.old-link"
        else
            mv "$lic.old-link" "$lic"
            echo "ox-say install: could not replace the symlinked $lic; it was left as it was" >&2
            oxs_stage_abort_quiet
            exit 1
        fi
        oxs_lic_stage=
    fi
}

# oxs_install_go_licenses <dir>: replace $home/engine/licenses/go by a copy of <dir>. A symlink at engine/licenses or
# engine/licenses/go is removed itself, never followed: chmod -R and find -delete would otherwise act on its target.
# chmod first: an earlier install may have left read-only files or directories (a Go module cache's are 0444/0555),
# and an unwritable directory stops both the delete and the copy.
oxs_install_go_licenses() {
    local lic="${home:?}/engine/licenses"
    [ ! -L "$lic" ] || rm -f "$lic"
    if [ -L "$lic/go" ]; then
        rm -f "$lic/go"
    elif [ -d "$lic/go" ]; then
        chmod -R u+rwX "$lic/go"
        find "$lic/go" -depth -delete
    fi
    mkdir -p "$lic"
    cp -R "$1" "$lic/"
    chmod -R u+rwX "$lic/go"
}

oxs_install_binary() {
    oxs_put "$1" "$bindir/ox-say"
}

# Put the rendered agent in place and (re)load it.
oxs_load_agent() {
    mv "$1" "$plist"
    if launchctl print "gui/$uid/$label" >/dev/null 2>&1; then
        launchctl bootout "gui/$uid/$label" 2>/dev/null || true
        # bootout returns before the old job has exited (ExitTimeOut 20 s); a
        # bootstrap before that fails with EIO.
        for _ in $(seq 1 100); do
            launchctl print "gui/$uid/$label" >/dev/null 2>&1 || break
            sleep 0.5
        done
    fi
    launchctl bootstrap "gui/$uid" "$plist"
}

# Self-test verdict: does the transcript heard for the spoken phrase say that
# phrase? "Ready" must be one of its words AND the transcript must be no longer
# than the phrase plus two words (an ASR slip like "ox a" fits; a model that
# kept talking past the request - the continuation of its reference clip that
# happened to contain "ready" later - does not). Both sides are normalised the
# same way (lowercase, apostrophes and hyphens dropped, other punctuation to
# space), so "ox-say" is one word in the phrase and "oxsay", "ox say" or
# "Oxay" on the heard side stay within the two spare words.
# Usage: oxs_selftest_heard_ok <heard> <phrase>.
# oxs_mcp_registered <`claude mcp get` output> <url>: succeeds when that output describes an http server at exactly
# <url>. Whole-line matches on the `URL:` and `Type:` lines: a substring match accepted a longer URL that merely
# contains ours (http://h:8080/mcp inside http://h:8080/mcp/old) and said nothing of the transport, so an
# sse entry at the right URL passed as ours. An output in another shape is "not registered": the caller registers
# again, which is the safe direction.
oxs_mcp_registered() {
    local line url=0 type=0
    while IFS= read -r line; do
        line=${line#"${line%%[![:space:]]*}"} # trim leading blanks
        line=${line%"${line##*[![:space:]]}"} # trim trailing blanks
        [ "$line" = "URL: $2" ] && url=1
        [ "$line" = "Type: http" ] && type=1
    done <<EOF
$1
EOF
    [ "$url" = 1 ] && [ "$type" = 1 ]
}

oxs_selftest_norm() {
    printf '%s' "$1" | tr '[:upper:]' '[:lower:]' | tr -d "'-" | tr -c 'a-z0-9' ' '
}

oxs_selftest_heard_ok() {
    local heard=$1 phrase=$2 w n=0 phrase_n ready=0
    for w in $(oxs_selftest_norm "$heard"); do
        n=$((n + 1))
        [ "$w" = ready ] && ready=1
    done
    phrase_n=$(oxs_selftest_norm "$phrase" | wc -w | tr -d ' ')
    [ "$ready" = 1 ] && [ "$n" -le $((phrase_n + 2)) ]
}

# oxs_tree <pid>: the pid and every descendant of it (pgrep -P), read before anything is signalled.
oxs_tree() {
    local child
    echo "$1"
    for child in $(pgrep -P "$1" 2>/dev/null || true); do
        oxs_tree "$child"
    done
}

# oxs_timeout <secs> <cmd> [args...]: run <cmd>, kill it (by PID, never by name) when it is still running after
# <secs> together with its descendants, and say so on stderr. Status: the command's own, or 124 when it was killed. macOS ships no timeout(1).
# stdout stays the command's, so `heard=$(oxs_timeout 300 ox-say transcribe f)` captures its answer.
# #356: a wedged daemon made `ox-say say` / `ox-say transcribe` in the self-test wait for ever, and with them the
# installer and the app that started it.
oxs_timeout() {
    local secs=$1 pid ticks=0 limit status
    shift
    limit=$((secs * 10))
    "$@" &
    pid=$!
    while kill -0 "$pid" 2>/dev/null; do
        if [ "$ticks" -ge "$limit" ]; then
            # the command and everything it started: a grandchild that inherited the capture pipe of
            # `$(oxs_timeout ...)` would otherwise hold the caller for as long as it runs
            # shellcheck disable=SC2046
            kill -9 $(oxs_tree "$pid") 2>/dev/null || true
            wait "$pid" 2>/dev/null || true
            echo "timed out after ${secs} s, stopped: $*" >&2
            return 124
        fi
        sleep 0.1
        ticks=$((ticks + 1))
    done
    status=0
    wait "$pid" || status=$?
    return "$status"
}

# oxs_selftest_roundtrip <ox-say> <wav> <phrase>: speak the phrase to <wav>, transcribe it back into $heard, succeed
# when oxs_selftest_heard_ok accepts it. Each call has its own ceiling (OX_SAY_SELFTEST_SECS, default 300: the
# first run loads the models, "up to a few minutes"), so a daemon that never answers fails the self-test loudly.
oxs_selftest_roundtrip() {
    local oxsay=$1 wav=$2 phrase=$3 secs=${OX_SAY_SELFTEST_SECS:-300}
    heard=
    # a line before each call: the app ends an install that prints nothing for a long time (#356)
    echo "self-test: speaking (up to $secs s)"
    oxs_timeout "$secs" "$oxsay" say -o "$wav" "$phrase" >/dev/null || return 1
    echo "self-test: transcribing (up to $secs s)"
    heard=$(oxs_timeout "$secs" "$oxsay" transcribe "$wav") || return 1
    oxs_selftest_heard_ok "$heard" "$phrase"
}

# Wait for this version to answer, not a stale daemon on the same address.
oxs_wait_version() {
    local version=$1 got=
    for _ in $(seq 1 40); do
        got=$(curl -sf -m 2 "http://$addr/status" | sed -n 's/.*"version":"\([^"]*\)".*/\1/p' || true)
        if [ "$got" = "$version" ]; then
            echo "ox-say $version is running on http://$addr"
            return 0
        fi
        sleep 0.5
    done
    echo "ox-say $version did not answer on http://$addr (answered: ${got:-nothing}); see $logdir/ox-say.log" >&2
    return 1
}
