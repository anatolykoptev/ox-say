#!/usr/bin/env bash
# probe-notes-contract.sh <base-url> <model-id> <api-key-env-var>
#
# Fitness probe F1 for an OpenAI-compatible notes endpoint: one small
# json_schema chat completion must come back as HTTP 200, without any Warning
# header, finishing with "stop", as exactly one JSON document whose content is
# exactly one object of the schema: the rules HTTPChat.Complete applies. The
# API key is read indirectly from the named environment variable, reaches curl
# through its config on stdin (never argv, which ps shows) and is never printed;
# neither is a Warning value.
set -euo pipefail

usage() {
    echo "usage: $0 <base-url> <model-id> <api-key-env-var>" >&2
    exit 2
}

[ "$#" = 3 ] || usage
base_url=${1%/}
model=$2
key_var=$3
if [[ ! $key_var =~ ^[A-Za-z_][A-Za-z0-9_]*$ ]]; then
    echo "probe-notes-contract: invalid environment variable name" >&2
    exit 2
fi
command -v jq >/dev/null 2>&1 || {
    echo "probe-notes-contract: jq not found" >&2
    exit 2
}

api_key=${!key_var-}
tmp=$(mktemp -d "${TMPDIR:-/tmp}/ox-say-notes-probe.XXXXXX")
trap 'rm -f "$tmp/request.json" "$tmp/headers" "$tmp/body"; rmdir "$tmp" 2>/dev/null || true' EXIT

jq -n --arg model "$model" '{
    model: $model,
    messages: [
        {role: "system", content: "Answer only with JSON that satisfies the schema."},
        {role: "user", content: "Return the object with ok set to true."}
    ],
    temperature: 0,
    max_tokens: 32,
    response_format: {
        type: "json_schema",
        json_schema: {
            name: "notes_contract_probe",
            strict: true,
            schema: {
                type: "object",
                properties: {ok: {type: "boolean"}},
                required: ["ok"],
                additionalProperties: false
            }
        }
    }
}' >"$tmp/request.json"

# The Authorization header travels on curl's stdin as a config line, not in argv.
auth_config=
if [ -n "$api_key" ]; then
    if [[ $api_key == *[$'\n\r']* ]]; then
        echo "probe-notes-contract: the API key has a line break" >&2
        exit 2
    fi
    escaped=${api_key//\\/\\\\}
    escaped=${escaped//\"/\\\"}
    auth_config="header = \"Authorization: Bearer $escaped\""
fi
# A loopback server is asked directly: a proxy named by the environment would get the key in cleartext.
noproxy=()
[[ ! $base_url =~ ^https?://(127\.0\.0\.1|localhost|\[::1\])(:[0-9]+)?(/|$) ]] || noproxy=(--noproxy '*')
status=$(printf '%s\n' "$auth_config" | curl ${noproxy[@]+"${noproxy[@]}"} -s -o "$tmp/body" -D "$tmp/headers" -w '%{http_code}' \
    --config - -X POST "$base_url/v1/chat/completions" \
    -H 'Content-Type: application/json' \
    --data @"$tmp/request.json") || status=000

# Any Warning header, in any header block, even an empty one, fails the probe.
warned=0
if grep -qi '^warning:' "$tmp/headers"; then
    warned=1
fi

fail=0
[ "$status" = 200 ] || fail=1
[ "$warned" = 0 ] || fail=1
if [ "$fail" = 0 ]; then
    # One JSON document, finishing with "stop", whose content is one object of the schema.
    if ! jq -se 'length == 1 and (.[0].choices | type == "array" and length > 0
        and (.[0].finish_reason == "stop")
        and (.[0].message.content | type == "string"))' "$tmp/body" >/dev/null 2>&1; then
        fail=1
    elif ! jq -r '.choices[0].message.content' "$tmp/body" 2>/dev/null |
        jq -se 'length == 1 and (.[0] | type == "object" and keys == ["ok"] and (.ok | type == "boolean"))' >/dev/null 2>&1; then
        fail=1
    fi
fi

printf 'status %s\n' "$status"
if [ "$warned" = 1 ]; then
    echo 'warning present'
fi
if [ "$fail" = 0 ]; then
    echo PASS
else
    echo FAIL
    exit 1
fi
