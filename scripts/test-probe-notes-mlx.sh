#!/bin/bash
# Test for scripts/probe-notes-mlx.sh without a model or a daemon: argument handling, --dry-run, the staged manifest and
# the nettop parser, on fixture text. Compatible with /bin/bash 3.2; needs jq.
#
# Run: bash scripts/test-probe-notes-mlx.sh
#
# The probe's own mktemp dirs stay inside this test's scratch dir (no ox-say-mlxgate.* is left in the caller's TMPDIR).
# Mutations that must turn this RED:
#   * probe: make nettop_summary match no row (`$2 ~ /<->/` -> `/<->XX/`) -> the peer-count and both "reported" rows fail
#   * probe: count a Listen row as a peer (drop `$4 == "Listen" ||`) -> "a listener-only capture has zero peers" fails
#   * probe: let --max-wall accept 0 (drop the `-gt 0` test) -> "--max-wall 0 is refused" fails
#   * probe: start the daemon without `env -i` (cenv) -> "nothing hostile from the caller reaches the daemon" fails
#   * probe: drop the --min-duration comparison -> "a 2-minute fixture is refused by default" fails
set -u

root=$(cd "$(dirname "$0")/.." && pwd -P)
probe="$root/scripts/probe-notes-mlx.sh"
tmp=$(mktemp -d "${TMPDIR:-/tmp}/ox-say-mlxgatetest.XXXXXX")
trap 'find "$tmp" -depth -delete 2>/dev/null || true' EXIT
fails=0
# The probe makes its own mktemp dir under $TMPDIR (and keeps it when the daemon never came up): point TMPDIR at a scratch
# directory inside this test's own, so the trap below removes whatever the runs leave.
mkdir -p "$tmp/scratch"
export TMPDIR="$tmp/scratch"
pass() { printf 'ok   %s\n' "$1"; }
fail() { printf 'FAIL %s\n' "$1"; fails=$((fails + 1)); }

printf '[{"speaker":"me","s":0,"e":5.5,"text":"hello"},{"speaker":"them","s":5.5,"e":3600.25,"text":"world"}]' >"$tmp/fx.json"
printf 'not a transcript' >"$tmp/bad.json"
printf '[{"speaker":"me","text":"no times"}]' >"$tmp/shape.json"
printf '#!/bin/sh\nexit 0\n' >"$tmp/bin"
chmod +x "$tmp/bin"
mkdir "$tmp/models"

rc() { bash "$probe" "$@" >"$tmp/out" 2>"$tmp/err"; echo $?; }

[ "$(rc --dry-run --ox-say "$tmp/bin" --fixture "$tmp/fx.json")" = 0 ] && pass "a dry run with valid arguments exits 0" || fail "a dry run with valid arguments exits 0"
grep -q '2 turns' "$tmp/out" && pass "the plan counts the fixture's turns" || fail "the plan counts the fixture's turns"
grep -q '8098 8133 8134 8188' "$tmp/out" && pass "plan names the forbidden ports" || fail "plan names the forbidden ports"
grep -q 'gate 600 s' "$tmp/out" && pass "the default wall gate is 600 s" || fail "the default wall gate is 600 s"
[ "$(rc --dry-run --ox-say "$tmp/bin" --fixture "$tmp/fx.json" --max-wall 90 --models-from "$tmp/models")" = 0 ] && grep -q 'gate 90 s' "$tmp/out" && grep -q "OX_SAY_MODELS_FROM=$tmp/models" "$tmp/out" && pass "--max-wall and --models-from reach the plan" || fail "--max-wall and --models-from reach the plan"

[ "$(rc --dry-run --fixture "$tmp/fx.json")" = 2 ] && pass "no --ox-say is a usage error" || fail "no --ox-say is a usage error"
[ "$(rc --dry-run --ox-say "$tmp/bin")" = 2 ] && pass "no --fixture is a usage error" || fail "no --fixture is a usage error"
[ "$(rc --dry-run --ox-say "$tmp/nope" --fixture "$tmp/fx.json")" = 2 ] && pass "a missing binary is refused" || fail "a missing binary is refused"
[ "$(rc --dry-run --ox-say "$tmp/bin" --fixture "$tmp/bad.json")" = 2 ] && pass "a fixture that is not a transcript is refused" || fail "a fixture that is not a transcript is refused"
[ "$(rc --dry-run --ox-say "$tmp/bin" --fixture "$tmp/shape.json")" = 2 ] && pass "turns without times are refused" || fail "turns without times are refused"
[ "$(rc --dry-run --ox-say "$tmp/bin" --fixture "$tmp/fx.json" --max-wall 0)" = 2 ] && pass "--max-wall 0 is refused" || fail "--max-wall 0 is refused"
[ "$(rc --dry-run --ox-say "$tmp/bin" --fixture "$tmp/fx.json" --max-wall 3x)" = 2 ] && pass "--max-wall 3x is refused" || fail "--max-wall 3x is refused"
[ "$(rc --dry-run --ox-say "$tmp/bin" --fixture "$tmp/fx.json" --models-from "$tmp/nodir")" = 2 ] && pass "a missing --models-from is refused" || fail "a missing --models-from is refused"
[ "$(rc --dry-run --ox-say "$tmp/bin" --fixture "$tmp/fx.json" --model-id 'a;b')" = 2 ] && pass "a model id with shell characters is refused" || fail "a model id with shell characters is refused"
[ "$(rc --bogus)" = 2 ] && pass "an unknown flag is a usage error" || fail "an unknown flag is a usage error"

# The staged manifest: one source with the Go test; here its shape.
m=$(bash "$probe" --emit-manifest 20260101-000000-abcdef "$tmp/fx.json")
[ "$(printf '%s' "$m" | jq -r '[.id, .status, .duration_s] | @tsv')" = "$(printf '20260101-000000-abcdef\tdone\t3600.25')" ] && pass "the staged manifest is a finished meeting of the fixture's duration" || fail "the staged manifest is a finished meeting of the fixture's duration: $m"

# A short fixture is not a gate: refused by default, a smoke run (never a gate pass) when --min-duration is lowered.
printf '[{"speaker":"me","s":0,"e":120,"text":"hello"}]' >"$tmp/short.json"
[ "$(rc --dry-run --ox-say "$tmp/bin" --fixture "$tmp/short.json")" = 2 ] && grep -q 'below --min-duration' "$tmp/err" && pass "a 2-minute fixture is refused by default" || fail "a 2-minute fixture is refused by default"
[ "$(rc --dry-run --ox-say "$tmp/bin" --fixture "$tmp/short.json" --min-duration 60)" = 0 ] && grep -q 'NOT A GATE PASS' "$tmp/out" && pass "a lowered --min-duration is a smoke run, marked NOT A GATE PASS" || fail "a lowered --min-duration is a smoke run, marked NOT A GATE PASS"
grep -q 'NOT A GATE PASS' <(bash "$probe" --dry-run --ox-say "$tmp/bin" --fixture "$tmp/fx.json" 2>&1) && fail "a 60-minute fixture is not marked smoke" || pass "a 60-minute fixture is not marked smoke"

# The daemon's environment is an allowlist: a stub binary dumps what it receives, with hostile OX_SAY_* in the caller.
cat >"$tmp/stub" <<STUB
#!/bin/sh
env | sort >"$tmp/dump"
exit 0
STUB
chmod +x "$tmp/stub"
OX_SAY_NOTES_MODEL=/hostile/model.gguf OX_SAY_ENGINE_LOG_DIR=/hostile/logs OX_SAY_NOTES_PORT=8098 SECRET_TOKEN=hostile-token \
    bash "$probe" --ox-say "$tmp/stub" --fixture "$tmp/fx.json" >"$tmp/out" 2>&1 || true
if [ ! -s "$tmp/dump" ]; then
    fail "the stub daemon was started (no env dump; output: $(head -c 300 "$tmp/out"))"
else
    ! grep -q 'hostile' "$tmp/dump" && ! grep -q '^SECRET_TOKEN=' "$tmp/dump" && pass "nothing hostile from the caller reaches the daemon" || fail "caller environment leaked: $(grep -E 'hostile|SECRET' "$tmp/dump" | tr '\n' ' ')"
    ! grep -q '^OX_SAY_NOTES_PORT=8098$' "$tmp/dump" && grep -q '^OX_SAY_NOTES_PORT=' "$tmp/dump" && pass "the probe sets its own notes port" || fail "the probe's own notes port is missing or the hostile one"
    for v in OX_SAY_HOME OX_SAY_ADDR OX_SAY_ENGINE_PORT OX_SAY_STT_PORT OX_SAY_VOXCPM2_PORT HOME TMPDIR PATH; do
        grep -q "^$v=" "$tmp/dump" || fail "the daemon lacks $v"
    done
    h=$(sed -n 's/^HOME=//p' "$tmp/dump"); t=$(sed -n 's/^TMPDIR=//p' "$tmp/dump"); oh=$(sed -n 's/^OX_SAY_HOME=//p' "$tmp/dump")
    case $h in */ox-say-mlxgate.*/home) pass "HOME is the private temp home" ;; *) fail "HOME = $h" ;; esac
    [ "$oh" = "$h" ] && pass "OX_SAY_HOME is that home" || fail "OX_SAY_HOME = $oh"
    case $t in */ox-say-mlxgate.*/tmp) pass "TMPDIR is private" ;; *) fail "TMPDIR = $t" ;; esac
    ! grep -q '^OX_SAY_MODELS_FROM=' "$tmp/dump" && pass "OX_SAY_MODELS_FROM is absent without --models-from" || fail "OX_SAY_MODELS_FROM leaked"
    n=$(grep -c . "$tmp/dump"); [ "$n" -le 14 ] && pass "the environment is small ($n variables)" || fail "the environment has $n variables"
fi
rm -f "$tmp/dump"
bash "$probe" --ox-say "$tmp/stub" --fixture "$tmp/fx.json" --models-from "$tmp/models" >"$tmp/out" 2>&1 || true
grep -q "^OX_SAY_MODELS_FROM=$tmp/models\$" "$tmp/dump" && pass "--models-from reaches the daemon as OX_SAY_MODELS_FROM" || fail "--models-from does not reach the daemon"

# nettop CSV (real `nettop -m tcp -L 1 -p` shapes): one parser counts the peers and reports the non-loopback ones.
hdr='time,,interface,state,bytes_in,bytes_out,rx_dupe,rx_ooo,re-tx,rtt_avg,rcvsize,tx_win,tc_class,tc_mgt,cc_algo,P,C,R,W,arch,'
listener='19:54:37.311593,tcp4 *:8098<->*:*,,Listen,0,0,0,0,0,,,,,,,,,,,,'
peer4='19:54:37.311591,tcp4 127.0.0.1:8098<->127.0.0.1:50122,lo0,Established,10,10,0,0,0,,,,BE,-,cubic,-,-,-,-,so,'
peer6='19:54:37.311592,tcp6 ::1.8098<->::1.50123,lo0,Established,10,10,0,0,0,,,,BE,-,cubic,-,-,-,-,so,'
out4='19:54:37.311594,tcp4 192.168.1.5:50200<->93.184.216.34:443,en0,Established,1,1,0,0,0,,,,BE,-,cubic,-,-,-,-,so,'
out6='19:54:37.311595,tcp6 2605:59c0:2161:f608:8cd0:c1b8:eeb9:940a.64383<->2606:4700:10::6814:179a.80,en0,Established,0,0,0,0,0,37.00 ms,132104,65535,BE,-,cubic,-,-,-,-,so,'
proc='19:54:37.311623,python3.1234,,,0,0,0,0,0,,,,,,,,,,,,'
cap() { printf '%s\n' "$hdr" "$@" >"$tmp/cap.csv"; }
parse() { out=$(bash "$probe" --parse-nettop "$tmp/cap.csv"); r=$?; }

cap "$proc" "$listener" "$peer4" "$peer6"; parse
[ "$r" = 0 ] && [ "$out" = "peers=2" ] && pass "loopback peers are counted and pass (the listener is not a peer)" || fail "loopback peers: rc=$r out=$out"
cap "$proc" "$listener"; parse
[ "$r" = 0 ] && [ "$out" = "peers=0" ] && pass "a listener-only capture has zero peers" || fail "listener-only: rc=$r out=$out"
cap "$proc" "$listener" "$peer4" "$out4"; parse
[ "$r" = 1 ] && [ "$out" = "$(printf 'peers=2\n93.184.216.34:443')" ] && pass "a mixed capture counts both and reports the public IPv4 peer" || fail "mixed IPv4: rc=$r out=$out"
cap "$peer6" "$out6"; parse
[ "$r" = 1 ] && [ "$out" = "$(printf 'peers=2\n2606:4700:10::6814:179a.80')" ] && pass "a public IPv6 peer is reported" || fail "IPv6: rc=$r out=$out"
cap; parse
[ "$r" = 0 ] && [ "$out" = "peers=0" ] && pass "a header alone has zero peers" || fail "header alone: rc=$r out=$out"
bash "$probe" --parse-nettop "$tmp/missing.csv" >/dev/null 2>&1; [ $? = 2 ] && pass "a missing capture file is a usage error, not a pass" || fail "a missing capture file is a usage error"

[ "$fails" = 0 ] && echo "all ok" || { echo "$fails failed"; exit 1; }
