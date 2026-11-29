#!/usr/bin/env bash
# probe-notes-contract.sh <base-url> <model-id> <api-key-env-var>
#
# Fitness probe F1 for an OpenAI-compatible notes endpoint: one small
# json_schema chat completion must come back as HTTP 200, without a Warning
# header, and with content that is exactly the schema's object. The API key is
# read indirectly from the named environment variable and is never printed.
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

auth=()
if [ -n "$api_key" ]; then
    auth=(-H "Authorization: Bearer $api_key")
fi
status=$(curl -s -o "$tmp/body" -D "$tmp/headers" -w '%{http_code}' \
    -X POST "$base_url/v1/chat/completions" \
    -H 'Content-Type: application/json' ${auth[@]+"${auth[@]}"} \
    --data @"$tmp/request.json") || status=000

warning=$(awk 'tolower($0) ~ /^warning:/ {
    sub(/^[^:]*:[[:space:]]*/, "")
    sub(/\r$/, "")
    print
    exit
}' "$tmp/headers")

fail=0
[ "$status" = 200 ] || fail=1
[ -z "$warning" ] || fail=1
if [ "$fail" = 0 ]; then
    if ! jq -e '.choices | type == "array" and length > 0 and (.[0].message.content | type == "string")' "$tmp/body" >/dev/null 2>&1; then
        fail=1
    elif ! jq -r '.choices[0].message.content' "$tmp/body" 2>/dev/null | jq -e 'type == "object" and keys == ["ok"] and (.ok | type == "boolean")' >/dev/null 2>&1; then
        fail=1
    fi
fi

printf 'status %s\n' "$status"
if [ -n "$warning" ]; then
    printf 'warning %s\n' "$warning"
fi
if [ "$fail" = 0 ]; then
    echo PASS
else
    echo FAIL
    exit 1
fi
