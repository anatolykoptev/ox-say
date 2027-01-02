#!/bin/bash
# Sandbox tests for scripts/lib-install.sh. Every scenario runs in a child
# bash with HOME pointed at a scratch dir: no launchctl, nothing outside the
# sandbox is touched. Compatible with /bin/bash 3.2.
#
# Run: bash scripts/test-lib-install.sh
#
# Mutations that must turn this RED:
#   * restore the render loop in lib-install.sh that writes every OX_SAY_*
#     variable (drop the oxs_daemon_var filter) — scenario A fails
#   * replace the `[ "$line" = "URL: $2" ]` test in oxs_mcp_registered by a `case $line in *"$2"*` substring — the
#     longer-url, prefix-host and url-only-in-args cases fail; drop the `Type: http` test — the sse and no-type cases fail
#   * weaken render_shape_ok to the old `^[^#]*[$][(]oxs_render_agent` regex — the dollar-paren-space, backtick and
#     line-break cases fail
#   * write the render call in scenario-installer.sh back as
#     tmp=$(oxs_render_agent …) — the broken-template scenario fails:
#     bash clears `set -e` inside $(…) so the install step gets reached
set -u

root=$(cd "$(dirname "$0")/.." && pwd -P)
label=io.github.anatolykoptev.ox-say
tmp=$(mktemp -d "${TMPDIR:-/tmp}/ox-say-libtest.XXXXXX")
fails=0
trap 'find "$tmp" -depth -delete 2>/dev/null || true' EXIT

pass()  { printf 'ok   %s\n' "$1"; }
fail()  { printf 'FAIL %s\n' "$1"; fails=$((fails + 1)); }
check() { if [ "$2" = "$3" ]; then pass "$1"; else fail "$1 — got [$2], want [$3]"; fi; }
check_in_log() { if grep -qF "$3" "$2"; then pass "$1"; else fail "$1 — missing [$3] in log"; fi; }

# The allowlist the installer hands to lib-install.sh. Prefer the real
# binary's `env-keys` output so the lib↔binary seam is exercised too; fall
# back to a fixed list when go is unavailable (the table↔loader consistency
# itself is covered by the Go tests).
if command -v go >/dev/null 2>&1; then
    (cd "$root" && go build -o "$tmp/ox-say" ./cmd/ox-say)
    bin=$tmp/ox-say
    keysfile=
else
    bin=
    keysfile=$tmp/env-keys
    printf '%s\n' OX_SAY_ADDR OX_SAY_CACHE_DIR OX_SAY_HOME OX_SAY_STT_GPU OX_SAY_TTS_MODEL OX_SAY_STT_MODEL >"$keysfile"
fi

# One install scenario: read settings, render the agent, copy the result to
# $OXS_TMP/render.plist and record the post-settings environment.
cat >"$tmp/scenario-render.sh" <<'EOF'
#!/bin/bash
set -euo pipefail
export HOME=$OXS_HOME
. "$OXS_ROOT/scripts/lib-install.sh"
if [ -n "${OXS_BIN:-}" ]; then
    oxs_env_keys_from "$OXS_BIN"
else
    oxs_env_keys=$(cat "$OXS_KEYS")
fi
oxs_settings
compgen -e | grep '^OX_SAY_' >"$OXS_TMP/env-after-settings.txt" 2>/dev/null || true
rd=$(mktemp -d "$OXS_TMP/rd.XXXXXX")
oxs_render_agent "$OXS_TEMPLATE" "$rd/agent.plist"
cp "$rd/agent.plist" "$OXS_TMP/render.plist"
EOF

# The caller-shaped render: caller owns mktemp + trap, then calls the render
# as a PLAIN statement so `set -e` fires on a failing plutil. The final echo
# stands in for the install step (engine swap, agent reload). Mutation that
# must go RED: write the call back as tmp=$(oxs_render_agent …) — bash clears
# `set -e` inside $(…) so the install step gets reached on a broken render.
cat >"$tmp/scenario-installer.sh" <<'EOF'
#!/bin/bash
set -euo pipefail
export HOME=$OXS_HOME
. "$OXS_ROOT/scripts/lib-install.sh"
if [ -n "${OXS_BIN:-}" ]; then
    oxs_env_keys_from "$OXS_BIN"
else
    oxs_env_keys=$(cat "$OXS_KEYS")
fi
oxs_settings
tmpdir=$(mktemp -d "$OXS_TMP/it.XXXXXX")
tmp="$tmpdir/agent.plist"
trap 'rm -f "$tmp"; rmdir "$tmpdir" 2>/dev/null || true' EXIT
oxs_render_agent "$OXS_TEMPLATE" "$tmp"
echo reached >"$OXS_TMP/installed"
EOF

# oxs_settings must refuse to run before the env-key list is known: an empty
# allowlist would silently drop every carried-over setting.
cat >"$tmp/scenario-nokeys.sh" <<'EOF'
#!/bin/bash
set -euo pipefail
export HOME=$OXS_HOME
. "$OXS_ROOT/scripts/lib-install.sh"
oxs_settings
echo reached >"$OXS_TMP/installed"
EOF

plist_keys() {
    plutil -extract EnvironmentVariables xml1 -o - "$1" 2>/dev/null |
        sed -n 's|.*<key>\([^<]*\)</key>.*|\1|p' | LC_ALL=C sort
}
plist_val() { plutil -extract "EnvironmentVariables.$2" raw -o - "$1" 2>/dev/null || true; }

# scenario <name> <script> [env assignments…] — runs the child with a scrubbed
# environment (env -i), captures its log at $tmp/<name>.log
scenario() {
    local name=$1 script=$2
    shift 2
    env -i PATH="$PATH" OXS_ROOT="$root" OXS_TMP="$tmp" \
        OXS_BIN="$bin" OXS_KEYS="$keysfile" \
        OXS_HOME="$tmp/home-$name" OXS_TEMPLATE="$tmp/template-$name.plist" \
        "$@" bash "$tmp/$script" >"$tmp/$name.log" 2>&1
}

for s in render carry stale nokeys ttsmodel relmodel f16carry; do
    cp "$root/launchd/$label.plist.in" "$tmp/template-$s.plist"
done
# A template that makes a mid-render plutil fail while the file still lints
# clean: EnvironmentVariables is a string, so replacing a key under it errors.
cat >"$tmp/template-broken.plist" <<'EOF'
<?xml version="1.0" encoding="UTF-8"?>
<plist version="1.0"><dict>
<key>ProgramArguments</key><array><string>x</string></array>
<key>EnvironmentVariables</key><string>not-a-dict</string>
<key>StandardOutPath</key><string>/tmp/o</string>
<key>StandardErrorPath</key><string>/tmp/e</string>
</dict></plist>
EOF

# --- M: a model NAME is not a path; a weights path still must be absolute ----
# Mutation: restore the old glob (drop the OX_SAY_TTS_MODEL case in
# oxs_settings) -> the "TTS model name accepted" case fails.
rm -f "$tmp/render.plist"
if scenario ttsmodel scenario-render.sh OX_SAY_NO_SELFTEST=1 OX_SAY_TTS_MODEL=voxcpm2; then
    check "TTS model name accepted, written to the agent" "$(plist_val "$tmp/render.plist" OX_SAY_TTS_MODEL)" "voxcpm2"
else
    fail "TTS model name accepted — installer refused it: $(tail -2 "$tmp/ttsmodel.log")"
fi
if scenario relmodel scenario-render.sh OX_SAY_NO_SELFTEST=1 OX_SAY_STT_MODEL=models/x.bin; then
    fail "relative path key refused — installer accepted OX_SAY_STT_MODEL=models/x.bin"
else
    check_in_log "relative path key refused, named" "$tmp/relmodel.log" "OX_SAY_STT_MODEL must be an absolute path"
fi

# --- A: the render writes only variables the daemon reads -------------------
scenario render scenario-render.sh \
    OX_SAY_NO_SELFTEST=1 OX_SAY_NO_MCP=1 OX_SAY_GET_URL=x OX_SAY_ADDR=127.0.0.1:9999 \
    || fail "render scenario failed: $(tail -3 "$tmp/render.log")"
if [ -f "$tmp/render.plist" ]; then
    check "render writes only daemon vars" "$(plist_keys "$tmp/render.plist")" "OX_SAY_ADDR
PATH"
    check "OX_SAY_ADDR value" "$(plist_val "$tmp/render.plist" OX_SAY_ADDR)" "127.0.0.1:9999"
    # Without it launchd throttles the daemon and its STT child (priority 20,
    # not an app's 31), and dictation stalls on a busy Mac. Mutation: drop
    # ProcessType from the template -> RED.
    check "agent runs as Interactive" \
        "$(plutil -extract ProcessType raw -o - "$tmp/render.plist" 2>/dev/null || true)" "Interactive"
fi

# --- B: carry-over from an installed agent ----------------------------------
# Install A's plist as the existing agent, then re-run with nothing set.
mkdir -p "$tmp/home-carry/Library/LaunchAgents"
cp "$tmp/render.plist" "$tmp/home-carry/Library/LaunchAgents/$label.plist"
scenario carry scenario-render.sh \
    || fail "carry scenario failed: $(tail -3 "$tmp/carry.log")"
if [ -f "$tmp/render.plist" ]; then
    check "carry-over keeps only OX_SAY_ADDR" "$(plist_keys "$tmp/render.plist")" "OX_SAY_ADDR
PATH"
    check "carried value" "$(plist_val "$tmp/render.plist" OX_SAY_ADDR)" "127.0.0.1:9999"
fi
check_in_log "carry-over announced" "$tmp/carry.log" "keeping OX_SAY_ADDR"

# --- C: a stale installer knob in the installed plist is dropped ------------
# Seed the installed agent with OX_SAY_GET_URL (the live plist carries it —
# the denylist forgot it). It must not be exported, nor reach the next render.
mkdir -p "$tmp/home-stale/Library/LaunchAgents"
cp "$root/launchd/$label.plist.in" "$tmp/home-stale/Library/LaunchAgents/$label.plist"
plutil -replace EnvironmentVariables.OX_SAY_GET_URL -string http://stale \
    "$tmp/home-stale/Library/LaunchAgents/$label.plist"
plutil -replace EnvironmentVariables.OX_SAY_ADDR -string 127.0.0.1:9999 \
    "$tmp/home-stale/Library/LaunchAgents/$label.plist"
scenario stale scenario-render.sh \
    || fail "stale scenario failed: $(tail -3 "$tmp/stale.log")"
if [ -f "$tmp/render.plist" ]; then
    check "stale GET_URL gone from render" "$(plist_keys "$tmp/render.plist")" "OX_SAY_ADDR
PATH"
fi
if grep -qx 'OX_SAY_GET_URL' "$tmp/env-after-settings.txt" 2>/dev/null; then
    fail "OX_SAY_GET_URL exported into the environment"
else
    pass "OX_SAY_GET_URL not exported"
fi
check_in_log "drop announced" "$tmp/stale.log" "dropping OX_SAY_GET_URL"

# --- C2: a carried OX_SAY_STT_MODEL is in the environment fetch-models.sh runs in ----------------------------
# fetch-models.sh keeps the parakeet-ultra f16 file in place when OX_SAY_STT_MODEL names it, so an update with no
# flag must find the agent's value exported. Mutation: in oxs_settings, change `export "$name=$(plutil ...` to a
# plain assignment (or drop it) -> "carried OX_SAY_STT_MODEL is exported" fails.
mkdir -p "$tmp/home-f16carry/Library/LaunchAgents"
cp "$root/launchd/$label.plist.in" "$tmp/home-f16carry/Library/LaunchAgents/$label.plist"
plutil -replace EnvironmentVariables.OX_SAY_STT_MODEL -string "$tmp/Application Support/ox-say/models/ggml-parakeet-ultra-f16.bin" \
    "$tmp/home-f16carry/Library/LaunchAgents/$label.plist"
rm -f "$tmp/env-after-settings.txt"
scenario f16carry scenario-render.sh \
    || fail "f16carry scenario failed: $(tail -3 "$tmp/f16carry.log")"
if grep -qx 'OX_SAY_STT_MODEL' "$tmp/env-after-settings.txt" 2>/dev/null; then
    pass "carried OX_SAY_STT_MODEL is exported"
else
    fail "carried OX_SAY_STT_MODEL is not in the environment after oxs_settings"
fi
check "carried OX_SAY_STT_MODEL reaches the render" "$(plist_val "$tmp/render.plist" OX_SAY_STT_MODEL)" "$tmp/Application Support/ox-say/models/ggml-parakeet-ultra-f16.bin"

# --- D: a failing render stops the installer before the install step --------
rm -f "$tmp/installed"
scenario broken scenario-installer.sh OX_SAY_ADDR=127.0.0.1:9999
rc=$?
if [ $rc -ne 0 ] && [ ! -f "$tmp/installed" ]; then
    pass "broken template: set -e stopped the run before the install step"
else
    fail "broken template: rc=$rc installed=$([ -f "$tmp/installed" ] && echo yes || echo no)"
fi

# --- E: no env-key list -> refuse (fail closed) ------------------------------
rm -f "$tmp/installed"
scenario nokeys scenario-nokeys.sh
rc=$?
if [ $rc -ne 0 ] && [ ! -f "$tmp/installed" ]; then
    pass "oxs_settings refuses before oxs_env_keys_from"
else
    fail "nokeys: rc=$rc installed=$([ -f "$tmp/installed" ] && echo yes || echo no)"
fi
check_in_log "refusal names the fix" "$tmp/nokeys.log" "oxs_env_keys_from"

# --- F: the real installers call the render as a plain statement -----------
# Scenario D proves the shape on a copy; this pins the real call sites to it. render_shape_ok <file>: exactly one
# code line (comments skipped) names oxs_render_agent, it starts in column 0 as a command, and the code line before
# it does not open a $( ), backtick, pipe, && / || or continuation that would swallow it. The old pin was a regex for
# `$(oxs_render_agent` and missed `$( oxs_render_agent`, a backtick form and a break after `$(`.
render_shape_ok() {
    awk '
        /^[[:space:]]*#/ { next }
        /^[[:space:]]*$/ { next }
        /oxs_render_agent/ {
            n++
            if ($0 !~ /^oxs_render_agent[[:space:]]/) bad = 1
            if (prev ~ /([$][(]|[(]|`|[|]|&&|[|][|]|\\)[[:space:]]*$/) bad = 1
        }
        { prev = $0 }
        END { exit (n == 1 && !bad) ? 0 : 1 }
    ' "$1"
}
for f in install.sh install-release.sh; do
    if render_shape_ok "$root/scripts/$f"; then
        pass "$f renders with one plain oxs_render_agent statement, so errexit applies"
    else
        fail "$f: oxs_render_agent is not a single plain statement"
    fi
done
# The shape check itself, on the variants the old regex let through.
shape_case() { # name want(ok|bad) body
    printf '%s\n' "$3" > "$tmp/shape-$1.sh"
    if render_shape_ok "$tmp/shape-$1.sh"; then got=ok; else got=bad; fi
    check "render shape: $1" "$got" "$2"
}
shape_case plain ok 'oxs_render_agent "$a" "$b"'
shape_case commented-mention ok '# tmp=$(oxs_render_agent x)
oxs_render_agent "$a" "$b"'
shape_case dollar-paren bad 'tmp=$(oxs_render_agent "$a" "$b")'
shape_case dollar-paren-space bad 'tmp=$( oxs_render_agent "$a" "$b")'
shape_case backticks bad 'tmp=`oxs_render_agent "$a" "$b"`'
shape_case backticks-space bad 'tmp=` oxs_render_agent "$a" "$b"`'
shape_case line-break-after-paren bad 'tmp=$(
oxs_render_agent "$a" "$b")'
shape_case line-break-after-backtick bad 'tmp=`
oxs_render_agent "$a" "$b"`'
shape_case piped bad 'echo x |
oxs_render_agent "$a" "$b"'
shape_case continued bad 'true &&
oxs_render_agent "$a" "$b"'
shape_case twice bad 'oxs_render_agent "$a" "$b"
oxs_render_agent "$a" "$c"'
shape_case absent bad 'echo nothing'
shape_case indented bad '  oxs_render_agent "$a" "$b"'

# --- F2: the MCP registration is an exact http URL, not a substring ---------
mcp="http://127.0.0.1:8080/mcp"
mcp_case() { # name want(yes|no) output
    if ( . "$root/scripts/lib-install.sh" && oxs_mcp_registered "$3" "$mcp" ); then got=yes; else got=no; fi
    check "mcp registered: $1" "$got" "$2"
}
mcp_case exact yes "ox-say:
  Scope: User config (available in all your projects)
  Status: ✓ Connected
  Type: http
  URL: $mcp
"
mcp_case exact-no-indent yes "Type: http
URL: $mcp"
mcp_case longer-url no "ox-say:
  Type: http
  URL: ${mcp}/old"
mcp_case longer-port no "ox-say:
  Type: http
  URL: http://127.0.0.1:80801/mcp"
mcp_case prefix-host no "ox-say:
  Type: http
  URL: http://evil.example/?x=$mcp"
mcp_case sse-transport no "ox-say:
  Type: sse
  URL: $mcp"
mcp_case no-type-line no "ox-say:
  URL: $mcp"
mcp_case url-only-in-args no "ox-say:
  Type: http
  Args: $mcp"
mcp_case empty no ""
mcp_case other-url no "ox-say:
  Type: http
  URL: http://127.0.0.1:9999/mcp"
n=$(grep -cE '^[^#]*oxs_mcp_registered' "$root/scripts/install-release.sh" || true)
check "install-release.sh asks oxs_mcp_registered" "${n:-x}" 1
n=$(grep -cE '^[^#]*[*]"[$]mcp_url"[*]' "$root/scripts/install-release.sh" || true)
check "install-release.sh has no \$mcp_url substring match" "${n:-x}" 0

# --- G: the self-test accepts the phrase, not any text containing "ready" ---
# The 2026-10-14 old-Mac install passed with a 15 s hallucination because
# its tail contained "ready". Mutation: restore `*ready*) ok=1` in
# install-release.sh — the call-site pin below fails.
selftest_ok() { ( . "$root/scripts/lib-install.sh" && oxs_selftest_heard_ok "$1" "ox-say is ready" ); }
halluc="Her face was stretched into distortion, a drop of blood trickled slowly down her taut neck, and the door was ready to open when the water came."
for heard in "Oxay is ready." "OX say is ready" "ox-say is ready" "Ox, say, is ready!" "Okse is ready, and the"; do
    if selftest_ok "$heard"; then pass "self-test accepts [$heard]"; else fail "self-test rejected [$heard]"; fi
done
for heard in "$halluc" "" "ox-say is steady" "ox say is not ready at all really" "Okse is ready, and the sky"; do
    if selftest_ok "$heard"; then fail "self-test accepted [$heard]"; else pass "self-test rejects [${heard:0:30}]"; fi
done
n=$(grep -cE '^[^#]*[*]ready[*]' "$root/scripts/install-release.sh" || true)
check "install-release.sh has no *ready* substring pass" "${n:-x}" 0
n=$(grep -cE '^[^#]*oxs_selftest_roundtrip' "$root/scripts/install-release.sh" || true)
check "install-release.sh runs the self-test through oxs_selftest_roundtrip" "${n:-x}" 1
n=$(grep -cE '^[^#(]*oxs_selftest_heard_ok "[$]heard"' "$root/scripts/lib-install.sh" || true)
check "lib-install.sh roundtrip asks oxs_selftest_heard_ok" "${n:-x}" 1
# every ox-say call of the self-test is bounded (#356): none runs bare in install-release.sh
n=$(grep -E '^[^#]*"[$]bindir/ox-say" (say|transcribe)' "$root/scripts/install-release.sh" | grep -cv 'oxs_timeout' || true)
check "install-release.sh runs no ox-say say/transcribe call outside oxs_timeout" "${n:-x}" 0
n=$(grep -cE '^[^#]*oxs_timeout .*"[$]bindir/ox-say" transcribe "[$]st/mac.aiff"' "$root/scripts/install-release.sh" || true)
check "install-release.sh bounds the warm-up transcribe" "${n:-x}" 1
n=$(grep -cE '^[^#]*oxs_timeout "[$]secs" "[$]oxsay" (say|transcribe)' "$root/scripts/lib-install.sh" || true)
check "oxs_selftest_roundtrip bounds both say and transcribe" "${n:-x}" 2

# --- G2: a daemon that never answers fails the self-test, it does not hang it (#356) ---
# A fake ox-say that sleeps for ever on `say` (or on `transcribe`) must end the round trip at OX_SAY_SELFTEST_SECS.
# Mutations: lib-install.sh oxs_selftest_roundtrip, run the `say` call without oxs_timeout -> the say case runs 30 s and
# fails the 15 s bound; same for `transcribe`; oxs_timeout returning 0 on expiry -> the status checks fail.
fake_oxsay() { # name mode: the fake's say/transcribe either answers or sleeps 30 s
    local d="$tmp/fake-$1"
    mkdir -p "$d"
    cat >"$d/ox-say" <<FAKE
#!/bin/sh
case "\$1" in
    say) [ "$2" = say-hangs ] && { echo "\$\$" > "$d/hung.pid"; exec sleep 30; }; : > "\$3" ;;
    transcribe) [ "$2" = transcribe-hangs ] && { exec sleep 30; }; echo "ox-say is ready" ;;
esac
FAKE
    chmod +x "$d/ox-say"
}
roundtrip_case() { # name mode want-status
    local name=$1 mode=$2 want=$3 started=$SECONDS rc=0
    fake_oxsay "$name" "$mode"
    ( . "$root/scripts/lib-install.sh"; OX_SAY_SELFTEST_SECS=1 oxs_selftest_roundtrip "$tmp/fake-$name/ox-say" "$tmp/fake-$name/a.wav" "ox-say is ready" ) >"$tmp/fake-$name/log" 2>&1 || rc=$?
    check "self-test round trip [$name] status" "$([ "$rc" = 0 ] && echo ok || echo fail)" "$want"
    if [ "$want" = fail ]; then
        if [ $((SECONDS - started)) -lt 15 ]; then pass "self-test round trip [$name] ended at its ceiling"; else fail "self-test round trip [$name] waited for the wedged call"; fi
        check_in_log "self-test round trip [$name] says it timed out" "$tmp/fake-$name/log" "timed out after 1 s"
    fi
}
roundtrip_case answers answers ok
roundtrip_case say-hangs say-hangs fail
roundtrip_case transcribe-hangs transcribe-hangs fail
# the killed fake is gone (its pid was recorded by PID, killed by PID)
if [ -s "$tmp/fake-say-hangs/hung.pid" ] && kill -0 "$(cat "$tmp/fake-say-hangs/hung.pid")" 2>/dev/null; then
    kill -9 "$(cat "$tmp/fake-say-hangs/hung.pid")" 2>/dev/null; fail "the wedged say call was left running"
else pass "the wedged say call was stopped"; fi
timeout_status() { ( . "$root/scripts/lib-install.sh"; oxs_timeout "$@" ) >/dev/null 2>&1; echo $?; }
check "oxs_timeout passes a command's own status" "$(timeout_status 5 sh -c 'exit 7')" 7
check "oxs_timeout passes success" "$(timeout_status 5 true)" 0
check "oxs_timeout reports 124 on expiry" "$(timeout_status 1 sleep 30)" 124
# a grandchild holding the capture pipe must not keep the caller (the 2 s limit, not the 8 s sleep, ends it)
# Mutation: lib-install.sh oxs_timeout, `kill -9 $(oxs_tree "$pid")` -> `kill -9 "$pid"` -> RED (8 s).
gc_start=$SECONDS
( . "$root/scripts/lib-install.sh"; out=$(oxs_timeout 2 sh -c 'sleep 8 & echo $! > "'"$tmp"'/gc.pid"; wait') ) >/dev/null 2>&1
if [ $((SECONDS - gc_start)) -lt 6 ]; then pass "oxs_timeout does not wait for a grandchild holding the pipe"; else fail "oxs_timeout waited $((SECONDS - gc_start)) s for a grandchild"; fi
if [ -s "$tmp/gc.pid" ] && kill -0 "$(cat "$tmp/gc.pid")" 2>/dev/null; then kill -9 "$(cat "$tmp/gc.pid")" 2>/dev/null; fail "oxs_timeout left its grandchild running"; else pass "oxs_timeout stopped the grandchild"; fi
check "oxs_timeout keeps stdout" "$( . "$root/scripts/lib-install.sh"; oxs_timeout 5 echo hi )" hi

# #356: the app ends a wedged install with TERM. install-release.sh has an EXIT trap that removes its temp dirs, so TERM
# and INT must turn into an exit (143 / 130) for that trap to run. Mutation: delete either trap line -> RED.
n=$(grep -cE "^trap 'exit 143' TERM" "$root/scripts/install-release.sh" || true)
check "install-release.sh exits on TERM (so its EXIT trap cleans up)" "${n:-x}" 1
n=$(grep -cE "^trap 'exit 130' INT" "$root/scripts/install-release.sh" || true)
check "install-release.sh exits on INT" "${n:-x}" 1
n=$(grep -cE '^trap .*find "[$]st" -depth -delete' "$root/scripts/install-release.sh" || true)
check "install-release.sh's EXIT trap also removes the self-test dir" "${n:-x}" 1
# the self-test prints a line before each bounded call, so it is never silent for longer than one call (the app's idle limit)
selftest_lines=$( . "$root/scripts/lib-install.sh"; fake=$(mktemp -d "$tmp/sl.XXXXXX"); printf '#!/bin/sh\ncase "$1" in say) : > "$3" ;; transcribe) echo "ox-say is ready" ;; esac\n' > "$fake/ox-say"; chmod +x "$fake/ox-say"; OX_SAY_SELFTEST_SECS=5 oxs_selftest_roundtrip "$fake/ox-say" "$fake/a.wav" "ox-say is ready" )
case $selftest_lines in
    *"self-test: speaking"*"self-test: transcribing"*) pass "the self-test announces each bounded call" ;;
    *) fail "self-test output: [$selftest_lines]" ;;
esac

# --- H: VoxCPM2 is opt-in, Apple Silicon with >= 24 GB only -----------------
# A stub fetch records its argv; stub uname and sysctl on PATH play the host.
# Mutation (lib-install.sh oxs_fetch_models): drop the oxs_voxcpm2_ok call ->
# the x86_64, 16 GB and 23.99 GB cases fail. Mutation: `-lt` -> `-le` in
# oxs_voxcpm2_ok -> the exactly-24 GB case fails. Mutation: delete the
# `case $mem` digits check in oxs_voxcpm2_ok -> the sysctl-fails, sysctl-empty
# and sysctl-garbage cases fail (they used to fetch 3 GB). Mutation: drop the
# hw.optional.arm64 disjunct from the arch test -> the Rosetta case fails (#397).
vox_case() { # name arch memsize want [armhw=0|1] [extra env assignments...]
    local d="$tmp/vox-$1" name=$1 arch=$2 mem=$3 want=$4 armhw=0
    shift 4
    case "${1:-}" in
        armhw=*) armhw=${1#armhw=}; shift ;;
    esac
    mkdir -p "$d/bin"
    printf '#!/bin/sh\necho "$@" > "%s/fetch-args"\n' "$d" > "$d/fetch"
    printf '#!/bin/sh\necho %s\n' "$arch" > "$d/bin/uname"
    case $mem in
        fail) printf '#!/bin/sh\nexit 1\n' > "$d/bin/sysctl" ;;
        # sysctl answers the oid it is asked for: -n hw.memsize the size, -n hw.optional.arm64 the flag
        *) printf '#!/bin/sh\ncase "${2:-}" in hw.memsize) echo %s ;; hw.optional.arm64) echo %s ;; *) exit 1 ;; esac\n' "$mem" "$armhw" > "$d/bin/sysctl" ;;
    esac
    chmod +x "$d/fetch" "$d/bin/uname" "$d/bin/sysctl"
    env PATH="$d/bin:$PATH" OX_SAY_WITH_VOXCPM2=1 "$@" \
        bash -c ". '$root/scripts/lib-install.sh'; oxs_fetch_models '$d/fetch'" >"$d/log" 2>&1
    check "voxcpm2 opt-in $name" "$(cat "$d/fetch-args")" "$want"
}
vox_case arm64-32g arm64 34359738368 "--with-voxcpm2"
vox_case arm64-24g-exact arm64 25769803776 "--with-voxcpm2"
vox_case arm64-just-under-24g arm64 25769803775 ""
vox_case arm64-16g arm64 17179869184 ""
vox_case x86_64 x86_64 34359738368 ""
# A Rosetta shell says x86_64 on arm64 hardware; hw.optional.arm64 reads the
# hardware — the same test get.sh makes for its arch (#397).
vox_case rosetta-32g x86_64 34359738368 "--with-voxcpm2" armhw=1
vox_case sysctl-fails arm64 fail ""
vox_case sysctl-empty arm64 "" ""
vox_case sysctl-garbage arm64 "n/a" ""
vox_case with-whisper arm64 34359738368 "--with-whisper --with-voxcpm2" OX_SAY_WITH_WHISPER=1
check_in_log "x86_64 refusal says why" "$tmp/vox-x86_64/log" "Apple Silicon only"
check_in_log "unreadable memory refusal says why (sysctl fails)" "$tmp/vox-sysctl-fails/log" "cannot read this Mac's memory size"
check_in_log "unreadable memory refusal says why (empty)" "$tmp/vox-sysctl-empty/log" "cannot read this Mac's memory size"
check_in_log "16 GB refusal says why" "$tmp/vox-arm64-16g/log" "needs 24 GB"
# Not requested -> never asked for, whatever the host.
d="$tmp/vox-unset"
mkdir -p "$d"
printf '#!/bin/sh\necho "$@" > "%s/fetch-args"\n' "$d" > "$d/fetch"
chmod +x "$d/fetch"
env -u OX_SAY_WITH_VOXCPM2 bash -c ". '$root/scripts/lib-install.sh'; oxs_fetch_models '$d/fetch'" >/dev/null 2>&1
check "voxcpm2 not requested" "$(cat "$d/fetch-args")" ""

# --- H2: the GigaAM model is fetched when the daemon's own rule names it -----
# A stub ox-say answers `recognizers`, a stub fetch records its argv. Mutation (lib-install.sh oxs_fetch_models): drop
# the `args+=(--with-gigaam)` arm -> the russian case fails; match any output -> the english case fails; drop the else
# branch -> the failing case says nothing.
rec_case() { # name recognizers-body want
    local d="$tmp/rec-$1"
    mkdir -p "$d"
    printf '#!/bin/sh\necho "$@" > "%s/fetch-args"\n' "$d" > "$d/fetch"
    printf '#!/bin/sh\n[ "$1" = recognizers ] || exit 9\n%s\n' "$2" > "$d/ox-say"
    chmod +x "$d/fetch" "$d/ox-say"
    env -u OX_SAY_WITH_VOXCPM2 -u OX_SAY_WITH_WHISPER bash -c "set -euo pipefail; . '$root/scripts/lib-install.sh'; oxs_bin='$d/ox-say'; oxs_fetch_models '$d/fetch'" >"$d/log" 2>&1
    check "speech models: $1: exit status" "$?" 0
    check "speech models: $1" "$(cat "$d/fetch-args")" "$3"
}
rec_case russian 'printf "gigaam\nparakeet\n"' "--with-gigaam"
rec_case english 'echo parakeet' ""
rec_case failing 'echo gigaam; exit 3' ""
check_in_log "a failing recognizers command is said out loud" "$tmp/rec-failing/log" "recognizers' failed"

# --- I: audiocpp_server is an optional engine --------------------------------
# The arm64 package carries it, the x86_64 one does not. Mutation: drop the
# optional block in oxs_install_engines -> the binary is missing -> RED.
engine_case() { # name with-audiocpp
    local d="$tmp/eng-$1" bin
    mkdir -p "$d/out/licenses" "$d/home"
    echo x > "$d/out/licenses/x.LICENSE"
    for bin in tts-server ox-stt ox-align ox-llm $( [ "$2" = yes ] && echo audiocpp_server ); do
        printf '#!/bin/sh\n' > "$d/out/$bin"
        chmod +x "$d/out/$bin"
    done
    bash -c "set -euo pipefail; . '$root/scripts/lib-install.sh'; home='$d/home'; oxs_install_engines '$d/out'" >"$d/log" 2>&1
    echo "rc=$?" >> "$d/log"
    for f in "$d/home/engine"/*; do
        if [ -f "$f" ]; then
            printf '%s ' "$(basename "$f")"
        fi
    done
}
check "engines with audiocpp_server" "$(engine_case with yes)" "audiocpp_server ox-align ox-llm ox-stt tts-server "
check_in_log "with audiocpp: exit 0" "$tmp/eng-with/log" "rc=0"
check "engines without audiocpp_server" "$(engine_case without no)" "ox-align ox-llm ox-stt tts-server "
check_in_log "without audiocpp: exit 0" "$tmp/eng-without/log" "rc=0"

# --- I1: a build/engine/out from before ox-llm names the fix (#232 / #230) -----
# Mutation: drop the hint from the missing-binary message in oxs_install_engines -> RED.
d="$tmp/eng-stale"; mkdir -p "$d/build/engine/out" "$d/rel/engine" "$d/home"
for bin in tts-server ox-stt ox-align; do printf '#!/bin/sh\n' > "$d/build/engine/out/$bin"; chmod +x "$d/build/engine/out/$bin"; cp "$d/build/engine/out/$bin" "$d/rel/engine/$bin"; done
bash -c "set -euo pipefail; . '$root/scripts/lib-install.sh'; home='$d/home'; oxs_install_engines '$d/build/engine/out'" >"$d/log" 2>&1
check "stale build/engine/out: refused" "$?" "1"
check_in_log "stale build/engine/out: names the missing engine" "$d/log" "no ox-llm in $d/build/engine/out"
check_in_log "stale build/engine/out: says to re-run engine/build.sh" "$d/log" "re-run engine/build.sh"
bash -c "set -euo pipefail; . '$root/scripts/lib-install.sh'; home='$d/home'; oxs_install_engines '$d/rel/engine'" >"$d/log2" 2>&1
if grep -qF "engine/build.sh" "$d/log2"; then fail "a release package is not told to run engine/build.sh"; else pass "a release package is not told to run engine/build.sh"; fi

# --- I2: ox-diar is installed when the package carries it ----------------------
# Mutation: drop the `if [ -x "$out/ox-diar" ]` block in oxs_install_engines -> the binary is missing -> RED.
diar_case() { # name with-diar
    local d="$tmp/diar-$1" bin
    mkdir -p "$d/out/licenses" "$d/home"
    echo x > "$d/out/licenses/x.LICENSE"
    for bin in tts-server ox-stt ox-align ox-llm $( [ "$2" = yes ] && echo ox-diar ); do
        printf '#!/bin/sh\n' > "$d/out/$bin"
        chmod +x "$d/out/$bin"
    done
    bash -c "set -euo pipefail; . '$root/scripts/lib-install.sh'; home='$d/home'; oxs_install_engines '$d/out'" >"$d/log" 2>&1
    echo "rc=$?" >> "$d/log"
    for f in "$d/home/engine"/*; do
        if [ -f "$f" ]; then
            printf '%s ' "$(basename "$f")"
        fi
    done
}
check "ox-diar installed with the other engines" "$(diar_case with yes)" "ox-align ox-diar ox-llm ox-stt tts-server "
check_in_log "with ox-diar: exit 0" "$tmp/diar-with/log" "rc=0"
check "a package without ox-diar still installs" "$(diar_case without no)" "ox-align ox-llm ox-stt tts-server "
check_in_log "without ox-diar: exit 0" "$tmp/diar-without/log" "rc=0"

# --- I3: ox-clean is installed when the package carries it ---------------------
# Both architectures carry it (decision 8: Intel is enabled), beside ox-diar and with the same copy-then-rename.
# Mutation: drop the ox-clean staging in the `for bin in ox-diar ox-clean` loop of oxs_install_engines -> the binary is missing -> RED ("installs ox-clean from a package"). Mutation (scripts/package-release.sh): drop
# ox-clean from the `for bin in` baseline list or from the engine staging block -> the shape checks below fail.
clean_case() { # name with-clean [stale ox-clean already installed]
    local d="$tmp/clean-$1" bin
    mkdir -p "$d/out/licenses" "$d/home/engine"
    echo x > "$d/out/licenses/x.LICENSE"
    for bin in tts-server ox-stt ox-align ox-llm ox-diar $( [ "$2" = yes ] && echo ox-clean ); do
        printf '#!/bin/sh\n' > "$d/out/$bin"
        chmod +x "$d/out/$bin"
    done
    if [ "${3:-}" = stale ]; then printf '#!/bin/sh\necho old\n' > "$d/home/engine/ox-clean"; chmod +x "$d/home/engine/ox-clean"; fi
    bash -c "set -euo pipefail; . '$root/scripts/lib-install.sh'; home='$d/home'; oxs_install_engines '$d/out'" >"$d/log" 2>&1
    echo "rc=$?" >> "$d/log"
    for f in "$d/home/engine"/*; do
        if [ -f "$f" ]; then
            printf '%s ' "$(basename "$f")"
        fi
    done
}
check "installs ox-clean from a package" "$(clean_case with yes)" "ox-align ox-clean ox-diar ox-llm ox-stt tts-server "
check_in_log "with ox-clean: exit 0" "$tmp/clean-with/log" "rc=0"
check_in_log "with ox-clean: says so" "$tmp/clean-with/log" "installed $tmp/clean-with/home/engine/ox-clean"
check "a package without ox-clean still installs" "$(clean_case without no)" "ox-align ox-diar ox-llm ox-stt tts-server "
check_in_log "without ox-clean: exit 0" "$tmp/clean-without/log" "rc=0"
# An upgrade replaces the installed binary by a new inode (a running ox-clean keeps the old one) and leaves no ".new".
inode_before=$(ls -i "$tmp/clean-with/home/engine/ox-clean" 2>/dev/null | awk '{print $1}')
clean_case upgrade yes stale >/dev/null
check "an upgrade replaces the installed ox-clean with the package's" "$(cat "$tmp/clean-upgrade/home/engine/ox-clean")" "#!/bin/sh"
check "an upgrade leaves no .new behind" "$(ls "$tmp/clean-upgrade/home/engine" | grep -c '\.new$' || true)" 0
n=$(grep -cE '^[^#]*for bin in .* [$]\( \[ -f "[$]work/out/ox-clean" \] && echo ox-clean \)' "$root/scripts/package-release.sh" || true)
check "package-release.sh runs the architecture baseline guard on ox-clean" "${n:-x}" 1
n=$(grep -cE '^[[:space:]]*cp "[$]work/out/ox-clean" "[$]stage/engine/"' "$root/scripts/package-release.sh" || true)
check "package-release.sh stages ox-clean in the engine directory" "${n:-x}" 1

# --- I4: ox-aec is installed when the package carries it ---------------------
# Both packages carry it (echo cancellation is on by default for every install), beside ox-diar/ox-clean and
# with the same copy-then-rename. The packager does not treat it as optional though: the build ran with
# OX_SAY_WITH_AEC=1, so a missing binary fails package-release.sh instead of shipping a package short.
# Mutation: drop ox-aec from the `for bin in ox-diar ox-clean ox-aec` loop of oxs_install_engines -> the binary
# is missing -> RED ("installs ox-aec from a package"). Mutations (scripts/package-release.sh): drop the
# `[ ! -x "$work/out/ox-aec" ]` refusal or the unconditional `cp` -> the shape checks below fail.
aec_case() { # name with-aec
    local d="$tmp/aec-$1" bin
    mkdir -p "$d/out/licenses" "$d/home"
    echo x > "$d/out/licenses/x.LICENSE"
    for bin in tts-server ox-stt ox-align ox-llm ox-diar ox-clean $( [ "$2" = yes ] && echo ox-aec ); do
        printf '#!/bin/sh\n' > "$d/out/$bin"
        chmod +x "$d/out/$bin"
    done
    bash -c "set -euo pipefail; . '$root/scripts/lib-install.sh'; home='$d/home'; oxs_install_engines '$d/out'" >"$d/log" 2>&1
    echo "rc=$?" >> "$d/log"
    for f in "$d/home/engine"/*; do
        if [ -f "$f" ]; then
            printf '%s ' "$(basename "$f")"
        fi
    done
}
check "installs ox-aec from a package" "$(aec_case with yes)" "ox-aec ox-align ox-clean ox-diar ox-llm ox-stt tts-server "
check_in_log "with ox-aec: exit 0" "$tmp/aec-with/log" "rc=0"
check_in_log "with ox-aec: says so" "$tmp/aec-with/log" "installed $tmp/aec-with/home/engine/ox-aec"
check "a package without ox-aec still installs" "$(aec_case without no)" "ox-align ox-clean ox-diar ox-llm ox-stt tts-server "
check_in_log "without ox-aec: exit 0" "$tmp/aec-without/log" "rc=0"
n=$(grep -cE '^[^#]*for bin in .* [$]\( \[ -f "[$]work/out/ox-aec" \] && echo ox-aec \)' "$root/scripts/package-release.sh" || true)
check "package-release.sh runs the architecture baseline guard on ox-aec" "${n:-x}" 1
n=$(grep -cE '^[^#]*! -x "[$]work/out/ox-aec"' "$root/scripts/package-release.sh" || true)
check "package-release.sh refuses to package without ox-aec" "${n:-x}" 1
n=$(grep -cE '^[[:space:]]*cp "[$]work/out/ox-aec" "[$]stage/engine/"' "$root/scripts/package-release.sh" || true)
check "package-release.sh stages ox-aec in the engine directory" "${n:-x}" 1

# --- I5: the package holds every engine the build produced --------------------
# check-package-contents.sh reads the expected engine set off the build's out/ itself — not a second
# hand-written list that could forget the same name — and fails the package when a staged file is missing.
# Mutations (scripts/check-package-contents.sh): drop the `[ ! -f "$stage/$name" ]` test -> the dropped-engine
# case passes -> RED; drop the pins.env/*.metallib skip or the `[ -f ]` test -> the complete-package case
# fails (pins.env, a metallib and the licences directory must not be demanded as engines). Mutation
# (scripts/package-release.sh): drop the call -> the call-site check fails.
pkg_case() { # name drop-from-stage
    local d="$tmp/pkg-$1" f rc=0
    mkdir -p "$d/out/licenses" "$d/stage"
    for f in tts-server ox-stt ox-align ox-llm ox-clean ox-aec ox-diar audiocpp_server; do
        printf '#!/bin/sh\n' > "$d/out/$f"
        chmod +x "$d/out/$f"
        [ "$f" != "$2" ] && cp "$d/out/$f" "$d/stage/$f"
    done
    : > "$d/out/pins.env"
    : > "$d/out/tts-server.metallib"
    bash "$root/scripts/check-package-contents.sh" "$d/out" "$d/stage" >"$d/log" 2>&1 || rc=$?
    echo "$rc"
}
check "package contents: a complete stage passes" "$(pkg_case complete '')" 0
check "package contents: a dropped engine fails" "$(pkg_case dropped ox-aec)" 1
check_in_log "package contents: names the missing engine" "$tmp/pkg-dropped/log" "ox-aec is in the build output but not in the package"
n=$(grep -cE '^[^#]*check-package-contents\.sh" "[$]work/out" "[$]stage/engine"' "$root/scripts/package-release.sh" || true)
check "package-release.sh checks the stage against the build output" "${n:-x}" 1

# --- J: audio.cpp is built only on request ---------------------------------
# A source install (scripts/install.sh -> engine/build.sh) must not clone and
# build a second engine nobody asked for. Mutation (engine/want-audiocpp.sh:9):
# drop the `&& { ...DIST... || ...WITH_VOXCPM2... }` clause so arm64 always
# builds -> "audiocpp not built on plain arm64" fails.
want_case() { # name arch want [env assignments...]
    local name=$1 arch=$2 want=$3 got=no
    shift 3
    if env -i PATH="$PATH" "$@" bash -c ". '$root/engine/want-audiocpp.sh'; want_audiocpp '$arch'"; then got=yes; fi
    check "audiocpp built: $name" "$got" "$want"
}
want_case "plain arm64" arm64 no
want_case "arm64 dist" arm64 yes OX_SAY_DIST=1
want_case "arm64 with-voxcpm2" arm64 yes OX_SAY_WITH_VOXCPM2=1
want_case "arm64 dist=0" arm64 no OX_SAY_DIST=0 OX_SAY_WITH_VOXCPM2=0
want_case "x86_64 dist" x86_64 no OX_SAY_DIST=1
want_case "x86_64 with-voxcpm2" x86_64 no OX_SAY_WITH_VOXCPM2=1
# The gate: not wanted -> a stale binary in out/ is removed and the build stops;
# wanted -> it is left alone and the build goes on. Mutations
# (engine/want-audiocpp.sh, audiocpp_gate): drop `rm -f "$2/audiocpp_server"`
# -> "stale audiocpp_server plain arm64" fails; `return 1` -> `return 0` ->
# "gate continues the build: plain arm64" fails.
gate_case() { # name arch want-continue want-stale-left [env assignments...]
    local name=$1 arch=$2 cont=$3 left=$4 d="$tmp/gate-$1" rc=stop stale=gone stalelib=gone
    shift 4
    mkdir -p "$d"
    : > "$d/audiocpp_server"
    : > "$d/audiocpp_server.metallib"
    : > "$d/audiocpp_server-tensor.metallib"
    if env -i PATH="$PATH" "$@" bash -c ". '$root/engine/want-audiocpp.sh'; audiocpp_gate '$arch' '$d'"; then rc=go; fi
    if [ -e "$d/audiocpp_server" ]; then stale=left; fi
    if [ -e "$d/audiocpp_server.metallib" ] || [ -e "$d/audiocpp_server-tensor.metallib" ]; then stalelib=left; fi
    check "gate continues the build: $name" "$rc" "$cont"
    check "stale audiocpp_server $name" "$stale" "$left"
    check "stale audiocpp_server metallibs $name" "$stalelib" "$left"
}
gate_case "plain arm64" arm64 stop gone
gate_case "x86_64 dist" x86_64 stop gone OX_SAY_DIST=1
gate_case "arm64 dist" arm64 go left OX_SAY_DIST=1
gate_case "arm64 with-voxcpm2" arm64 go left OX_SAY_WITH_VOXCPM2=1
# The call sites cannot run without a real build, so they are pinned by shape;
# the release.yml arm64 `test -x engine/audiocpp_server` is the behavioural check.
n=$(grep -cE '^[^#]*if audiocpp_gate "[$]arch" "[$]out"; then' "$root/engine/build.sh" || true)
check "build.sh guards the audio.cpp block with audiocpp_gate" "${n:-x}" 1
n=$(grep -cE '^[^#]*OX_SAY_DIST=1.*"[$]root/engine/build.sh"' "$root/scripts/package-release.sh" || true)
check "package-release.sh builds with OX_SAY_DIST=1" "${n:-x}" 1

# --- J2: ox-diar is built only where it can run -----------------------------
# A source install on macOS 13/14 or with Xcode 16 must not fail on a Swift 6.2 package it cannot use. The tool
# versions are stubs on PATH. Mutations (engine/want-diar.sh): drop the `[ "${OX_SAY_DIST:-0}" = 1 ] ||` term ->
# "ox-diar built: dist on macOS 14" fails; change `-ge 15` to `-ge 14` -> "macOS 14, Swift 6.3" fails; change
# `[ "$swift_minor" -ge 2 ]` to `-ge 1` -> "macOS 15, Swift 6.1" fails. (The gate is shared with ox-clean now: these
# cases drive the diar_* wrappers, the clean cases are in scripts/test-engine-checks.sh.)
diar_stubs="$tmp/diar-stubs"
mkdir -p "$diar_stubs"
want_diar_case() { # name macOS swift-version want [env assignments...]
    local name=$1 os=$2 sw=$3 want=$4 got=no d="$tmp/wd-$1"
    shift 4
    mkdir -p "$d"
    printf '#!/bin/sh\necho %s\n' "$os" > "$d/sw_vers"
    printf '#!/bin/sh\necho "Apple Swift version %s (swiftlang-6000.0.1)"\n' "$sw" > "$d/swift"
    chmod +x "$d/sw_vers" "$d/swift"
    if env -i PATH="$d:/usr/bin:/bin" "$@" bash -c ". '$root/engine/want-diar.sh'; want_diar"; then got=yes; fi
    check "ox-diar built: $name" "$got" "$want"
}
want_diar_case "macOS 14, Swift 6.3" 14.8 6.3.3 no
want_diar_case "macOS 15, Swift 6.1" 15.7 6.1.2 no
want_diar_case "macOS 15, Swift 6.2" 15.7 6.2 yes
want_diar_case "macOS 26, Swift 6.3" 26.5.1 6.3.3 yes
want_diar_case "no usable swift" 26.5.1 garbage no
want_diar_case "dist on macOS 14" 14.8 5.10 yes OX_SAY_DIST=1
want_diar_case "with-diar on macOS 13" 13.6 5.10 yes OX_SAY_WITH_DIAR=1
want_diar_case "dist=0 with-diar=0" 14.8 5.10 no OX_SAY_DIST=0 OX_SAY_WITH_DIAR=0
gate_diar_case() { # name macOS swift want-continue want-stale-left [env assignments...]
    local name=$1 os=$2 sw=$3 cont=$4 left=$5 d="$tmp/gd-$1" rc=stop stale=gone
    shift 5
    mkdir -p "$d/out"
    : > "$d/out/ox-diar"
    printf '#!/bin/sh\necho %s\n' "$os" > "$d/sw_vers"
    printf '#!/bin/sh\necho "Apple Swift version %s (swiftlang-6000.0.1)"\n' "$sw" > "$d/swift"
    chmod +x "$d/sw_vers" "$d/swift"
    if env -i PATH="$d:/usr/bin:/bin" "$@" bash -c ". '$root/engine/want-diar.sh'; diar_gate '$d/out'" 2>"$d/err"; then rc=go; fi
    if [ -e "$d/out/ox-diar" ]; then stale=left; fi
    check "diar gate continues the build: $name" "$rc" "$cont"
    check "stale ox-diar $name" "$stale" "$left"
    if [ "$cont" = stop ]; then check_in_log "diar gate says why: $name" "$d/err" "ox-diar (speaker diarization) not built"; fi
}
gate_diar_case "macOS 14" 14.8 6.3.3 stop gone
gate_diar_case "macOS 15, Swift 6.3" 15.7 6.3.3 go left
gate_diar_case "dist on macOS 14" 14.8 5.10 go left OX_SAY_DIST=1
# The call sites of both Swift helpers (and the architecture rule) are pinned in scripts/test-engine-checks.sh, next to
# the behaviour of build_swift_helper they stand for.

# --- J3: which mode opened the gate, and what a failing build does -------------
# An automatic gate (macOS 15+ with Swift 6.2+, nobody asked) must never turn a source install that worked yesterday
# into a failed one: its build failure drops the binary, warns once and goes on. A requested or release build
# stays fatal. Mutations (engine/want-diar.sh): in diar_build change `[ "${DIAR_MODE:-}" = auto ]` to `false` -> the
# automatic cases fail; in diar_mode swap the `dist` and `requested` branches' echo -> the mode cases fail; (build.sh)
# call diar_build without the `diar_gate` result being used -> the call-site checks above fail.
diar_mode_case() { # name macOS swift want [env assignments...]
    local name=$1 os=$2 sw=$3 want=$4 got d="$tmp/dm-$1"
    shift 4
    mkdir -p "$d"
    printf '#!/bin/sh\necho %s\n' "$os" > "$d/sw_vers"
    printf '#!/bin/sh\necho "Apple Swift version %s (swiftlang-6000.0.1)"\n' "$sw" > "$d/swift"
    chmod +x "$d/sw_vers" "$d/swift"
    got=$(env -i PATH="$d:/usr/bin:/bin" "$@" bash -c ". '$root/engine/want-diar.sh'; diar_mode" 2>/dev/null || true)
    check "ox-diar gate mode: $name" "$got" "$want"
}
diar_mode_case "release build" 14.8 5.10 dist OX_SAY_DIST=1
diar_mode_case "release build beats a request" 26.5 6.3 dist OX_SAY_DIST=1 OX_SAY_WITH_DIAR=1
diar_mode_case "requested" 13.6 5.10 requested OX_SAY_WITH_DIAR=1
diar_mode_case "automatic" 15.7 6.3.3 auto
diar_mode_case "not wanted" 14.8 6.3.3 ""
diar_build_case() { # name macOS env-for-gate build-stub(ok|fail) check-stub(ok|fail) want-rc want-binary [env assignments...]
    local name=$1 os=$2 build=$3 chk=$4 want_rc=$5 want_bin=$6 d="$tmp/db-$1" rc=0 bin=gone
    shift 6
    mkdir -p "$d/here/diar" "$d/out" "$d/work"
    printf '#!/bin/sh\n: > "%s/out/ox-diar"\n[ %s = ok ]\n' "$d" "$build" > "$d/here/diar/build.sh"
    chmod +x "$d/here/diar/build.sh"
    printf '#!/bin/sh\necho %s\n' "$os" > "$d/sw_vers"
    printf '#!/bin/sh\necho "Apple Swift version 6.3.3 (swiftlang-6000.0.1)"\n' > "$d/swift"
    chmod +x "$d/sw_vers" "$d/swift"
    : > "$d/out/ox-diar"
    env -i PATH="$d:/usr/bin:/bin" "$@" bash -c "set -euo pipefail; . '$root/engine/want-diar.sh'
        check_static() { [ $chk = ok ] || exit 1; }; check_dist() { :; }
        diar_gate '$d/out'; diar_build '$d/here' '$d/work' '$d/out'; echo done" >"$d/log" 2>&1 || rc=$?
    if [ -e "$d/out/ox-diar" ]; then bin=left; fi
    check "ox-diar build, $name: exit status" "$rc" "$want_rc"
    check "ox-diar build, $name: binary" "$bin" "$want_bin"
}
diar_build_case "automatic, build ok" 15.7 ok ok 0 left
diar_build_case "automatic, build fails" 15.7 fail ok 0 gone
diar_build_case "automatic, post-build check fails" 15.7 ok fail 0 gone
check_in_log "automatic failure warns once and goes on" "$tmp/db-automatic, build fails/log" "warning: ox-diar did not build"
check_in_log "automatic failure names the way to force it" "$tmp/db-automatic, build fails/log" "OX_SAY_WITH_DIAR=1"
diar_build_case "requested, build fails" 15.7 fail ok 1 left OX_SAY_WITH_DIAR=1
diar_build_case "release, build fails" 15.7 fail ok 1 left OX_SAY_DIST=1
diar_build_case "release, post-build check fails" 15.7 ok fail 1 left OX_SAY_DIST=1
diar_build_case "requested, build ok" 15.7 ok ok 0 left OX_SAY_WITH_DIAR=1

# --- J4: ox-aec builds only when asked ----------------------------------------
# The release packaging and the source installer set OX_SAY_WITH_AEC=1; a plain engine/build.sh must not
# clone webrtc and run meson — and unlike the Swift helpers, having the toolchain does NOT opt in. When the
# flag is off aec_gate drops a stale binary AND its licence files: the packager ships every file in
# out/licenses, so notices for a binary that is not there must not stay. Mutations (engine/want-aec.sh):
# `[ "${OX_SAY_WITH_AEC:-0}" = 1 ]` -> always true -> "ox-aec built: plain build" fails; aec_gate dropping
# the licence `rm -f` list -> "stale ox-aec licences plain build" fails; dropping the binary's -> "stale
# ox-aec plain build" fails.
aec_want_case() { # name want [env assignments...]
    local name=$1 want=$2 got=no
    shift 2
    if env -i PATH="/usr/bin:/bin" "$@" bash -c ". '$root/engine/want-aec.sh'; want_aec"; then got=yes; fi
    check "ox-aec built: $name" "$got" "$want"
}
aec_want_case "plain build" no
aec_want_case "with-aec" yes OX_SAY_WITH_AEC=1
aec_want_case "dist alone does not build it" no OX_SAY_DIST=1
aec_want_case "with-aec=0" no OX_SAY_WITH_AEC=0
aec_gate_case() { # name want-continue want-stale-left [env assignments...]
    local name=$1 cont=$2 left=$3 d="$tmp/ag-$1" rc=stop stale=gone stalelic=gone
    shift 3
    mkdir -p "$d/out/licenses"
    : > "$d/out/ox-aec"
    : > "$d/out/licenses/webrtc-audio-processing.LICENSE"
    : > "$d/out/licenses/ooura-fft.LICENSE"
    : > "$d/out/licenses/unrelated.LICENSE"
    if env -i PATH="/usr/bin:/bin" "$@" bash -c ". '$root/engine/want-aec.sh'; aec_gate '$d/out'" 2>"$d/err"; then rc=go; fi
    if [ -e "$d/out/ox-aec" ]; then stale=left; fi
    if [ -e "$d/out/licenses/webrtc-audio-processing.LICENSE" ] || [ -e "$d/out/licenses/ooura-fft.LICENSE" ]; then stalelic=left; fi
    check "aec gate continues the build: $name" "$rc" "$cont"
    check "stale ox-aec $name" "$stale" "$left"
    check "stale ox-aec licences $name" "$stalelic" "$left"
    check "unrelated licence stays: $name" "$([ -e "$d/out/licenses/unrelated.LICENSE" ] && echo yes || echo no)" yes
    if [ "$cont" = stop ]; then check_in_log "aec gate says why: $name" "$d/err" "ox-aec not built"; fi
}
aec_gate_case "plain build" stop gone
aec_gate_case "with-aec" go left OX_SAY_WITH_AEC=1
n=$(grep -cE '^[^#]*if aec_gate "[$]out"; then' "$root/engine/build.sh" || true)
check "build.sh guards the ox-aec block with aec_gate" "${n:-x}" 1
n=$(grep -cE 'OX_SAY_WITH_AEC=1.*"[$]root/engine/build.sh' "$root/scripts/package-release.sh" || true)
check "package-release.sh builds with OX_SAY_WITH_AEC=1" "${n:-x}" 1
n=$(grep -cE 'OX_SAY_WITH_AEC=1 "[$]root/engine/build.sh' "$root/scripts/install.sh" || true)
check "install.sh builds with OX_SAY_WITH_AEC=1" "${n:-x}" 1

# --- K: precompiled Metal libraries travel with the engines -----------------
# oxs_install_engines installs <bin>.metallib and <bin>-tensor.metallib next
# to the binary when out/ ships them; when it does not (an embedded-source
# build or a dropped engine) stale libraries an earlier install left must go —
# they would serve the wrong kernels for the new binary. Mutations
# (lib-install.sh oxs_install_engines): drop the library loop -> "metallibs
# installed" fails; drop the `else rm -f` -> "stale metallibs removed" fails;
# restore the audiocpp conditional around the cleanup -> the stale
# audiocpp_server.metallib stays -> the embed case fails.
metal_case() { # name with-audiocpp with-libs
    local d="$tmp/metal-$1" bin
    mkdir -p "$d/out/licenses" "$d/home/engine"
    echo x > "$d/out/licenses/x.LICENSE"
    for bin in tts-server ox-stt ox-align ox-llm $( [ "$2" = yes ] && echo audiocpp_server ); do
        printf '#!/bin/sh\n' > "$d/out/$bin"
        chmod +x "$d/out/$bin"
        if [ "$3" = yes ]; then
            echo lib > "$d/out/$bin.metallib"
            echo lib > "$d/out/$bin-tensor.metallib"
        fi
    done
    # What an earlier arm64 release install leaves behind: stale libraries for
    # the three engines and the whole optional VoxCPM2 pair.
    echo stale > "$d/home/engine/ox-align.metallib"
    echo stale > "$d/home/engine/ox-stt-tensor.metallib"
    printf '#!/bin/sh\n' > "$d/home/engine/audiocpp_server"
    echo stale > "$d/home/engine/audiocpp_server.metallib"
    bash -c "set -euo pipefail; . '$root/scripts/lib-install.sh'; home='$d/home'; oxs_install_engines '$d/out'" >"$d/log" 2>&1 \
        || echo "rc=$?" >>"$d/log"
    for f in "$d/home/engine"/*; do
        [ -f "$f" ] && printf '%s ' "$(basename "$f")"
    done
}
check "metallibs installed next to engines" "$(metal_case libs yes yes)" \
    "audiocpp_server audiocpp_server-tensor.metallib audiocpp_server.metallib ox-align ox-align-tensor.metallib ox-align.metallib ox-llm ox-llm-tensor.metallib ox-llm.metallib ox-stt ox-stt-tensor.metallib ox-stt.metallib tts-server tts-server-tensor.metallib tts-server.metallib "
# The stale audiocpp_server.metallib goes too: a package without the binary
# cannot leave it — the old binary it would still serve stays, but it falls
# back to its embedded source rather than load a library meant for it.
check "stale metallibs removed on embedded install" "$(metal_case embed no no)" \
    "audiocpp_server ox-align ox-llm ox-stt tts-server "

# Behaviour check for the install order: a stub mv on PATH records the
# destination of every install — each engine's libraries must land before its
# binary, so an engine respawned mid-install meets a matching pair. Mutation
# (lib-install.sh): move the binary copy above the library loop -> the order
# file shows the binary first -> RED.
metal_order_case() {
    local d="$tmp/order" bin
    mkdir -p "$d/out/licenses" "$d/home/engine" "$d/bin"
    echo x > "$d/out/licenses/x.LICENSE"
    for bin in tts-server ox-stt ox-align ox-llm audiocpp_server; do
        printf '#!/bin/sh\n' > "$d/out/$bin"
        chmod +x "$d/out/$bin"
        echo lib > "$d/out/$bin.metallib"
        echo lib > "$d/out/$bin-tensor.metallib"
    done
    printf '#!/bin/sh\necho "${2##*/}" >> "%s/order"\nexec /bin/mv "$@"\n' "$d" > "$d/bin/mv"
    chmod +x "$d/bin/mv"
    env PATH="$d/bin:$PATH" \
        bash -c "set -euo pipefail; . '$root/scripts/lib-install.sh'; home='$d/home'; oxs_install_engines '$d/out'" >"$d/log" 2>&1 \
        || echo "rc=$?" >>"$d/log"
    grep -v '\.LICENSE$' "$d/order"  # the licences are renamed too, after the engines
}
check "each engine's metallibs install before its binary" "$(metal_order_case)" \
    "tts-server.metallib
tts-server-tensor.metallib
tts-server
ox-stt.metallib
ox-stt-tensor.metallib
ox-stt
ox-align.metallib
ox-align-tensor.metallib
ox-align
ox-llm.metallib
ox-llm-tensor.metallib
ox-llm
audiocpp_server.metallib
audiocpp_server-tensor.metallib
audiocpp_server"

# The build side cannot run in this sandbox — an engine build clones three
# trees and takes tens of minutes — so it is pinned by shape instead. The
# behavioural half lives in release.yml (AIR-target + load checks on the
# shipped libraries) and the local acceptance runs. Mutations (engine/build.sh):
# drop one copy_metal_libs -> count falls; drop an engine's EMBED_LIBRARY=ON ->
# count falls; drop the separate EMBED_LIBRARY=OFF metallib configure or the
# 14.0 library floor flag -> the count falls.
n=$(grep -cE '^[^#]*copy_metal_libs ' "$root/engine/build.sh" || true)
check "build.sh copies metallibs for all six engines" "${n:-x}" 6
n=$(grep -cE '^[^#]*-DGGML_METAL_EMBED_LIBRARY=ON' "$root/engine/build.sh" || true)
check "build.sh configures every engine binary with the embedded library" "${n:-x}" 2
n=$(grep -cE '^[^#]*-DGGML_METAL_EMBED_LIBRARY=OFF' "$root/engine/build.sh" || true)
check "build.sh keeps the separate EMBED_LIBRARY=OFF metallib configure" "${n:-x}" 1
n=$(grep -cE '^[^#]*build_metal_lib ' "$root/engine/build.sh" || true)
check "build.sh builds a metallib per ggml tree" "${n:-x}" 5
n=$(grep -cE 'GGML_METAL_MACOSX_VERSION_MIN=14.0' "$root/engine/build.sh" || true)
check "build.sh pins the metallib AIR target at 14.0" "${n:-x}" 1
# package-release.sh refuses to ship without every engine's metallib, and the
# release workflow's package check re-verifies the same list on the runner —
# a name missing from either ships the embedded-compile fallback silently.
n=$(grep -c 'ox-llm\.metallib' "$root/scripts/package-release.sh" || true)
check "package-release.sh requires ox-llm.metallib" "${n:-x}" 1
n=$(grep -c 'engine/ox-llm\.metallib' "$root/.github/workflows/release.yml" || true)
check "the release package check requires ox-llm.metallib" "${n:-x}" 1
n=$(grep -c 'ox-gigaam\.metallib' "$root/scripts/package-release.sh" || true)
check "package-release.sh requires ox-gigaam.metallib" "${n:-x}" 1
n=$(grep -c 'engine/ox-gigaam\.metallib' "$root/.github/workflows/release.yml" || true)
check "the release package check requires ox-gigaam.metallib" "${n:-x}" 1

# --- L: get.sh refuses a macOS below 14.2 before it downloads or writes ------
# The app's updater runs get.sh from main, so its refusal is the only thing
# between an installed old app on macOS 13 and a release it cannot launch: the
# check must come before the first download or write. Fakes on PATH play the
# host: sw_vers reports the version, uname an arm64 Mac, and stub curl, shasum,
# tar and ffmpeg stand in for the download — the stub curl marks the faked
# install root ($HOME) when it is invoked, so a download that ran before the
# refusal is a write the assertion sees. OX_SAY_TOOL_PREFIXES= keeps get.sh's
# Homebrew prepend out of PATH so a real tool under /opt/homebrew/bin or
# /usr/local/bin (the runners carry curl, tar, ffmpeg there) cannot shadow a
# stub: drop it and the install cases fail wherever a real curl exists.
# Mutations (get.sh): compare against
# 14.0 (`-lt 14` -> `-lt 13`, or `-lt 2` -> `-lt 0`) -> the 14.1 case fails;
# move the version check below the first curl -> curl-called exists -> the
# "nothing written" check fails.
getbin="$tmp/get-bin"
mkdir -p "$getbin"
printf '#!/bin/sh\ncase "${1:-}" in -s) echo Darwin ;; -m) echo arm64 ;; esac\n' > "$getbin/uname"
printf '#!/bin/sh\necho 1\n' > "$getbin/sysctl"
printf '#!/bin/sh\necho "$@" >> "$HOME/curl-called"\nout=\nprev=\nfor a in "$@"; do\n    [ "$prev" = -o ] && out=$a\n    prev=$a\ndone\ncase $out in\n    */SHA256SUMS) printf "deadbeef *ox-say-macos-arm64.tar.gz\\n" > "$out" ;;\n    ?*) : > "$out" ;;\nesac\n' > "$getbin/curl"
printf '#!/bin/sh\necho "deadbeef  %s"\n' '$3' > "$getbin/shasum"
printf '#!/bin/sh\nmkdir -p "$4/ox-say/scripts"\nprintf "#!/bin/sh\\ntouch \\"$HOME/installed\\"\\necho INSTALL-RAN\\n" > "$4/ox-say/scripts/install-release.sh"\n' > "$getbin/tar"
printf '#!/bin/sh\nexit 0\n' > "$getbin/ffmpeg"
chmod +x "$getbin"/*
get_case() { # name macOS want(refuse|install)
    local name=$1 os=$2 want=$3 d="$tmp/get-$1" rc=0
    mkdir -p "$d" "$d/home" "$d/tmp"
    printf '#!/bin/sh\ncase "${1:-}" in -productVersion) echo %s ;; *) exit 1 ;; esac\n' "$os" > "$d/sw_vers"
    chmod +x "$d/sw_vers"
    env -i PATH="$d:$getbin:/usr/bin:/bin" HOME="$d/home" TMPDIR="$d/tmp" OX_SAY_GET_URL=http://stub \
        OX_SAY_TOOL_PREFIXES= \
        sh "$root/get.sh" >"$d/log" 2>&1 || rc=$?
    if [ "$want" = refuse ]; then
        check "get.sh $name: exit status" "$rc" 1
        check_in_log "get.sh $name: says it needs 14.2" "$d/log" "ox-say needs macOS 14.2 or later; this is $os."
        check "get.sh $name: nothing written under the install root" "$(ls -A "$d/home")" ""
        check "get.sh $name: nothing written under TMPDIR" "$(ls -A "$d/tmp")" ""
    else
        check "get.sh $name: exit status" "$rc" 0
        check_in_log "get.sh $name: passed the check and ran the install" "$d/log" "INSTALL-RAN"
    fi
}
get_case "macOS 13.6" 13.6 refuse
get_case "macOS 14.1" 14.1 refuse
get_case "macOS 14.2" 14.2 install
get_case "macOS 26.1" 26.1 install

# --- L: read-only licence files (0.1.29 -> 0.1.30 update failed: "cp: ...-LICENSE.md: Permission denied") ---------
# The release package carried FluidAudio's licences 0400 (SwiftPM checkouts are read-only), the first install left
# them 0400, and the update's plain `cp` could not open them for writing - after the engines were already replaced.
# Mutations (lib-install.sh oxs_install_engines, the licence loop; each must turn the named cases RED):
#   * licence loop -> `cp "$out"/licenses/* "$home/engine/licenses/"` after oxs_stage_commit: "(a) update over
#     0400 licences" and "(b) a 0400 package, second install" fail (Permission denied, rc 1), and (c) fails
#     because the engines are already replaced by then
#   * drop the `chmod "$3"` from oxs_stage: a 0400 package stays 0400 - the "0644" check in (b) fails
#   * stage the licences after oxs_stage_commit instead of before it (or run the commit inside the loops): (c) fails -
#     the engines are replaced although the licence copy failed
modeof() { stat -c %a "$1" 2>/dev/null || stat -f %Lp "$1"; }
lic_pkg() { # dir licence-mode content: a package with four engines and two licences
    local d=$1 bin
    mkdir -p "$d/licenses"
    for bin in tts-server ox-stt ox-align ox-llm; do
        printf '#!/bin/sh\necho new-%s\n' "$bin" > "$d/$bin"
        chmod +x "$d/$bin"
    done
    printf '%s\n' "$3" > "$d/licenses/FluidAudio-fastcluster-LICENSE.md"
    printf '%s\n' "$3" > "$d/licenses/a b LICENSE.txt"  # a name with spaces
    chmod "$2" "$d/licenses/FluidAudio-fastcluster-LICENSE.md" "$d/licenses/a b LICENSE.txt"
}
lic_install() { # home pkg
    bash -c "set -euo pipefail; . '$root/scripts/lib-install.sh'; home='$1'; oxs_install_engines '$2'" >"$1.log" 2>&1
}
# (a) an update over a previous install whose licences are 0400
d="$tmp/lic-a"; mkdir -p "$d/home/engine/licenses"
lic_pkg "$d/pkg" 0644 new-text
printf 'old-text\n' > "$d/home/engine/licenses/FluidAudio-fastcluster-LICENSE.md"
printf 'old-text\n' > "$d/home/engine/licenses/a b LICENSE.txt"
chmod 0400 "$d/home/engine/licenses/FluidAudio-fastcluster-LICENSE.md" "$d/home/engine/licenses/a b LICENSE.txt"
rc=0; lic_install "$d/home" "$d/pkg" || rc=$?
check "(a) update over 0400 licences: exit status" "$rc" 0
check "(a) update over 0400 licences: new content" "$(cat "$d/home/engine/licenses/FluidAudio-fastcluster-LICENSE.md")" new-text
check "(a) update over 0400 licences: mode 0644" "$(modeof "$d/home/engine/licenses/FluidAudio-fastcluster-LICENSE.md")" 644
check "(a) update over 0400 licences: name with spaces, new content" "$(cat "$d/home/engine/licenses/a b LICENSE.txt")" new-text
check "(a) update over 0400 licences: name with spaces, mode 0644" "$(modeof "$d/home/engine/licenses/a b LICENSE.txt")" 644
check "(a) update over 0400 licences: no .new left" "$(find "$d/home" -name '*.new' | wc -l | tr -d ' ')" 0
# (b) a package that itself carries 0400 licences, installed twice in a row
d="$tmp/lic-b"; mkdir -p "$d/home"
lic_pkg "$d/pkg" 0400 pkg-text
rc=0; lic_install "$d/home" "$d/pkg" || rc=$?
check "(b) a 0400 package, first install: exit status" "$rc" 0
rc=0; lic_install "$d/home" "$d/pkg" || rc=$?
check "(b) a 0400 package, second install: exit status" "$rc" 0
check "(b) a 0400 package: installed mode 0644" "$(modeof "$d/home/engine/licenses/FluidAudio-fastcluster-LICENSE.md")" 644
check "(b) a 0400 package: installed content" "$(cat "$d/home/engine/licenses/FluidAudio-fastcluster-LICENSE.md")" pkg-text
# (c) a licence that cannot be copied fails the install BEFORE any engine is replaced
d="$tmp/lic-c"; mkdir -p "$d/home/engine/licenses"
lic_pkg "$d/pkg" 0644 new-text
chmod 000 "$d/pkg/licenses/a b LICENSE.txt"
printf '#!/bin/sh\necho old-tts-server\n' > "$d/home/engine/tts-server"; chmod +x "$d/home/engine/tts-server"
printf 'old-text\n' > "$d/home/engine/licenses/FluidAudio-fastcluster-LICENSE.md"
if [ "$(id -u)" = 0 ]; then
    pass "(c) failing licence copy: skipped as root (root reads mode 000)"
else
    rc=0; lic_install "$d/home" "$d/pkg" || rc=$?
    check "(c) failing licence copy: install fails" "$([ "$rc" != 0 ] && echo failed || echo succeeded)" failed
    check "(c) failing licence copy: old engine untouched" "$("$d/home/engine/tts-server")" old-tts-server
    check "(c) failing licence copy: no other engine appeared" "$(cd "$d/home/engine" && find . -type f | tr '\n' ' ')" "./licenses/FluidAudio-fastcluster-LICENSE.md ./tts-server "
    check "(c) failing licence copy: old licence untouched" "$(ls -A "$d/home/engine/licenses" | tr '\n' ' ')" "FluidAudio-fastcluster-LICENSE.md "
    check "(c) failing licence copy: old licence content" "$(cat "$d/home/engine/licenses/FluidAudio-fastcluster-LICENSE.md")" old-text
    chmod 644 "$d/pkg/licenses/a b LICENSE.txt"
fi
# the installers use the same replace-by-rename for what they copy into an existing OX_SAY_HOME / bindir
n=$(grep -cE '^[^#]*oxs_put "[$]root/scripts/(uninstall|fetch-models)[.]sh"' "$root/scripts/install-release.sh" || true)
check "install-release.sh copies uninstall.sh and fetch-models.sh through oxs_put" "${n:-x}" 2


# --- get.sh makes installed licences writable before the tarball's installer runs ---------------------------------
# 0.1.29 left 0400 licence files and the 0.1.30 installer cannot overwrite them; get.sh (always fetched from main)
# repairs the installed copy first. The fake installer records whether the file was writable when it ran.
# Mutations (get.sh): delete the `chmod -R u+rwX "$licdir"` line -> "get.sh unsticks ... writable before the
# installer" fails in all three cases; delete the plutil read of OX_SAY_HOME (the `oxs_home=$(plutil ...)` line) -> the
# "home from the LaunchAgent" case fails (the file under the plist home stays unwritable).
unstick_case() { # name home-source (default, plist, env or none)
    local name=$1 src=$2 d="$tmp/unstick-$1" lic h envhome=
    mkdir -p "$d/home" "$d/tmp" "$d/bin"
    h="$d/home/Library/Application Support/ox-say"
    case $src in plist | env) h="$d/custom home" ;; esac
    [ "$src" = env ] && envhome=$h
    if [ "$src" != none ]; then
        mkdir -p "$h/engine/licenses"
        lic="$h/engine/licenses/FluidAudio-x.md"
        echo old > "$lic"; chmod 0400 "$lic"
    fi
    if [ "$src" = plist ]; then
        mkdir -p "$d/home/Library/LaunchAgents"
        plutil -create xml1 "$d/home/Library/LaunchAgents/io.github.anatolykoptev.ox-say.plist"
        plutil -insert EnvironmentVariables -dictionary "$d/home/Library/LaunchAgents/io.github.anatolykoptev.ox-say.plist"
        plutil -insert EnvironmentVariables.OX_SAY_HOME -string "$h" "$d/home/Library/LaunchAgents/io.github.anatolykoptev.ox-say.plist"
    fi
    printf '#!/bin/sh\ncase "${1:-}" in -productVersion) echo 15.0 ;; *) exit 1 ;; esac\n' > "$d/bin/sw_vers"
    # the fake installer: is the licence writable now?
    printf '#!/bin/sh\nmkdir -p "$4/ox-say/scripts"\nprintf "#!/bin/sh\\nif [ -w \\"%s\\" ]; then echo WRITABLE; else echo READONLY; fi\\n" "%s" > "$4/ox-say/scripts/install-release.sh"\n' "${lic:-/nonexistent}" "${lic:-/nonexistent}" > "$d/bin/tar"
    chmod +x "$d/bin/sw_vers" "$d/bin/tar"
    env -i PATH="$d/bin:$getbin:/usr/bin:/bin" HOME="$d/home" TMPDIR="$d/tmp" OX_SAY_GET_URL=http://stub \
        OX_SAY_TOOL_PREFIXES= ${envhome:+"OX_SAY_HOME=$envhome"} \
        sh "$root/get.sh" >"$d/log" 2>&1 || true
}
unstick_case plist plist
check_in_log "get.sh unsticks: home from the LaunchAgent, writable before the installer" "$tmp/unstick-plist/log" WRITABLE
unstick_case env env
check_in_log "get.sh unsticks: OX_SAY_HOME from the environment, writable before the installer" "$tmp/unstick-env/log" WRITABLE
unstick_case default default
check_in_log "get.sh unsticks: default home, writable before the installer" "$tmp/unstick-default/log" WRITABLE
unstick_case none none
check_in_log "get.sh: no installed licences, the update goes on" "$tmp/unstick-none/log" READONLY

# --- L2: review round (#506) -----------------------------------------------------------------------------------
# Commit phase: stale-library removals run after every rename, a failed rename is named and cleaned up, and a
# directory at a destination is refused before anything is replaced. Mutations (lib-install.sh, oxs_stage_commit):
#   * run the `rm` kind inside the first loop (`rm) rm -f "$dst" ;;` back next to mv) -> "commit failure: the stale
#     metallib is still there" fails; drop the echo "...install is incomplete" -> "names the file" and "incomplete" fail
#   * drop the `[ -d "$2" ]` test in oxs_stage -> "directory destination: refused" fails (mv nests the copy in it)
# Go licences (oxs_install_go_licenses): drop the `[ -L "$lic/go" ]` branch -> "symlinked licenses/go: target mode
# untouched" fails (chmod -R / find -delete follow it); drop the `[ ! -L "$lic" ]` line -> the symlinked-licenses case fails.
d="$tmp/rev-commit"; mkdir -p "$d/out/licenses" "$d/home/engine" "$d/bin"
echo x > "$d/out/licenses/x.LICENSE"
for bin in tts-server ox-stt ox-align ox-llm; do printf '#!/bin/sh\n' > "$d/out/$bin"; chmod +x "$d/out/$bin"; echo lib > "$d/out/$bin.metallib"; done
echo stale > "$d/home/engine/ox-align-tensor.metallib"  # queued for removal before the failing rename
# a mv that fails for the ox-llm binary only
printf '#!/bin/sh\ncase "$2" in */ox-llm) echo "mv: stubbed failure" >&2; exit 1 ;; esac\nexec /bin/mv "$@"\n' > "$d/bin/mv"; chmod +x "$d/bin/mv"
rc=0; env PATH="$d/bin:$PATH" bash -c "set -euo pipefail; . '$root/scripts/lib-install.sh'; home='$d/home'; oxs_install_engines '$d/out'" >"$d/log" 2>&1 || rc=$?
check "commit failure: install fails" "$([ "$rc" != 0 ] && echo failed || echo succeeded)" failed
check_in_log "commit failure: names the file" "$d/log" "could not replace $d/home/engine/ox-llm"
check_in_log "commit failure: says the install is incomplete" "$d/log" "the install is incomplete"
check "commit failure: the stale metallib is still there" "$([ -f "$d/home/engine/ox-align-tensor.metallib" ] && echo yes || echo no)" yes
check "commit failure: no .new left" "$(find "$d/home" -name '*.new' | wc -l | tr -d ' ')" 0
d="$tmp/rev-dir"; mkdir -p "$d/out/licenses" "$d/home/engine/ox-llm" "$d/home/engine/licenses"
echo x > "$d/out/licenses/x.LICENSE"
for bin in tts-server ox-stt ox-align ox-llm; do printf '#!/bin/sh\n' > "$d/out/$bin"; chmod +x "$d/out/$bin"; done
echo stale > "$d/home/engine/audiocpp_server.metallib"
rc=0; lic_install "$d/home" "$d/out" || rc=$?
check "directory destination: refused" "$([ "$rc" != 0 ] && echo failed || echo succeeded)" failed
check_in_log "directory destination: names it" "$d/home.log" "$d/home/engine/ox-llm is a directory"
check "directory destination: nothing nested into it" "$(find "$d/home/engine/ox-llm" | wc -l | tr -d ' ')" 1
check "directory destination: nothing replaced, stale metallib kept" "$(find "$d/home/engine" -type f | sort | tr '\n' ' ')" "$d/home/engine/audiocpp_server.metallib "
# symlinked licenses/go (and licenses): the target outside the home stays as it is
go_link_case() { # name layout(go|licenses)
    local d="$tmp/gl-$1" t="$tmp/gl-$1-target"
    mkdir -p "$d/home/engine" "$t" "$d/src/go/m"
    echo keep > "$t/f"; chmod 0400 "$t/f"; chmod 0500 "$t"
    echo new > "$d/src/go/m/LICENSE"
    if [ "$2" = go ]; then mkdir -p "$d/home/engine/licenses"; ln -s "$t" "$d/home/engine/licenses/go"; else ln -s "$t" "$d/home/engine/licenses"; fi
    bash -c "set -euo pipefail; . '$root/scripts/lib-install.sh'; home='$d/home'; oxs_install_go_licenses '$d/src/go'" >"$d/log" 2>&1 || true
    check "symlinked $2: target file mode untouched" "$(modeof "$t/f")" 400
    check "symlinked $2: target dir mode untouched" "$(modeof "$t")" 500
    check "symlinked $2: target content untouched" "$(cat "$t/f")" keep
    check "symlinked $2: target holds nothing new" "$(ls -A "$t")" f
    check "symlinked $2: fresh copy in the home" "$(cat "$d/home/engine/licenses/go/m/LICENSE")" new
    check "symlinked $2: licenses/go is a real directory" "$([ -d "$d/home/engine/licenses/go" ] && [ ! -L "$d/home/engine/licenses/go" ] && echo yes || echo no)" yes
    chmod 0700 "$t"
}
go_link_case go go
go_link_case licenses licenses
n=$(grep -cE '^[^#]*oxs_install_go_licenses "[$]root/licenses/go"' "$root/scripts/install-release.sh" || true)
check "install-release.sh installs the Go licences through oxs_install_go_licenses" "${n:-x}" 1

# --- M: a symlinked engine/licenses is replaced, not written through (#508) ----------------------------------
# ox-say owns engine/licenses; a symlink there (a stray manual edit) would send the staged licences into the
# target outside the home before oxs_install_go_licenses ever sees the link. oxs_install_engines drops the link
# and makes a real directory first, the same idiom oxs_install_go_licenses uses. The target stays writable here
# on purpose: the write-through this guards against is silent.
# Mutation (lib-install.sh): drop the `[ ! -L "$home/engine/licenses" ] || rm -f` line -> the licences land in
# the target -> "symlinked licenses dir: target holds nothing new" fails.
d="$tmp/liclink"; mkdir -p "$d/home/engine" "$d/target"
lic_pkg "$d/pkg" 0644 new-text
echo keep > "$d/target/f"
ln -s "$d/target" "$d/home/engine/licenses"
rc=0; lic_install "$d/home" "$d/pkg" || rc=$?
check "symlinked licenses dir: install completes" "$rc" 0
check "symlinked licenses dir: licenses is a real dir" "$([ -d "$d/home/engine/licenses" ] && [ ! -L "$d/home/engine/licenses" ] && echo yes || echo no)" yes
check "symlinked licenses dir: licence installed in the home" "$(cat "$d/home/engine/licenses/FluidAudio-fastcluster-LICENSE.md")" new-text
check "symlinked licenses dir: target holds nothing new" "$(ls -A "$d/target")" f
check "symlinked licenses dir: target content untouched" "$(cat "$d/target/f")" keep

# --- N: a kill mid-staging strands no .new (#508, review comment) --------------------------------------------
# The installers arm oxs_stage_abort_quiet on the EXIT trap for the staging stretch: a TERM (the app's wedged
# install timeout, Ctrl-C) ends the run with staged copies on disk, and the trap is what removes them. The mini
# installer below carries the same traps as install-release.sh; a cp that sleeps on its second call puts the
# TERM mid-stage, when the first .new already exists.
# Mutations: drop `oxs_stage_abort_quiet; ` from an installer's EXIT trap -> its "$s arms ..." check fails; drop
# the abort itself -> "a TERM mid-stage leaves no .new" fails.
for s in install.sh install-release.sh install-engine.sh; do
    n=$(grep -cE "^trap 'oxs_stage_abort_quiet" "$root/scripts/$s" || true)
    check "$s arms the stage abort on EXIT" "${n:-0}" 1
done
d="$tmp/stagekill"; mkdir -p "$d/out/licenses" "$d/home" "$d/bin"
echo x > "$d/out/licenses/x.LICENSE"
for bin in tts-server ox-stt ox-align ox-llm; do printf '#!/bin/sh\n' > "$d/out/$bin"; chmod +x "$d/out/$bin"; done
printf '#!/bin/sh\nn=$(( $(cat "$SK_N" 2>/dev/null || echo 0) + 1 )); echo "$n" > "$SK_N"; if [ "$n" -ge 2 ]; then echo $$ > "$SK_PID"; exec sleep 30; fi; exec /bin/cp "$@"\n' > "$d/bin/cp"
chmod +x "$d/bin/cp"
SK_N="$d/n" SK_PID="$d/sleep.pid" PATH="$d/bin:$PATH" bash -c "
    set -euo pipefail
    . '$root/scripts/lib-install.sh'
    home='$d/home'
    trap 'exit 143' TERM
    trap 'oxs_stage_abort_quiet' EXIT
    oxs_install_engines '$d/out'
" > "$d/log" 2>&1 &
kpid=$!
# the stub cp records its sleep's pid once the second copy starts: the first staged copy (tts-server) exists by then
for _ in 1 2 3 4 5 6 7 8 9 10; do [ -s "$d/sleep.pid" ] && break; sleep 1; done
# Signal the wrapper AND its sleeping child before waiting: bash runs its TERM trap only when the foreground child
# returns, so waiting on the wrapper alone would stall until the stub's sleep ended.
stop_stagekill() {
    kill -TERM "$kpid" 2>/dev/null || true
    if [ -s "$d/sleep.pid" ]; then kill "$(cat "$d/sleep.pid")" 2>/dev/null || true; fi
    wait "$kpid" 2>/dev/null || true
}
if [ -s "$d/sleep.pid" ] && [ -e "$d/home/engine/tts-server.new" ]; then
    stop_stagekill
    check "a TERM mid-stage leaves no .new" "$(find "$d/home" -name '*.new' | wc -l | tr -d ' ')" 0
    check "a TERM mid-stage replaced no engine" "$(find "$d/home/engine" -type f | wc -l | tr -d ' ')" 0
else
    stop_stagekill
    fail "no staged copy appeared within 10 s; cannot test a mid-stage kill: $(cat "$d/log")"
fi
# --- M2: a stage that fails after the symlink guard leaves the link and its target alone (#508) -----------------
# The licences are staged in a real directory beside the link and swapped in only once everything staged, so a
# licence that cannot be copied leaves engine/licenses a symlink to its untouched target.
# Mutation (lib-install.sh): remove the link up front again (`rm -f "$lic"` before staging) -> "licenses is still a
# symlink" fails.
if [ "$(id -u)" = 0 ]; then
    pass "failing stage behind a symlinked licenses dir: skipped as root (root reads mode 000)"
else
    d="$tmp/liclink-fail"; mkdir -p "$d/home/engine" "$d/target"
    lic_pkg "$d/pkg" 0644 new-text
    chmod 000 "$d/pkg/licenses/a b LICENSE.txt"
    echo keep > "$d/target/f"
    ln -s "$d/target" "$d/home/engine/licenses"
    rc=0; lic_install "$d/home" "$d/pkg" || rc=$?
    check "failing stage, symlinked licenses dir: install fails" "$([ "$rc" != 0 ] && echo failed || echo succeeded)" failed
    check "failing stage, symlinked licenses dir: licenses is still a symlink" "$([ -L "$d/home/engine/licenses" ] && echo yes || echo no)" yes
    check "failing stage, symlinked licenses dir: target untouched" "$(ls -A "$d/target" | tr '\n' ' ')" "f "
    check "failing stage, symlinked licenses dir: no stage directory left" "$(find "$d/home/engine" -name '.licenses.stage' | wc -l | tr -d ' ')" 0
fi

echo
if [ "$fails" -eq 0 ]; then
    echo "all checks passed"
else
    echo "$fails check(s) failed" >&2
    exit 1
fi
