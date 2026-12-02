#!/bin/bash
# Sandbox test for scripts/pin-notes-mlx-row.sh. No network: a fake curl on PATH serves a fake Hugging Face API and
# fake files from a fixture directory, and logs every URL it is asked for, so each row can say which files were
# DOWNLOADED (the script trusted nothing about them) and which were taken from --local (size + LFS oid both matched).
# Expected sizes and hashes are computed here, from the fixture bytes, never copied from the script's output.
# Compatible with /bin/bash 3.2; needs jq.
#
# Run: bash scripts/test-pin-notes-mlx-row.sh
#
# Mutations that must turn this RED:
#   * pin: drop the LFS-oid comparison (`[ "$(sha ...)" = "$oid" ]` -> true) -> "same size, other content: downloaded" fails
#   * pin: drop the size comparison before hashing -> "a local file of another size is not even hashed" fails
#   * pin: take a non-LFS file from --local (use_local=1 for it) -> "a non-LFS file is downloaded even when --local
#     has it" fails
#   * pin: take the bytes from the API size instead of the file -> "a non-LFS file's bytes come from the file" fails
#   * pin: take the sha256 of an LFS download from the API oid instead of the file -> "a download that is not the LFS
#     object is an error" fails
#   * pin: drop `set -o pipefail` and the 64-hex check -> "a failing digest command is an error" fails
#   * pin: drop the file-name check (the case after the flat-name check) -> "the name ... is refused" fails
#   * pin: build the URL from the branch name instead of $commit -> "the URL is pinned to the commit" fails
set -u

root=$(cd "$(dirname "$0")/.." && pwd -P)
pin="$root/scripts/pin-notes-mlx-row.sh"
tmp=$(mktemp -d "${TMPDIR:-/tmp}/ox-say-pintest.XXXXXX")
trap 'find "$tmp" -depth -delete 2>/dev/null || true' EXIT
fails=0
pass() { printf 'ok   %s\n' "$1"; }
fail() { printf 'FAIL %s\n' "$1"; fails=$((fails + 1)); }
sha() { shasum -a 256 "$1" | cut -d' ' -f1; }
size() { wc -c <"$1" | tr -d ' '; }

commit=0123456789abcdef0123456789abcdef01234567
fx=$tmp/fx # what the fake hub serves
mkdir -p "$fx/files" "$tmp/bin"
printf 'AAAAAAAAAAAAAAAAAAAAAAAA' >"$fx/files/big.safetensors"    # LFS, local copy is identical
printf 'BBBBBBBBBBBBBBBBBBBBBBBB' >"$fx/files/mid.safetensors"    # LFS, local copy has the same size, other bytes
printf 'CCCCCCCCCCCCCCCCCCCCCCCCCCCC' >"$fx/files/far.safetensors" # LFS, local copy has another size
printf 'DDDD' >"$fx/files/only-remote.safetensors"                # LFS, no local copy
printf '{"model_type":"x"}\n' >"$fx/files/config.json"            # no LFS pointer; the API lies about its size
printf '{"tok":1}\n' >"$fx/files/tokenizer.json"                  # no LFS pointer

lfs() { printf '{"type":"file","path":"%s","size":134,"lfs":{"oid":"%s","size":%s,"pointerSize":134}}' "$1" "$(sha "$fx/files/$1")" "$(size "$fx/files/$1")"; }
plain() { printf '{"type":"file","path":"%s","size":999}' "$1"; }
{
    printf '[{"type":"directory","path":"sub"},'
    lfs big.safetensors; printf ','
    lfs mid.safetensors; printf ','
    lfs far.safetensors; printf ','
    lfs only-remote.safetensors; printf ','
    plain config.json; printf ','
    plain tokenizer.json
    printf ']'
} >"$fx/tree.json"
printf '{"id":"acme/model","sha":"%s"}' "$commit" >"$fx/model.json"

# The fake curl: <endpoint>/api/models/<repo> and .../tree/<commit>, and <endpoint>/<repo>/resolve/<commit>/<file>.
cat >"$tmp/bin/curl" <<'FAKE'
#!/bin/bash
out=; url=
while [ $# -gt 0 ]; do
    case $1 in
    -o) out=$2; shift 2 ;;
    --retry | --retry-delay) shift 2 ;;
    -*) shift ;;
    *) url=$1; shift ;;
    esac
done
echo "$url" >>"$FAKE_LOG"
case $url in
*/api/models/acme/model/tree/*) src=$FAKE_FX/${FAKE_TREE:-tree.json} ;;
*/api/models/acme/model) src=$FAKE_FX/${FAKE_MODEL:-model.json} ;;
*/acme/model/resolve/*/*) src=$FAKE_FX/files/${url##*/} ;;
*) exit 22 ;;
esac
[ -f "$src" ] || exit 22
if [ -n "$out" ]; then cat "$src" >"$out"; else cat "$src"; fi
FAKE
chmod +x "$tmp/bin/curl"

run() { # run [VAR=val...] bash script args; sets rc and $tmp/out, $tmp/err, $tmp/log
    : >"$tmp/log"
    env PATH="$tmp/bin:$PATH" FAKE_FX="$fx" FAKE_LOG="$tmp/log" HF_ENDPOINT=https://hub.test "$@" >"$tmp/out" 2>"$tmp/err"
    rc=$?
}
downloaded() { grep -c "/resolve/$commit/$1\$" "$tmp/log"; }
has() { grep -qF -- "$1" "$tmp/out"; }
row() { printf '{Name: "%s", Bytes: %s, SHA256: "%s"},' "$1" "$(size "$fx/files/$1")" "$(sha "$fx/files/$1")"; }

# The local tree: big identical; mid same size other bytes; far another size; config.json other bytes than the hub's.
loc=$tmp/local
mkdir -p "$loc"
cp "$fx/files/big.safetensors" "$loc/"
printf 'XXXXXXXXXXXXXXXXXXXXXXXX' >"$loc/mid.safetensors"
printf 'short' >"$loc/far.safetensors"
printf 'a local config\n' >"$loc/config.json"

run bash "$pin" acme/model --local "$loc"
[ "$rc" = 0 ] || { fail "the run with --local exits 0 (rc=$rc: $(cat "$tmp/err"))"; }
[ "$(downloaded big.safetensors)" = 0 ] && pass "an LFS file whose size and oid match --local is not downloaded" || fail "an LFS file whose size and oid match --local is not downloaded"
[ "$(downloaded mid.safetensors)" = 1 ] && pass "same size, other content: downloaded" || fail "same size, other content: downloaded"
[ "$(downloaded far.safetensors)" = 1 ] && pass "a local file of another size is downloaded" || fail "a local file of another size is downloaded"
# The size test is what keeps a multi-GB file from being hashed for nothing: no oid message for far.
grep -q 'far.safetensors: the local file' "$tmp/err" && fail "a local file of another size is not even hashed" || pass "a local file of another size is not even hashed"
[ "$(downloaded only-remote.safetensors)" = 1 ] && pass "a file missing locally is downloaded" || fail "a file missing locally is downloaded"
[ "$(downloaded config.json)" = 1 ] && pass "a non-LFS file is downloaded even when --local has it" || fail "a non-LFS file is downloaded even when --local has it"
[ "$(downloaded tokenizer.json)" = 1 ] && pass "a non-LFS file missing locally is downloaded" || fail "a non-LFS file missing locally is downloaded"
for f in big.safetensors mid.safetensors far.safetensors only-remote.safetensors config.json tokenizer.json; do
    has "$(row "$f")" && pass "row for $f carries the bytes and sha256 of the hub's file" || fail "row for $f carries the bytes and sha256 of the hub's file: $(grep -F "\"$f\"" "$tmp/out")"
done
has "Bytes: 999" && fail "a non-LFS file's bytes come from the file, not the API (999 printed)" || pass "a non-LFS file's bytes come from the file"
total=0
for f in "$fx"/files/*; do total=$((total + $(size "$f"))); done
has "// TotalBytes: $total" && pass "TotalBytes is the sum of the rows" || fail "TotalBytes is the sum of the rows (want $total)"
has "Revision: \"$commit\"," && pass "Revision is the commit" || fail "Revision is the commit"
has "URL: \"https://hub.test/acme/model/resolve/$commit\"," && pass "the URL is pinned to the commit" || fail "the URL is pinned to the commit"
grep -q '"sub"\|sub/' "$tmp/out" && fail "a directory entry is not a file row" || pass "a directory entry is not a file row"

run bash "$pin" acme/model
[ "$rc" = 0 ] && [ "$(downloaded big.safetensors)" = 1 ] && has "$(row big.safetensors)" && pass "without --local every file is downloaded" || fail "without --local every file is downloaded (rc=$rc)"

# A download that is not the LFS object the API names is an error, never a quiet pick of either value.
jq '(.[] | select(.path == "only-remote.safetensors") | .lfs.oid) = ("0" * 64)' "$fx/tree.json" >"$fx/tree-bad.json" 2>/dev/null ||
    sed "s/$(sha "$fx/files/only-remote.safetensors")/$(printf '0%.0s' $(seq 64))/" "$fx/tree.json" >"$fx/tree-bad.json"
run FAKE_TREE=tree-bad.json bash "$pin" acme/model
[ "$rc" != 0 ] && grep -q 'only-remote.safetensors' "$tmp/err" && ! has 'Files:' && pass "a download that is not the LFS object is an error" || fail "a download that is not the LFS object is an error (rc=$rc)"

# A local file with the API's size but a wrong oid is reported, then downloaded.
run bash "$pin" acme/model --local "$loc"
grep -q 'mid.safetensors: the local file has the API.s size but not its LFS oid' "$tmp/err" && pass "a size-equal, oid-different local file is reported" || fail "a size-equal, oid-different local file is reported"

# A digest command that fails (or prints junk) must stop the run, never emit an empty or short sha256.
# Only a non-LFS file: the API's oid cannot catch an empty digest there, so only pipefail and the hex check can.
printf '[%s]' "$(plain config.json)" >"$fx/tree-plain.json"
mkdir -p "$tmp/badsha"
printf '#!/bin/sh\nexit 1\n' >"$tmp/badsha/shasum"
chmod +x "$tmp/badsha/shasum"
run FAKE_TREE=tree-plain.json PATH="$tmp/badsha:$tmp/bin:$PATH" bash "$pin" acme/model
[ "$rc" != 0 ] && ! has 'Files:' && pass "a failing digest command is an error" || fail "a failing digest command is an error (rc=$rc)"
printf '#!/bin/sh\necho nothex\n' >"$tmp/badsha/shasum"
run FAKE_TREE=tree-plain.json PATH="$tmp/badsha:$tmp/bin:$PATH" bash "$pin" acme/model
[ "$rc" != 0 ] && ! has 'Files:' && grep -q '64 lowercase hex' "$tmp/err" && pass "a digest that is not 64 hex is refused" || fail "a digest that is not 64 hex is refused (rc=$rc)"

# A name the fetcher's manifest would split or refuse (a space, a colon) is refused when the row is pinned.
for bad in "has space.json" "a:b.json"; do
    printf '[%s]' "$(plain "$bad")" >"$fx/tree-name.json"
    printf 'x' >"$fx/files/$bad"
    run FAKE_TREE=tree-name.json bash "$pin" acme/model
    [ "$rc" != 0 ] && grep -q "not a file name the fetcher" "$tmp/err" && ! has 'Files:' && pass "the name '$bad' is refused" || fail "the name '$bad' is refused (rc=$rc)"
done

printf '{"id":"acme/model","sha":"main"}' >"$fx/model-bad.json"
run FAKE_MODEL=model-bad.json bash "$pin" acme/model
[ "$rc" != 0 ] && pass "a commit that is not 40-hex is refused" || fail "a commit that is not 40-hex is refused"

printf '[]' >"$fx/tree-empty.json"
run FAKE_TREE=tree-empty.json bash "$pin" acme/model
[ "$rc" != 0 ] && pass "a repo with no files is refused" || fail "a repo with no files is refused"

run bash "$pin"
[ "$rc" = 2 ] && pass "no repo is a usage error" || fail "no repo is a usage error (rc=$rc)"
run bash "$pin" acme/model --local "$tmp/nope"
[ "$rc" = 2 ] && pass "a missing --local directory is a usage error" || fail "a missing --local directory is a usage error (rc=$rc)"
run bash "$pin" 'acme/model; rm' 
[ "$rc" = 2 ] && pass "a repo with shell characters is refused" || fail "a repo with shell characters is refused (rc=$rc)"

[ "$fails" = 0 ] && echo "all ok" || { echo "$fails failed"; exit 1; }
