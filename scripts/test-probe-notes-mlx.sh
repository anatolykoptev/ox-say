#!/bin/bash
# Test for scripts/probe-notes-mlx.sh without a model or a daemon: argument handling, --dry-run, the staged manifest and
# the nettop parser, on fixture text. Compatible with /bin/bash 3.2; needs jq.
#
# Run: bash scripts/test-probe-notes-mlx.sh
#
# Mutations that must turn this RED:
#   * probe: make nettop_remotes match no row (`$2 ~ /<->/` -> `/<->XX/`) -> both "remote is reported" rows fail
#   * probe: let --max-wall accept 0 (drop the `-gt 0` test) -> "--max-wall 0 is refused" fails
set -u

root=$(cd "$(dirname "$0")/.." && pwd -P)
probe="$root/scripts/probe-notes-mlx.sh"
tmp=$(mktemp -d "${TMPDIR:-/tmp}/ox-say-mlxgatetest.XXXXXX")
trap 'find "$tmp" -depth -delete 2>/dev/null || true' EXIT
fails=0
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
grep -q 'gate 240 s' "$tmp/out" && pass "the default wall gate is 240 s" || fail "the default wall gate is 240 s"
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

# nettop CSV (real `nettop -m tcp -L 1 -p` shapes): loopback only passes.
hdr='time,,interface,state,bytes_in,bytes_out,rx_dupe,rx_ooo,re-tx,rtt_avg,rcvsize,tx_win,tc_class,tc_mgt,cc_algo,P,C,R,W,arch,'
{
    echo "$hdr"
    echo '19:54:37.311623,python3.1234,,,0,0,0,0,0,,,,,,,,,,,,'
    echo '19:54:37.311591,tcp4 127.0.0.1:8098<->127.0.0.1:50122,lo0,Established,10,10,0,0,0,,,,BE,-,cubic,-,-,-,-,so,'
    echo '19:54:37.311592,tcp6 ::1.8098<->::1.50123,lo0,Established,10,10,0,0,0,,,,BE,-,cubic,-,-,-,-,so,'
    echo '19:54:37.311593,tcp4 *:8098<->*:*,,Listen,0,0,0,0,0,,,,,,,,,,,,'
} >"$tmp/loop.csv"
if out=$(bash "$probe" --parse-nettop "$tmp/loop.csv"); then [ -z "$out" ] && pass "loopback and listener rows pass" || fail "loopback rows printed: $out"; else fail "loopback and listener rows pass"; fi
{
    cat "$tmp/loop.csv"
    echo '19:54:37.311594,tcp4 192.168.1.5:50200<->93.184.216.34:443,en0,Established,1,1,0,0,0,,,,BE,-,cubic,-,-,-,-,so,'
} >"$tmp/v4.csv"
out=$(bash "$probe" --parse-nettop "$tmp/v4.csv"); r=$?
[ "$r" = 1 ] && [ "$out" = "93.184.216.34:443" ] && pass "a public IPv4 remote is reported" || fail "a public IPv4 remote is reported (rc=$r out=$out)"
{
    cat "$tmp/loop.csv"
    echo '19:54:37.311595,tcp6 2605:59c0:2161:f608:8cd0:c1b8:eeb9:940a.64383<->2606:4700:10::6814:179a.80,en0,Established,0,0,0,0,0,37.00 ms,132104,65535,BE,-,cubic,-,-,-,-,so,'
} >"$tmp/v6.csv"
out=$(bash "$probe" --parse-nettop "$tmp/v6.csv"); r=$?
[ "$r" = 1 ] && [ "$out" = "2606:4700:10::6814:179a.80" ] && pass "a public IPv6 remote is reported" || fail "a public IPv6 remote is reported (rc=$r out=$out)"
echo "$hdr" >"$tmp/empty.csv"
bash "$probe" --parse-nettop "$tmp/empty.csv" >/dev/null && pass "a header alone has no remote" || fail "a header alone has no remote"

[ "$fails" = 0 ] && echo "all ok" || { echo "$fails failed"; exit 1; }
