#!/usr/bin/env bash
# The gate on a built pack: unpack the tarball as shipped and fail on any of
#   - a Mach-O file that is not arm64-only;
#   - a Mach-O file that fails `codesign --verify --strict`;
#   - a pack that is not the variant the caller expects (it must carry exactly one `variant=` stamp, equal to it);
#   - a Mach-O file whose deployment target (major.minor.patch) is newer than the variant's floor: 15.0 for
#     macos15; 26.2 for macos26, because the macosx_26_0 mlx wheels are built with minos 26.2 (libmlx, libjaccl and
#     core.so), so dyld refuses them on 26.0 and 26.1;
#   - a compressed size over 400 MB;
#   - a patch manifest that is not exactly the patches of engine/mlx/patches, or a patch that does not
#     reverse-cleanly against the shipped sources;
#   - `bin/omlx serve --help` lacking a flag the daemon starts it with;
#   - `bin/omlx`'s interpreter failing to import mlx.core, omlx and xgrammar (imports only: no model is
#     loaded and no kernel runs, so the check needs no GPU).
#   engine/mlx/check.sh <notes-mlx-<variant>.tar.gz> <macos15|macos26>
# Every check runs, so one run lists all the failures.
set -euo pipefail

here=$(cd "$(dirname "$0")" && pwd)
# shellcheck source=lib.sh source-path=SCRIPTDIR
. "$here/lib.sh"
# shellcheck source=../lib-check.sh source-path=SCRIPTDIR
. "$here/../lib-check.sh"
tarball=${1:?usage: $0 <notes-mlx-variant.tar.gz> <macos15|macos26>}
# The variant is what the caller built, never what the pack says about itself.
expect=${2:?usage: $0 <notes-mlx-variant.tar.gz> <macos15|macos26>}
case $expect in
    macos15) floor=15.0 ;;
    macos26) floor=26.2 ;;
    *) echo "engine/mlx/check.sh: variant must be macos15 or macos26, not $expect" >&2; exit 1 ;;
esac
[ -f "$tarball" ] || { echo "engine/mlx/check.sh: $tarball does not exist" >&2; exit 1; }
max_bytes=$((400 * 1024 * 1024))
# The flags the daemon starts the notes server with (internal/daemon/meetings.go); keep this list in step with it.
serve_flags=(--headless --base-path --port --model-dir --memory-guard --log-level)

dir=$(mktemp -d "${TMPDIR:-/tmp}/notes-mlx-check.XXXXXX")
trap 'rm -rf "${dir:?}"' EXIT
tar -xzf "$tarball" -C "$dir"
for f in bin/omlx python/bin/python3 pack-info.txt; do
    [ -e "$dir/$f" ] || { echo "engine/mlx/check.sh: the tarball has no $f" >&2; exit 1; }
done
fail=0
bad() { echo "engine/mlx/check.sh: $*" >&2; fail=1; }
stamps=$(grep -c '^variant=' "$dir/pack-info.txt" || true)
stamp=$(sed -n 's/^variant=//p' "$dir/pack-info.txt")
if [ "$stamps" != 1 ] || [ "$stamp" != "$expect" ]; then
    bad "pack-info.txt must carry exactly one variant=$expect stamp (it has $stamps: '$(printf '%s' "$stamp" | tr '\n' ' ')')"
fi
# newer <version> <floor>: success when <version> (major[.minor[.patch]]) is newer than <floor>.
newer() {
    awk -v a="$1" -v b="$2" 'BEGIN { split(a, x, "."); split(b, y, "."); for (i = 1; i <= 3; i++) { if ((x[i] + 0) > (y[i] + 0)) exit 0; if ((x[i] + 0) < (y[i] + 0)) exit 1 } exit 1 }'
}

mlx_load_patches || { echo "engine/mlx/check.sh: cannot list the patches" >&2; exit 1; }
patch_names=()
patch_shas=()
line_re='^patch=(.+) sha256=([0-9a-f]{64})$'
while IFS= read -r line; do
    if [[ $line =~ $line_re ]]; then
        name=${BASH_REMATCH[1]}
        sha=${BASH_REMATCH[2]}
        case $name in
            '' | . | .. | */*)
                bad "pack-info.txt patch name '$name' is not a plain file name"
                continue
                ;;
        esac
        patch_names+=("$name")
        patch_shas+=("$sha")
    else
        bad "pack-info.txt has a malformed patch line: $line"
    fi
done < <(grep '^patch=' "$dir/pack-info.txt" || true)

for ((i = 0; i < ${#patch_names[@]}; i++)); do
    name=${patch_names[$i]}
    want=${patch_shas[$i]}
    p="$mlx_patches_dir/$name"
    if [ ! -f "$p" ]; then
        bad "pack-info.txt names patch $name, but $mlx_patches_dir does not carry it"
    elif got=$(shasum -a 256 "$p" | cut -d' ' -f1); then
        if [ "$got" != "$want" ]; then
            bad "$mlx_patches_dir/$name has sha256 $got; pack-info.txt records $want"
        fi
    else
        bad "$mlx_patches_dir/$name: could not hash it"
    fi
done

for ((n = 0; n < ${#MLX_PATCH_FILES[@]}; n++)); do
    name=$(basename "${MLX_PATCH_FILES[$n]}")
    lines=0
    for ((i = 0; i < ${#patch_names[@]}; i++)); do
        [ "${patch_names[$i]}" = "$name" ] && lines=$((lines + 1))
    done
    if [ "$lines" = 0 ]; then
        bad "$mlx_patches_dir/$name has no patch= line in pack-info.txt"
    elif [ "$lines" != 1 ]; then
        bad "$mlx_patches_dir/$name has $lines patch= lines in pack-info.txt; exactly one is required"
    fi
done

# Size.
bytes=$(wc -c < "$tarball" | tr -d " ")
if [ "$bytes" -gt "$max_bytes" ]; then
    bad "$tarball is $((bytes / 1024 / 1024)) MiB compressed; the limit is $((max_bytes / 1024 / 1024)) MiB"
fi

# Mach-O files: arch, signature and, for macos15, the minimum macOS. Each tool's failure is a failure, not an
# empty answer.
macho="$dir.macho"
find "$dir" -type f -print0 | xargs -0 file --mime-type | sed -n 's/: *application\/x-mach-binary$//p' > "$macho"
count=$(wc -l < "$macho" | tr -d ' ')
[ "$count" -gt 0 ] || bad "no Mach-O file found: the tarball is not a pack"
while IFS= read -r f; do
    rel=${f#"$dir"/}
    archs=$(lipo -archs "$f") || { bad "$rel: lipo could not read it"; continue; }
    [ "$archs" = arm64 ] || bad "$rel is not arm64-only ($archs)"
    codesign --verify --strict "$f" > /dev/null 2>&1 || bad "$rel fails codesign --verify --strict"
    build=$(vtool -show-build "$f" 2>&1) || { bad "$rel: vtool could not read it"; continue; }
    minos=$(printf '%s\n' "$build" | awk '/cmd LC_VERSION_MIN_MACOSX/ {legacy = 1} $1 == "minos" {print $2; exit} legacy && $1 == "version" {print $2; exit}')
    [ -n "$minos" ] || { bad "$rel: no minimum macOS in its load commands"; continue; }
    if newer "$minos" "$floor"; then
        bad "$rel needs macOS $minos; the $expect pack must run from $floor"
    fi
done < "$macho"
rm -f "$macho"

# The server's flags, through check_help_flags: a wrapper that puts `serve` before --help.
cat > "$dir/serve-help" <<WRAP
#!/bin/sh
exec "$dir/bin/omlx" serve "\$@"
WRAP
chmod +x "$dir/serve-help"
check_help_flags "$dir/serve-help" "${serve_flags[@]}" || fail=1

# Imports with the launcher's own interpreter and flags. xgrammar imports `torch` at module level; the pack
# ships oMLX's stub instead of torch (omlx/_torch_stub.py), which oMLX installs before its first xgrammar use,
# so the check does the same.
if ! out=$("$dir/python/bin/python3" -I -c 'import mlx.core, omlx
from omlx import _torch_stub
assert _torch_stub.install(), "a real torch is in the pack"
import xgrammar' 2>&1); then
    printf '%s\n' "$out" | tail -15 >&2
    bad "bin/omlx's interpreter cannot import mlx.core, omlx and xgrammar"
fi

# The patches, reversed for real and in the opposite order of the build, on the extraction (disposable, and last
# because it rewrites sources the import check above runs): a stack is checked as a stack. -R with --force
# --fuzz=0: the direction is the one asked for (without --force patch can quietly apply a hunk forward when it
# looks already reversed, and then a pack of the original sources passes), and a hunk must match exactly.
site_packages="$dir/python/lib/python3.11/site-packages"
for ((i = ${#MLX_PATCH_FILES[@]} - 1; i >= 0; i--)); do
    p=${MLX_PATCH_FILES[$i]}
    name=$(basename "$p")
    if ! out=$(patch -p1 -R --force --fuzz=0 --no-backup-if-mismatch -d "$site_packages" < "$p" 2>&1); then
        [ -z "$out" ] || printf '%s\n' "$out" | tail -10 >&2
        bad "patch $name is not what the shipped tree carries (reverse failed)"
    fi
done

if [ "$fail" -ne 0 ]; then
    echo "engine/mlx/check.sh: $tarball FAILED" >&2
    exit 1
fi
echo "engine/mlx/check.sh: $tarball ok ($expect, $count Mach-O files, $((bytes / 1024 / 1024)) MiB compressed)"
