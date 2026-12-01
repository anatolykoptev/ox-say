#!/bin/bash
# Tests for engine/mlx/check.sh's patch-manifest gate with fake macOS tools. Compatible with /bin/bash 3.2.
#
# Run: bash scripts/test-mlx-pack-check.sh
#
# Mutations that must turn this RED:
#   * engine/mlx/check.sh: drop the loop over engine/mlx/patches — "a pack whose pack-info lacks the patch line" passes
#   * engine/mlx/check.sh: stop comparing the digest — "a pack whose pack-info carries a wrong sha256" passes
#   * engine/mlx/check.sh: drop the reverse dry-run — "check.sh reverse-dry-runs the patch" fails
set -u

root=$(cd "$(dirname "$0")/.." && pwd -P)
tmp=$(mktemp -d "${TMPDIR:-/tmp}/ox-say-mlxcheck.XXXXXX")
fails=0
trap 'find "$tmp" -depth -delete 2>/dev/null || true' EXIT

pass()  { printf 'ok   %s\n' "$1"; }
fail()  { printf 'FAIL %s\n' "$1"; fails=$((fails + 1)); }
check() { if [ "$2" = "$3" ]; then pass "$1"; else fail "$1 — got [$2], want [$3]"; fi; }

mkdir "$tmp/bin"
cat >"$tmp/bin/file" <<'FAKE'
#!/bin/bash
for f in "$@"; do
    [ "$f" = --mime-type ] && continue
    case $f in
        *.so) printf '%s: application/x-mach-binary\n' "$f" ;;
        *) printf '%s: text/plain\n' "$f" ;;
    esac
done
FAKE
cat >"$tmp/bin/lipo" <<'FAKE'
#!/bin/bash
echo arm64
FAKE
cat >"$tmp/bin/codesign" <<'FAKE'
#!/bin/bash
exit 0
FAKE
cat >"$tmp/bin/vtool" <<'FAKE'
#!/bin/bash
printf 'cmd LC_VERSION_MIN_MACOSX\nversion 15.0\n'
FAKE
cat >"$tmp/bin/patch" <<'FAKE'
#!/bin/bash
printf '%s\n' "$*" >> "$FAKE_PATCH_LOG"
cat >/dev/null
exit "${FAKE_PATCH_RC:-0}"
FAKE
chmod +x "$tmp/bin/file" "$tmp/bin/lipo" "$tmp/bin/codesign" "$tmp/bin/vtool" "$tmp/bin/patch"
export FAKE_PATCH_LOG="$tmp/patch.log"
PATH="$tmp/bin:$PATH"

make_pack() {
    local name=$1 patch_line=$2 src="$tmp/src-$1"
    mkdir -p "$src/bin" "$src/python/bin" "$src/python/lib/python3.11/site-packages/omlx/api"
    cat >"$src/bin/omlx" <<'BIN'
#!/bin/sh
printf '%s\n' '--headless --base-path --port --model-dir --memory-guard --log-level'
BIN
    cat >"$src/python/bin/python3" <<'PY'
#!/bin/sh
exit 0
PY
    chmod +x "$src/bin/omlx" "$src/python/bin/python3"
    : > "$src/python/lib/python3.11/site-packages/fake.so"
    printf 'variant=macos15\n' > "$src/pack-info.txt"
    [ -z "$patch_line" ] || printf '%s\n' "$patch_line" >> "$src/pack-info.txt"
    tar -C "$src" -czf "$tmp/$name.tar.gz" bin python pack-info.txt
}

run_check() {
    local rc=0 patch_rc=${2:-0}
    FAKE_PATCH_RC=$patch_rc bash "$root/engine/mlx/check.sh" "$tmp/$1.tar.gz" macos15 >"$tmp/$1.out" 2>&1 || rc=$?
    return "$rc"
}

patch_name=0001-grammar-singleton-mtp.patch
patch_sha=$(shasum -a 256 "$root/engine/mlx/patches/$patch_name" | cut -d' ' -f1)
check "the test reads the patch sha256" "$([ -n "$patch_sha" ] && echo yes || echo no)" yes

make_pack good "patch=$patch_name sha256=$patch_sha"
rc=0; run_check good || rc=$?
check "check.sh accepts a pack whose patch manifest matches" "$rc" 0
n=0
[ -f "$tmp/patch.log" ] && n=$(grep -cF -- '-p1 -R --dry-run --batch' "$tmp/patch.log" || true)
check "check.sh reverse-dry-runs the patch" "$n" 1

make_pack missing ""
rc=0; run_check missing || rc=$?
check "check.sh fails a pack whose pack-info lacks the patch line" "$rc" 1
check "the missing patch line is named" "$(grep -cF 'has no patch= line in pack-info.txt' "$tmp/missing.out")" 1

wrong_sha=0000000000000000000000000000000000000000000000000000000000000000
make_pack wrongsha "patch=$patch_name sha256=$wrong_sha"
rc=0; run_check wrongsha || rc=$?
check "check.sh fails a pack whose pack-info carries a wrong sha256" "$rc" 1
check "the sha256 mismatch is named" "$(grep -cF 'has sha256' "$tmp/wrongsha.out")" 1

make_pack unpatched "patch=$patch_name sha256=$patch_sha"
rc=0; run_check unpatched 1 || rc=$?
check "check.sh fails when the reverse dry-run fails" "$rc" 1
check "the reverse dry-run failure names the patch" "$(grep -cF "patch $patch_name is not what the shipped tree carries" "$tmp/unpatched.out")" 1

make_pack missingunpatched ""
rc=0; run_check missingunpatched 1 || rc=$?
check "a missing patch line does not stop the reverse dry-run check" "$(grep -cF 'has no patch= line in pack-info.txt' "$tmp/missingunpatched.out")" 1
check "the same run still reports the reverse dry-run failure" "$(grep -cF "patch $patch_name is not what the shipped tree carries" "$tmp/missingunpatched.out")" 1

echo
if [ "$fails" -eq 0 ]; then echo "all checks passed"; else echo "$fails check(s) failed" >&2; exit 1; fi
