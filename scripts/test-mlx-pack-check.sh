#!/bin/bash
# Tests for the MLX pack's patch handling with the REAL `patch`: engine/mlx/lib.sh's mlx_apply_patches (the
# function build.sh calls) applies a fixture patch directory to a tiny fake oMLX tree, the tree is packed, and
# engine/mlx/check.sh runs on the tarball. Only the macOS binary tools check.sh needs (file, lipo, codesign,
# vtool) are faked. The fixture patches live in a directory of their own (OX_MLX_PATCHES_DIR), so nothing here
# depends on the patches the pack ships. Compatible with /bin/bash 3.2.
#
# Run: bash scripts/test-mlx-pack-check.sh
#
# Mutations that must turn this RED:
#   * engine/mlx/lib.sh: make mlx_apply_patches a no-op — "patched" archives hold the original source and fail
#   * engine/mlx/build.sh: drop the mlx_apply_patches call — "build.sh applies the patches" fails
#   * engine/mlx/check.sh: a wrong -d on the reverse patch — every archive that must pass fails
#   * engine/mlx/check.sh: `--dry-run --batch` instead of `--force --fuzz=0` — "an unpatched archive" passes
#   * engine/mlx/check.sh: drop the loop over the patches — the missing-patch-line cases pass
set -u

root=$(cd "$(dirname "$0")/.." && pwd -P)
tmp=$(mktemp -d "${TMPDIR:-/tmp}/ox-say-mlxcheck.XXXXXX")
fails=0
trap 'find "$tmp" -depth -delete 2>/dev/null || true' EXIT

pass()  { printf 'ok   %s\n' "$1"; }
fail()  { printf 'FAIL %s\n' "$1"; fails=$((fails + 1)); }
check() { if [ "$2" = "$3" ]; then pass "$1"; else fail "$1 — got [$2], want [$3]"; fi; }

echo "patch: $(patch --version 2>&1 | head -1)"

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
chmod +x "$tmp/bin/file" "$tmp/bin/lipo" "$tmp/bin/codesign" "$tmp/bin/vtool"
PATH="$tmp/bin:$PATH"

# shellcheck source=../engine/mlx/lib.sh source-path=SCRIPTDIR
. "$root/engine/mlx/lib.sh"

# version <n>: the fixture module at stack depth n (0 = the original oMLX source). Ten lines, so every hunk
# carries real context; patch 2 changes lines patch 1 wrote, so only the stack applies and reverses cleanly.
version() {
    local n=$1 i
    for i in 1 2 3 4 5 6 7 8 9 10 11 12; do
        case "$i/$n" in
            5/0) echo "value = 0" ;;
            5/1) echo "value = 1" ;;
            5/2) echo "value = 2" ;;
            6/0) ;;
            6/1) echo "extra = 1" ;;
            6/2) echo "extra = 2" ;;
            *) echo "line $i" ;;
        esac
    done
}

# make_patches <dir> <count>: <count> real unified diffs (0, 1 or 2) over omlx/x.py, a/ b/ prefixed for -p1.
make_patches() {
    local dir=$1 count=$2 n w="$1.work"
    mkdir -p "$dir" "$w/a/omlx" "$w/b/omlx"
    for ((n = 1; n <= count; n++)); do
        version $((n - 1)) > "$w/a/omlx/x.py"
        version "$n" > "$w/b/omlx/x.py"
        (cd "$w" && diff -u a/omlx/x.py b/omlx/x.py | sed -e '1s/\t.*//' -e '2s/\t.*//') > "$dir/000$n-step-$n.patch"
    done
}

# manifest <patches-dir>: the pack-info lines of that directory, derived from its files.
manifest() {
    local p
    for p in "$1"/*.patch; do
        [ -e "$p" ] || continue
        printf 'patch=%s sha256=%s\n' "$(basename "$p")" "$(shasum -a 256 "$p" | cut -d' ' -f1)"
    done
}

# make_pack <name> <patches-dir> <applied> <pack-info-lines>: a fake pack whose module is the original source
# with the first <applied> fixture patches applied by the production function (via mlx_load_patches, like
# build.sh), packed as $tmp/<name>.tar.gz. A stale __pycache__ entry sits next to the module, as a wheel can ship.
make_pack() {
    local name=$1 pdir=$2 applied=$3 info=$4 src="$tmp/src-$1" site
    site="$src/python/lib/python3.11/site-packages"
    mkdir -p "$src/bin" "$src/python/bin" "$site/omlx/__pycache__" "$tmp/logs"
    cat >"$src/bin/omlx" <<'BIN'
#!/bin/sh
printf '%s\n' '--headless --base-path --port --model-dir --memory-guard --log-level'
BIN
    cat >"$src/python/bin/python3" <<'PY'
#!/bin/sh
exit 0
PY
    chmod +x "$src/bin/omlx" "$src/python/bin/python3"
    : > "$site/fake.so"
    version 0 > "$site/omlx/x.py"
    : > "$site/omlx/__pycache__/x.cpython-311.pyc"
    if [ "$applied" -gt 0 ]; then
        mlx_patches_dir=$pdir
        mlx_load_patches || { fail "$name: cannot list the fixture patches"; return 1; }
        MLX_PATCH_FILES=("${MLX_PATCH_FILES[@]:0:$applied}")
        mlx_apply_patches "$site" "$tmp/logs" "$name" || { fail "$name: mlx_apply_patches failed"; return 1; }
    fi
    printf 'variant=macos15\n' > "$src/pack-info.txt"
    [ -z "$info" ] || printf '%s\n' "$info" >> "$src/pack-info.txt"
    tar -C "$src" -czf "$tmp/$name.tar.gz" bin python pack-info.txt
}

# run_check <name> <patches-dir>: check.sh under the macOS /bin/bash 3.2, patches dir overridden to the fixture.
run_check() {
    OX_MLX_PATCHES_DIR=$2 /bin/bash "$root/engine/mlx/check.sh" "$tmp/$1.tar.gz" macos15 >"$tmp/$1.out" 2>&1
}

make_patches "$tmp/fx1" 1
make_patches "$tmp/fx2" 2
mkdir "$tmp/fx0"
man1=$(manifest "$tmp/fx1")
man2=$(manifest "$tmp/fx2")
man0=$(manifest "$tmp/fx0")
check "the one-patch fixture has one manifest line" "$(printf '%s\n' "$man1" | grep -c '^patch=')" 1
check "the two-patch fixture has two manifest lines" "$(printf '%s\n' "$man2" | grep -c '^patch=')" 2
check "the zero-patch fixture has no manifest line" "$([ -z "$man0" ] && echo empty || echo some)" empty

# The production apply function really changed the module and dropped the stale bytecode.
make_pack ok1 "$tmp/fx1" 1 "$man1"
check "mlx_apply_patches patches the module" "$(cat "$tmp/src-ok1/python/lib/python3.11/site-packages/omlx/x.py")" "$(version 1)"
check "mlx_apply_patches drops the patched module's stale __pycache__" "$(find "$tmp/src-ok1" -name '*.pyc' | wc -l | tr -d ' ')" 0
check "mlx_apply_patches records one name" "${#MLX_PATCH_NAMES[@]}" 1
check "build.sh calls mlx_apply_patches" "$(grep -c '^mlx_apply_patches ' "$root/engine/mlx/build.sh")" 1
check "build.sh calls mlx_load_patches" "$(grep -c '^mlx_load_patches ' "$root/engine/mlx/build.sh")" 1

# One patch.
rc=0; run_check ok1 "$tmp/fx1" || rc=$?
check "a patched archive with the right manifest passes" "$rc" 0

make_pack orig1 "$tmp/fx1" 0 "$man1"
rc=0; run_check orig1 "$tmp/fx1" || rc=$?
check "an archive of the original sources with the right manifest fails" "$rc" 1
check "the original-source failure names the patch" "$(grep -cF 'patch 0001-step-1.patch is not what the shipped tree carries' "$tmp/orig1.out")" 1

make_pack nomanifest1 "$tmp/fx1" 1 ""
rc=0; run_check nomanifest1 "$tmp/fx1" || rc=$?
check "a patched archive with no patch line fails" "$rc" 1
check "the missing patch line is named" "$(grep -cF 'has no patch= line in pack-info.txt' "$tmp/nomanifest1.out")" 1

wrong=0000000000000000000000000000000000000000000000000000000000000000
make_pack wrongsha1 "$tmp/fx1" 1 "patch=0001-step-1.patch sha256=$wrong"
rc=0; run_check wrongsha1 "$tmp/fx1" || rc=$?
check "a patched archive with a wrong sha256 fails" "$rc" 1
check "the sha256 mismatch is named" "$(grep -cF 'has sha256' "$tmp/wrongsha1.out")" 1

# Two stacked patches.
make_pack ok2 "$tmp/fx2" 2 "$man2"
rc=0; run_check ok2 "$tmp/fx2" || rc=$?
check "a stack of two patches, both applied, passes" "$rc" 0
check "the stacked module is at depth 2" "$(cat "$tmp/src-ok2/python/lib/python3.11/site-packages/omlx/x.py")" "$(version 2)"

make_pack half2 "$tmp/fx2" 1 "$man2"
rc=0; run_check half2 "$tmp/fx2" || rc=$?
check "a stack with only its first patch applied fails" "$rc" 1

make_pack orig2 "$tmp/fx2" 0 "$man2"
rc=0; run_check orig2 "$tmp/fx2" || rc=$?
check "a stack on the original sources fails" "$rc" 1

# Zero patches, under bash 3.2's empty-array rules.
make_pack ok0 "$tmp/fx0" 0 ""
rc=0; run_check ok0 "$tmp/fx0" || rc=$?
check "a pack with zero patches passes" "$rc" 0
check "the zero-patch run prints its ok line" "$(grep -c ' ok (macos15' "$tmp/ok0.out")" 1

make_pack stray0 "$tmp/fx0" 0 "patch=0001-step-1.patch sha256=$wrong"
rc=0; run_check stray0 "$tmp/fx0" || rc=$?
check "a patch line with no patch in the directory fails" "$rc" 1

# An enumeration failure is fatal, not zero patches.
rc=0; run_check ok1 "$tmp/no-such-dir" || rc=$?
check "a missing patches directory fails check.sh" "$rc" 1
check "the missing directory is named" "$(grep -cF 'does not exist' "$tmp/ok1.out")" 1

# A patch that does not apply stops the production apply.
mlx_patches_dir=$tmp/fx1
mlx_load_patches
mkdir -p "$tmp/badsite/omlx"
version 0 | sed 's/value = 0/value = 9/' > "$tmp/badsite/omlx/x.py"
rc=0; mlx_apply_patches "$tmp/badsite" "$tmp/logs" bad 2>/dev/null || rc=$?
check "mlx_apply_patches fails on a tree the patch does not fit" "$rc" 1

echo
if [ "$fails" -eq 0 ]; then echo "all checks passed"; else echo "$fails check(s) failed" >&2; exit 1; fi
