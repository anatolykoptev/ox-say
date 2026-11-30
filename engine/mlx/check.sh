#!/usr/bin/env bash
# The gate on a built pack: unpack the tarball as shipped and fail on any of
#   - a Mach-O file that is not arm64-only;
#   - a Mach-O file that fails `codesign --verify --strict`;
#   - a pack that is not the variant the caller expects (it must carry exactly one `variant=` stamp, equal to it);
#   - a Mach-O file whose deployment target (major.minor.patch) is newer than the variant's floor: 15.0 for
#     macos15; 26.2 for macos26, because the macosx_26_0 mlx wheels are built with minos 26.2 (libmlx, libjaccl and
#     core.so), so dyld refuses them on 26.0 and 26.1;
#   - a compressed size over 400 MB;
#   - `bin/omlx serve --help` lacking a flag the daemon starts it with;
#   - `bin/omlx`'s interpreter failing to import mlx.core, omlx and xgrammar (imports only: no model is
#     loaded and no kernel runs, so the check needs no GPU).
#   engine/mlx/check.sh <notes-mlx-<variant>.tar.gz> <macos15|macos26>
# Every check runs, so one run lists all the failures.
set -euo pipefail

here=$(cd "$(dirname "$0")" && pwd)
# shellcheck source=../lib-check.sh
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

if [ "$fail" -ne 0 ]; then
    echo "engine/mlx/check.sh: $tarball FAILED" >&2
    exit 1
fi
echo "engine/mlx/check.sh: $tarball ok ($expect, $count Mach-O files, $((bytes / 1024 / 1024)) MiB compressed)"
