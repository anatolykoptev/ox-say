#!/bin/bash
# probe-notes-mlx.sh: the real-model release gate for the MLX notes engine (plan Task 9).
#
#   scripts/probe-notes-mlx.sh --ox-say <bin> --fixture <transcript.json> [--models-from <dir>]
#                              [--model-id <catalog id>] [--max-wall <seconds>] [--keep] [--dry-run]
#   scripts/probe-notes-mlx.sh --parse-nettop <file>      (the sampler's parser alone; used by the tests)
# Flags: --min-duration <seconds> (default 3000; lower = smoke run, never a gate pass).
#
# It runs ONE ISOLATED daemon: its own OX_SAY_HOME under a mktemp dir, its own loopback ports (five, never 8098, 8133,
# 8134 or 8188), HOME pointed at that dir, so the owner's installed OxSay, its models and its settings are never read
# or touched. Through that daemon's API it:
#   1. installs the engine pack and the default MLX model (the pack always through the real installer; with
#      --models-from <dir> the model files are seeded by the installer's own verified copy, OX_SAY_MODELS_FROM, so a
#      17 GB download is optional and the sha256 manifest check still runs);
#   2. stages the fixture as a finished meeting (a transcript.json: a JSON array of {speaker,s,e,text} turns, ~60 min)
#      and asks the daemon for its notes, measuring the wall time of that one job;
#   3. before timing, checks the effective model is the catalog's automatic MLX row (the id comes from the code, via
#      cmd/ox-say-gate-info) and /status says engine mlx; a disk fallback or a legacy engine fails the gate;
#   4. runs the F1 contract against the child with the PRODUCTION request (meeting.ChunkProbeBody: the real chunkSchema,
#      prompt and wire body): keyless request is 401; the schema request is HTTP 200 with no Warning, finish_reason
#      stop and one object with the schema's required keys; max_tokens 8 is 200 with finish_reason length; a malformed
#      request is HTTP 400 or 422 with a JSON {error} body; plus scripts/probe-notes-contract.sh's small schema;
#   5. samples `nettop -m tcp -L 1 -p <child pid>` every 2 s DURING the timed job (and, in a separate file, during F1);
#      the job window must hold at least one real peer row (a listener-only capture proves nothing) and no peer may be
#      non-loopback. The claim is about the TCP peers those samples saw, not about every packet;
#   6. stops the daemon and checks <RunDir>/omlx is gone.
# The daemon and every helper start under `env -i` with an allowlist (PATH, a private HOME and TMPDIR, LANG, the probe's own
# OX_SAY_* values, OX_SAY_MODELS_FROM only with --models-from): nothing the caller exported (OX_SAY_NOTES_MODEL,
# OX_SAY_ENGINE_LOG_DIR, ...) reaches it.
# The fixture must reach --min-duration (default 3000 s, 50 minutes); a shorter one is a smoke run and the table ends in
# "SMOKE RUN, NOT A GATE PASS" instead of PASS.
# It prints a PASS/FAIL table and exits non-zero on any FAIL. The temp home is removed at the end (--keep keeps it).
#
# The wall gate is --max-wall, default 600 s (the one place the default is written). The plan's "wall <= 90 s" was written
# before anything was measured. The shipped pipeline is the first pass plus the second look that fills the Details section
# (a glean call and a dedup call per chunk): on Inkling-2-Mini oQ4e with oMLX 0.8.4 on a 48 GB M-series Mac that took 7.1 to
# 7.2 minutes per 60 minutes of audio (ADDENDUM13, arm GDD), about 2.5 times the first pass alone (2.75-2.89 minutes). The
# fixture is about 66 minutes, so a normal run is near 475 s; 600 s keeps about 25% above it and still fails a real
# slowdown. The F1 probe's own requests run after the timed job, so they do not move the wall.
#
# Needs go (cmd/ox-say-gate-info), curl, jq, lsof, nettop (macOS) and an arm64 Mac with macOS 15 and 36 GB or more. No model is run by --dry-run,
# --parse-nettop or the tests. Compatible with /bin/bash 3.2.
set -u

root=$(cd "$(dirname "$0")/.." && pwd -P)
forbidden_ports="8098 8133 8134 8188"

usage() {
    cat >&2 <<'EOF'
usage: probe-notes-mlx.sh --ox-say <bin> --fixture <transcript.json> [--models-from <dir>] [--model-id <id>]
                          [--max-wall <seconds>] [--min-duration <seconds>] [--keep] [--dry-run]
       probe-notes-mlx.sh --parse-nettop <file>
       probe-notes-mlx.sh --emit-manifest <id> <fixture>
EOF
    exit 2
}

# nettop_summary <file>: one parse of a `nettop -L` CSV. Prints "peers=<N>" (the connection rows that are not listeners
# and have a real remote), then every non-loopback peer, one per line; exit 1 when any, 0 when none. A connection row's
# second field is "tcp4 <local>:<port><-><remote>:<port>" (IPv4) or "tcp6 <local>.<port><-><remote>.<port>" (IPv6, the port
# after the last dot); its fourth is the state. A listener (state Listen, remote "*") is not a peer. Loopback: 127.x, ::1,
# an IPv4-mapped 127.x, localhost. Process rows and the header carry no "<->" and are skipped.
nettop_summary() {
    awk -F, '
        $2 ~ /<->/ {
            conn = $2
            sub(/^[a-z0-9]+ +/, "", conn)
            n = index(conn, "<->")
            remote = substr(conn, n + 3)
            if ($4 == "Listen" || remote ~ /^\*/) next
            host = remote
            if (host ~ /^\[.*\]/) { sub(/\].*$/, "", host); sub(/^\[/, "", host) }
            else if (host ~ /^[0-9.]+:[0-9*]+$/) { sub(/:[0-9*]+$/, "", host) }
            else { sub(/\.[0-9*]+$/, "", host) }
            peers++
            if (host == "localhost" || host == "::1" || host ~ /^127\./ || host ~ /^::ffff:127\./) next
            bad[++nbad] = remote
        }
        END {
            printf "peers=%d\n", peers
            for (i = 1; i <= nbad; i++) print bad[i]
            exit (nbad > 0)
        }' "$1"
}

# emit_manifest <id> <fixture>: the meeting.json of the staged meeting, finished, with the transcript's own duration.
# The one definition; internal/meeting's test loads exactly this output through the real Store.
emit_manifest() {
    local now dur
    now=$(date -u +%Y-%m-%dT%H:%M:%SZ)
    dur=$(jq '[.[].e] | max' "$2")
    jq -n --arg id "$1" --arg now "$now" --argjson dur "$dur" \
        '{version:1,id:$id,title:"mlx release gate",source:"manual",started:$now,ended:$now,status:"done",
          labels:{me:"Me",them:"Them"},duration_s:$dur}'
}

if [ "${1:-}" = "--emit-manifest" ]; then
    [ "$#" = 3 ] && [ -f "$3" ] || usage
    emit_manifest "$2" "$3"
    exit 0
fi

if [ "${1:-}" = "--parse-nettop" ]; then
    [ "$#" = 2 ] && [ -f "$2" ] || usage
    nettop_summary "$2"
    exit $?
fi

ox_say=
fixture=
models_from=
model_id=
max_wall=600
min_duration=3000
keep=0
dry=0
while [ $# -gt 0 ]; do
    case $1 in
    --ox-say) [ $# -ge 2 ] || usage; ox_say=$2; shift 2 ;;
    --fixture) [ $# -ge 2 ] || usage; fixture=$2; shift 2 ;;
    --models-from) [ $# -ge 2 ] || usage; models_from=$2; shift 2 ;;
    --model-id) [ $# -ge 2 ] || usage; model_id=$2; shift 2 ;;
    --max-wall) [ $# -ge 2 ] || usage; max_wall=$2; shift 2 ;;
    --min-duration) [ $# -ge 2 ] || usage; min_duration=$2; shift 2 ;;
    --keep) keep=1; shift ;;
    --dry-run) dry=1; shift ;;
    *) usage ;;
    esac
done

die() { echo "probe-notes-mlx: $*" >&2; exit 2; }

[ -n "$ox_say" ] || die "--ox-say <bin> is required"
[ -n "$fixture" ] || die "--fixture <transcript.json> is required"
case $max_wall in
'' | *[!0-9]*) die "--max-wall wants whole seconds, got '$max_wall'" ;;
esac
[ "$max_wall" -gt 0 ] || die "--max-wall must be above 0"
case $min_duration in
'' | *[!0-9]*) die "--min-duration wants whole seconds, got '$min_duration'" ;;
esac
[ "$min_duration" -gt 0 ] || die "--min-duration must be above 0"
case $model_id in
*[!A-Za-z0-9._-]*) die "--model-id has characters a catalog id never has" ;;
esac
for tool in curl jq lsof; do
    command -v "$tool" >/dev/null 2>&1 || die "$tool not found"
done
[ -x "$ox_say" ] || die "--ox-say $ox_say is not an executable file"
[ -f "$fixture" ] || die "--fixture $fixture is not a file"
jq -e 'type == "array" and length > 0 and all(.[]; (.speaker | type == "string") and (.s | type == "number") and (.e | type == "number") and (.text | type == "string"))' "$fixture" >/dev/null 2>&1 ||
    die "--fixture must be a JSON array of {speaker,s,e,text} turns (a transcript.json)"
fix_dur=$(jq '[.[].e] | max | floor' "$fixture")
smoke=0
if [ "$fix_dur" -lt 3000 ] || [ "$min_duration" -lt 3000 ]; then smoke=1; fi
[ "$fix_dur" -ge "$min_duration" ] || die "--fixture ends at ${fix_dur} s, below --min-duration ${min_duration} s (a gate needs a meeting of about 60 minutes: at least 3000 s)"
if [ -n "$models_from" ]; then
    [ -d "$models_from" ] || die "--models-from $models_from is not a directory"
fi
[ -f "$root/scripts/fetch-models.sh" ] || die "scripts/fetch-models.sh not found next to this script"
command -v go >/dev/null 2>&1 || die "go not found (cmd/ox-say-gate-info supplies the production request and the default model id)"
if [ "$dry" = 0 ]; then
    command -v nettop >/dev/null 2>&1 || die "nettop not found (macOS only)"
fi

plan() {
    cat <<EOF
plan (isolated daemon, nothing of the installed OxSay is read):
  1. mktemp home; five free loopback ports (never $forbidden_ports); copy scripts/fetch-models.sh into it
  2. start under env -i (PATH, private HOME and TMPDIR, LANG, OX_SAY_HOME and the five OX_SAY_*PORT values$([ -n "$models_from" ] && echo ", OX_SAY_MODELS_FROM=$models_from")); no other OX_SAY_* from the caller: $ox_say serve
  3. install the engine pack + ${model_id:-the automatic default model} through POST /v1/meetings/notes-model/install; wait for /status
  3b. require the effective model to be the catalog's automatic MLX row and /status engine mlx, before timing
  4. stage the fixture ($(jq 'length' "$fixture") turns) as a finished meeting; POST /v1/meetings/<id>/notes; wall of that job, gate ${max_wall} s
  5. sample nettop -m tcp -L 1 -p <child pid> every 2 s; any non-loopback remote fails
  6. F1 against the child with the production chunk request: keyless 401, schema 200/no Warning/stop/required keys, length at max_tokens 8, malformed 400|422 + {error}; probe-notes-contract.sh as well
  7. stop the daemon; <home>/run/omlx must be gone
  8. print the table; remove the temp home$([ "$keep" = 1 ] && echo " (kept: --keep)")
EOF
}

if [ "$dry" = 1 ]; then
    plan
    [ "$smoke" = 1 ] && echo "SMOKE RUN: this fixture or --min-duration is below 50 minutes; the result is NOT A GATE PASS"
    echo "dry run: arguments ok, nothing started"
    exit 0
fi

tmp=$(mktemp -d "${TMPDIR:-/tmp}/ox-say-mlxgate.XXXXXX") || die "cannot make a temp dir"
home=$tmp/home
mkdir -p "$home" "$tmp/tmp"
# The environment of the daemon and of every helper that writes files: an allowlist, nothing inherited from the caller.
cenv=(env -i PATH="$PATH" HOME="$home" TMPDIR="$tmp/tmp" LANG="${LANG:-en_US.UTF-8}")
daemon_pid=
sampler_pid=
results=
fails=0
record() { # record PASS|FAIL <name> <detail>
    results="${results}$1|$2|$3
"
    [ "$1" = PASS ] || fails=$((fails + 1))
}

cleanup() {
    [ -n "$sampler_pid" ] && kill "$sampler_pid" 2>/dev/null
    if [ -n "$daemon_pid" ] && kill -0 "$daemon_pid" 2>/dev/null; then
        kill "$daemon_pid" 2>/dev/null
        for _ in 1 2 3 4 5 6 7 8 9 10; do kill -0 "$daemon_pid" 2>/dev/null || break; sleep 1; done
    fi
    # Only our own mktemp dir, only by its prefix.
    case $tmp in
    */ox-say-mlxgate.*) [ "$keep" = 1 ] || find "$tmp" -depth -delete 2>/dev/null ;;
    esac
}
trap cleanup EXIT

port_free() { ! lsof -nP -iTCP:"$1" -sTCP:LISTEN >/dev/null 2>&1; }
ports=
pick_ports() {
    local want=5 p tries=0
    while [ "$want" -gt 0 ] && [ "$tries" -lt 500 ]; do
        tries=$((tries + 1))
        p=$((18200 + (RANDOM % 700)))
        case " $forbidden_ports $ports " in *" $p "*) continue ;; esac
        port_free "$p" || continue
        ports="$ports $p"
        want=$((want - 1))
    done
    [ "$want" = 0 ] || die "could not find five free loopback ports"
}
pick_ports
set -- $ports
addr_port=$1 engine_port=$2 stt_port=$3 vox_port=$4 notes_port=$5
base="http://127.0.0.1:$addr_port"

cp "$root/scripts/fetch-models.sh" "$home/fetch-models.sh"
chmod 0755 "$home/fetch-models.sh"

env_args=(OX_SAY_HOME="$home" OX_SAY_ADDR="127.0.0.1:$addr_port" OX_SAY_ENGINE_PORT="$engine_port"
    OX_SAY_STT_PORT="$stt_port" OX_SAY_VOXCPM2_PORT="$vox_port" OX_SAY_NOTES_PORT="$notes_port")
[ -n "$models_from" ] && env_args+=(OX_SAY_MODELS_FROM="$models_from")
"${cenv[@]}" "${env_args[@]}" "$ox_say" serve >"$tmp/daemon.log" 2>&1 &
daemon_pid=$!

up=0
for _ in $(seq 1 60); do
    curl -fsS -m 2 "$base/health" >/dev/null 2>&1 && { up=1; break; }
    kill -0 "$daemon_pid" 2>/dev/null || break
    sleep 1
done
if [ "$up" = 0 ]; then
    record FAIL daemon "the isolated daemon did not answer /health (see $tmp/daemon.log; --keep keeps it)"
    keep=1
fi

jget() { curl -fsS -m 10 "$base$1" 2>/dev/null; }

# ---- 1. install the pack + the default model through the API
if [ "$up" = 1 ]; then
    body='{}'
    [ -n "$model_id" ] && body=$(jq -nc --arg id "$model_id" '{id:$id}')
    code=$(curl -s -o "$tmp/install.json" -w '%{http_code}' -m 30 -X POST -H 'Content-Type: application/json' -d "$body" "$base/v1/meetings/notes-model/install")
    if [ "$code" != 202 ]; then
        record FAIL install "POST install answered $code: $(jq -r '.error // .message // empty' "$tmp/install.json" 2>/dev/null | head -c 200)"
    else
        done_=0
        for _ in $(seq 1 1800); do
            st=$(jget /status) || st=
            if [ -n "$st" ] && [ "$(printf '%s' "$st" | jq -r '.notes.installing // false')" = false ]; then done_=1; break; fi
            sleep 2
        done
        ierr=$(printf '%s' "$st" | jq -r '.notes.install_error // empty')
        installed=$(jget /v1/meetings/notes-model | jq -r '.installed // false')
        if [ "$done_" = 1 ] && [ -z "$ierr" ] && [ "$installed" = true ]; then
            record PASS install "pack and $(jget /v1/meetings/notes-model | jq -r '.model // "model"') installed"
        else
            record FAIL install "installed=$installed error='${ierr:0:200}' finished=$done_"
        fi
    fi
fi

# ---- 1b. the workload must be the shipped one: the catalog's automatic MLX row on the mlx engine, not a fallback
if [ "$fails" = 0 ] && [ "$up" = 1 ]; then
    want_id=$(cd "$root" && go run ./cmd/ox-say-gate-info default-mlx-id 2>"$tmp/gateinfo.err")
    got_id=$(jget /v1/meetings/notes-model | jq -r '.model // empty')
    got_engine=$(jget /status | jq -r '.notes.engine // empty')
    got_fb=$(jget /status | jq -r '.notes.fallback // empty')
    if [ -n "$want_id" ] && [ "$got_id" = "$want_id" ] && [ "$got_engine" = mlx ] && [ -z "$got_fb" ] && { [ -z "$model_id" ] || [ "$model_id" = "$want_id" ]; }; then
        record PASS workload "effective model $got_id on engine mlx (the catalog default)"
    else
        record FAIL workload "effective model '$got_id' engine '$got_engine' fallback '$got_fb', want '${want_id:-?}' on mlx with no fallback ($(head -c 120 "$tmp/gateinfo.err" 2>/dev/null))"
    fi
fi

# ---- 2. the fixture as a finished meeting, then the notes job
mid=
if [ "$fails" = 0 ] && [ "$up" = 1 ]; then
    stamp=$(date -u +%Y%m%d-%H%M%S)
    mid="$stamp-$(printf '%06x' $((RANDOM * 256 + RANDOM % 256)))"
    mdir="$home/meetings/$mid"
    mkdir -p "$home/meetings" && mkdir -m 0700 "$mdir"
    emit_manifest "$mid" "$fixture" >"$mdir/meeting.json"
    cp "$fixture" "$mdir/transcript.json"

    start_sampler() { # start_sampler <csv>: samples the child on the notes port every 2 s until stop_sampler
        : >"$1"
        : >"$tmp/stop-sampler"
        (
            while [ -f "$tmp/stop-sampler" ]; do
                cpid=$(lsof -nP -iTCP:"$notes_port" -sTCP:LISTEN -t 2>/dev/null | head -1)
                [ -n "$cpid" ] && nettop -m tcp -L 1 -p "$cpid" >>"$1" 2>/dev/null
                sleep 2
            done
        ) &
        sampler_pid=$!
    }
    stop_sampler() {
        rm -f "$tmp/stop-sampler"
        [ -n "$sampler_pid" ] && wait "$sampler_pid" 2>/dev/null
        sampler_pid=
    }
    start_sampler "$tmp/nettop-job.csv"

    t0=$(date +%s)
    code=$(curl -s -o "$tmp/notes.json" -w '%{http_code}' -m 30 -X POST -H 'Content-Type: application/json' -d '{}' "$base/v1/meetings/$mid/notes")
    final=
    if [ "$code" = 202 ]; then
        for _ in $(seq 1 3600); do
            final=$(jget "/v1/meetings/$mid" | jq -r '.status // empty')
            # done: notes written. failed: the job failed. transcribed: the notes stage failed and the meeting went back to its
            # transcript (the notes engine could not run): the wait ends there as well, it would not change.
            case $final in done | failed | transcribed) break ;; esac
            sleep 1
        done
    fi
    t1=$(date +%s)
    wall=$((t1 - t0))
    stop_sampler # the job window ends with the job; F1 samples into its own file below
    start_sampler "$tmp/nettop-f1.csv"
    if [ "$code" != 202 ]; then
        record FAIL notes "POST notes answered $code"
    elif [ "$final" != done ]; then
        mdetail=$(jget "/v1/meetings/$mid" | jq -r '[.notes_pending // empty, .fail_reason // empty, .error // empty] | map(select(. != "")) | join(" / ")' | head -c 200)
        record FAIL notes "the meeting ended as '${final:-timeout}' after ${wall} s${mdetail:+ ($mdetail)}"
    else
        record PASS notes "notes written (status done)"
    fi
    if [ "$final" = done ] && [ "$wall" -le "$max_wall" ]; then
        record PASS wall "${wall} s (gate ${max_wall} s)"
    else
        record FAIL wall "${wall} s (gate ${max_wall} s)"
    fi

    # ---- F1 against the child, while it is still resident
    cpid=$(lsof -nP -iTCP:"$notes_port" -sTCP:LISTEN -t 2>/dev/null | head -1)
    keyfile="$home/run/notes.key"
    if [ -z "$cpid" ] || [ ! -r "$keyfile" ]; then
        record FAIL f1 "no resident child on the notes port (pid '${cpid:-none}') or no key file; run F1 while it is up"
    else
        nbase="http://127.0.0.1:$notes_port"
        k=$(head -c 200 "$keyfile" | tr -d '\r\n')
        # keyless
        kc=$(curl -s -o /dev/null -w '%{http_code}' -m 20 -X POST "$nbase/v1/chat/completions" -H 'Content-Type: application/json' \
            -d '{"model":"x","messages":[{"role":"user","content":"hi"}]}')
        [ "$kc" = 401 ] && record PASS f1-keyless "401 without a key" || record FAIL f1-keyless "keyless request answered $kc, want 401"
        # model id, key via curl config on stdin
        mdl=$(printf 'header = "Authorization: Bearer %s"\n' "$k" | curl --noproxy '*' -s -m 20 --config - "$nbase/v1/models" | jq -r '.data[0].id // empty')
        if [ -z "$mdl" ]; then
            record FAIL f1-contract "the child lists no model"
        else
            if "${cenv[@]}" OX_MLX_GATE_KEY="$k" bash "$root/scripts/probe-notes-contract.sh" "$nbase" "$mdl" OX_MLX_GATE_KEY >"$tmp/f1.out" 2>&1; then
                record PASS f1-contract "json_schema: 200, no Warning, finish_reason stop, one object"
            else
                record FAIL f1-contract "$(tr '\n' ' ' <"$tmp/f1.out" | head -c 200)"
            fi
            # The production request: the real chunkSchema, prompt and wire body (meeting.ChunkProbeBody).
            pbody=$(cd "$root" && go run ./cmd/ox-say-gate-info body "$mdl" 2>"$tmp/gateinfo.err")
            if [ -z "$pbody" ] || ! printf '%s' "$pbody" | jq -e '.response_format.json_schema.schema.required | length > 0' >/dev/null 2>&1; then
                record FAIL f1-schema "cannot build the production request: $(head -c 120 "$tmp/gateinfo.err")"
            else
                post() { # post <body> <out-prefix>: status in $pst; headers and body in files
                    pst=$(printf 'header = "Authorization: Bearer %s"\n' "$k" | curl --noproxy '*' -s -o "$2.body" -D "$2.hdr" -w '%{http_code}' -m 600 \
                        --config - -X POST "$nbase/v1/chat/completions" -H 'Content-Type: application/json' -d "$1") || pst=000
                }
                post "$pbody" "$tmp/f1s"
                reqkeys=$(printf '%s' "$pbody" | jq -c '.response_format.json_schema.schema.required')
                if [ "$pst" = 200 ] && ! grep -qi '^warning:' "$tmp/f1s.hdr" &&
                    jq -se --argjson req "$reqkeys" 'length == 1 and (.[0].choices[0].finish_reason == "stop") and
                        ((.[0].choices[0].message.content | fromjson) as $o | ($o | type == "object") and ($req | all(. as $k | $o | has($k))))' "$tmp/f1s.body" >/dev/null 2>&1; then
                    record PASS f1-schema "production chunkSchema: 200, no Warning, finish_reason stop, an object with $reqkeys"
                else
                    record FAIL f1-schema "production chunkSchema request: HTTP $pst, warning=$(grep -ci '^warning:' "$tmp/f1s.hdr"), or not stop/object/required keys"
                fi
                post "$(printf '%s' "$pbody" | jq -c '.max_tokens = 8')" "$tmp/f1l"
                fr=$(jq -r '.choices[0].finish_reason // empty' "$tmp/f1l.body" 2>/dev/null)
                [ "$pst" = 200 ] && [ "$fr" = length ] && record PASS f1-length "HTTP 200, finish_reason length at max_tokens 8" || record FAIL f1-length "HTTP $pst, finish_reason '$fr', want 200 and length"
                post "$(printf '%s' "$pbody" | jq -c 'del(.messages)')" "$tmp/f1e"
                if { [ "$pst" = 400 ] || [ "$pst" = 422 ]; } && jq -e 'type == "object" and has("error")' "$tmp/f1e.body" >/dev/null 2>&1; then
                    record PASS f1-error-shape "a request without messages: HTTP $pst and a JSON {error} body"
                else
                    record FAIL f1-error-shape "a request without messages: HTTP $pst (want 400 or 422) and a JSON {error} body"
                fi
            fi
        fi
    fi

    # ---- loopback only, from the parser that also counts the peers it saw
    stop_sampler
    for w in job f1; do
        out=$(nettop_summary "$tmp/nettop-$w.csv" 2>"$tmp/parse-$w.err"); prc=$?
        peers=$(printf '%s\n' "$out" | sed -n 's/^peers=//p' | head -1)
        bad=$(printf '%s\n' "$out" | sed 1d)
        if [ "$prc" -gt 1 ] || [ -z "$peers" ]; then
            record FAIL "loopback-$w" "the nettop parser failed (exit $prc)"
        elif [ -n "$bad" ]; then
            record FAIL "loopback-$w" "non-loopback peer(s): $(printf '%s' "$bad" | sort -u | head -3 | tr '\n' ' ')"
        elif [ "$w" = job ] && [ "$peers" -lt 1 ]; then
            record FAIL "loopback-$w" "no peer connection of the child was sampled during the timed job (a listener alone proves nothing)"
        else
            record PASS "loopback-$w" "$peers peer row(s) sampled, none outside loopback"
        fi
    done
fi

# ---- stop, then the base path
if [ -n "$daemon_pid" ] && kill -0 "$daemon_pid" 2>/dev/null; then
    kill "$daemon_pid" 2>/dev/null
    for _ in $(seq 1 30); do kill -0 "$daemon_pid" 2>/dev/null || break; sleep 1; done
fi
if [ "$up" = 1 ]; then
    if [ -e "$home/run/omlx" ]; then
        record FAIL base-path "$home/run/omlx is still there after stop"
    else
        record PASS base-path "<RunDir>/omlx is gone after stop"
    fi
fi

printf '\n%-5s %-16s %s\n' RESULT CHECK DETAIL
printf '%s' "$results" | while IFS='|' read -r r n d; do
    [ -n "$r" ] && printf '%-5s %-16s %s\n' "$r" "$n" "$d"
done
if [ "$fails" = 0 ]; then
    if [ "${smoke:-0}" = 1 ]; then
        echo "SMOKE RUN, NOT A GATE PASS (the fixture or --min-duration is below 50 minutes)"
        exit 0
    fi
    echo "PASS"
    exit 0
fi
echo "FAIL ($fails)"
exit 1
