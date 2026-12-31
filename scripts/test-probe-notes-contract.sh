#!/bin/bash
# The F1 probe must apply the daemon's acceptance rules (HTTPChat.Complete) and never leak: it runs the real
# probe-notes-contract.sh and real curl against a local listener whose answer is picked by the model id, so each
# fixture is one way a server can look healthy while it is not. Every row but "ok" must FAIL (exit 1); "ok" must PASS.
# The bearer key must stay out of curl's argv (ps shows it) and the Warning text must stay out of the output.
# Compatible with /bin/bash 3.2; needs python3, curl and jq (fails without them; CI has all three).
#
# Run: bash scripts/test-probe-notes-contract.sh
#
# Mutations that must turn this RED:
#   * probe: put the key back into curl's argv (-H "Authorization: Bearer ...") -> "key stays out of curl's argv" fails
#   * probe: print the Warning value -> "the Warning text is not printed" fails
#   * probe: read only the first Warning header (awk ... exit) -> "empty first Warning, real second" fails
#   * probe: drop the finish_reason check -> "finish_reason length" fails
#   * probe: take jq -e on the last document of the content (no -s) -> "content null then object" fails
#   * probe: drop --noproxy -> "a proxy in the environment is not asked for a loopback server" fails
set -u

root=$(cd "$(dirname "$0")/.." && pwd -P)
probe="$root/scripts/probe-notes-contract.sh"
tmp=$(mktemp -d "${TMPDIR:-/tmp}/ox-say-probetest.XXXXXX")
fails=0
server_pid=
cleanup() {
    [ -n "$server_pid" ] && kill "$server_pid" 2>/dev/null
    [ -n "${proxy_pid:-}" ] && kill "$proxy_pid" 2>/dev/null
    find "$tmp" -depth -delete 2>/dev/null || true
}
trap cleanup EXIT
pass() { printf 'ok   %s\n' "$1"; }
fail() { printf 'FAIL %s\n' "$1"; fails=$((fails + 1)); }

for tool in python3 curl jq; do
    command -v "$tool" >/dev/null || {
        echo "FAIL $tool not found: the probe test needs python3, curl and jq" >&2
        exit 1
    }
done

cat >"$tmp/server.py" <<'PY'
import http.server, json, sys

OK = {"choices": [{"message": {"content": '{"ok": true}'}, "finish_reason": "stop"}]}
WARN = '299 - "response_format json_schema not enforced"'


class H(http.server.BaseHTTPRequestHandler):
    def do_POST(self):
        if len(sys.argv) > 1:  # record the request line and the bearer
            with open(sys.argv[1], "a") as log:
                log.write("%s %s\n" % (self.path, self.headers.get("Authorization")))
        mode = json.loads(self.rfile.read(int(self.headers.get("Content-Length", 0))))["model"]
        warnings, status, body = [], 200, json.dumps(OK)
        if mode == "warn":
            warnings = [WARN]
        elif mode == "emptywarn":
            warnings = [""]
        elif mode == "emptyfirst":
            warnings = ["", WARN]
        elif mode == "nullobj":
            body = json.dumps({"choices": [{"message": {"content": 'null {"ok": true}'}, "finish_reason": "stop"}]})
        elif mode == "length":
            body = json.dumps({"choices": [{"message": {"content": '{"ok": true}'}, "finish_reason": "length"}]})
        elif mode == "twodocs":
            body = json.dumps(OK) + json.dumps(OK)
        elif mode == "extrakey":
            body = json.dumps({"choices": [{"message": {"content": '{"ok": true, "x": 1}'}, "finish_reason": "stop"}]})
        elif mode == "err500":
            status = 500
        data = body.encode()
        self.send_response(status)
        for w in warnings:
            self.send_header("Warning", w)
        self.send_header("Content-Length", str(len(data)))
        self.end_headers()
        self.wfile.write(data)

    def log_message(self, *args):
        pass


srv = http.server.HTTPServer(("127.0.0.1", 0), H)
print(srv.server_address[1], flush=True)
srv.serve_forever()
PY
python3 "$tmp/server.py" >"$tmp/port" &
server_pid=$!
i=0
while [ ! -s "$tmp/port" ] && [ "$i" -lt 50 ]; do
    sleep 0.1
    i=$((i + 1))
done
port=$(cat "$tmp/port")
[ -n "$port" ] || {
    echo "FAIL the listener did not start" >&2
    exit 1
}
base="http://127.0.0.1:$port"

# A curl that records its argv, then runs the real one.
mkdir "$tmp/bin"
real_curl=$(command -v curl)
cat >"$tmp/bin/curl" <<CURL
#!/bin/bash
printf '%s\n' "\$@" >>"$tmp/argv"
exec "$real_curl" "\$@"
CURL
chmod +x "$tmp/bin/curl"

secret="probe-credential-$$-$RANDOM"
export PROBE_TEST_KEY=$secret

# run_probe <mode>: the probe's output in $tmp/out, its exit code in $rc.
run_probe() {
    PATH="$tmp/bin:$PATH" bash "$probe" "$base" "$1" PROBE_TEST_KEY >"$tmp/out" 2>&1
    rc=$?
}

run_probe ok
if [ "$rc" = 0 ] && grep -qx PASS "$tmp/out"; then pass "ok answer passes"; else fail "ok answer passes (rc $rc: $(cat "$tmp/out"))"; fi
if [ -s "$tmp/argv" ] && ! grep -qF "$secret" "$tmp/argv"; then
    pass "key stays out of curl's argv"
else
    fail "key stays out of curl's argv"
fi
if grep -qF "$secret" "$tmp/out"; then fail "the key is not printed"; else pass "the key is not printed"; fi

expect_fail() { # <mode> <label>
    run_probe "$1"
    if [ "$rc" = 1 ] && grep -qx FAIL "$tmp/out"; then pass "$2"; else fail "$2 (rc $rc: $(cat "$tmp/out"))"; fi
}
expect_fail warn "a Warning header fails"
if grep -q 'not enforced' "$tmp/out"; then fail "the Warning text is not printed"; else pass "the Warning text is not printed"; fi
if grep -qx 'warning present' "$tmp/out"; then pass "a Warning header is reported as present"; else fail "a Warning header is reported as present"; fi
expect_fail emptywarn "an empty Warning header fails"
expect_fail emptyfirst "empty first Warning, real second fails"
expect_fail nullobj "content null then object fails"
expect_fail length "finish_reason length fails"
expect_fail twodocs "two JSON documents in the body fail"
expect_fail extrakey "a content object with an extra key fails"
expect_fail err500 "a non-200 status fails"

# A proxy in the environment: a loopback server is asked directly, any other host still goes through the proxy.
python3 "$tmp/server.py" "$tmp/proxied" >"$tmp/proxyport" &
proxy_pid=$!
i=0
while [ ! -s "$tmp/proxyport" ] && [ "$i" -lt 50 ]; do
    sleep 0.1
    i=$((i + 1))
done
: >"$tmp/proxied"
proxy="http://127.0.0.1:$(cat "$tmp/proxyport")"
(
    export http_proxy="$proxy" HTTP_PROXY="$proxy" ALL_PROXY="$proxy"
    unset no_proxy NO_PROXY
    run_probe ok
    [ "$rc" = 0 ] && [ ! -s "$tmp/proxied" ]
) && pass "a proxy in the environment is not asked for a loopback server" ||
    fail "a proxy in the environment is not asked for a loopback server ($(cat "$tmp/proxied" "$tmp/out"))"
: >"$tmp/proxied"
(
    export http_proxy="$proxy"
    unset no_proxy NO_PROXY
    base="http://notes.invalid"
    run_probe ok
)
if grep -qF "Bearer $secret" "$tmp/proxied"; then pass "another host still goes through the proxy"; else fail "another host still goes through the proxy"; fi

[ "$fails" = 0 ] || {
    echo "$fails check(s) failed" >&2
    exit 1
}
echo "all probe checks passed"
