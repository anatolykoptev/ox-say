#!/usr/bin/env bash
# The gate on a built pack: unpack the tarball as shipped and fail on any of
#   - a Mach-O file that is not arm64-only;
#   - a Mach-O file that fails `codesign --verify --strict`;
#   - a macos15 pack with a Mach-O file whose minimum macOS is newer than 15 (a dependency wheel built for 26);
#   - a compressed size over 400 MB;
#   - `bin/omlx serve --help` lacking a flag the daemon starts it with;
#   - `bin/omlx`'s interpreter failing to import mlx.core, omlx and xgrammar (imports only: no model is
#     loaded and no kernel runs, so the check needs no GPU).
#   engine/mlx/check.sh <notes-mlx-<variant>.tar.gz>
# Every check runs, so one run lists all the failures.
set -euo pipefail

here=$(cd "$(dirname "$0")" && pwd)
# shellcheck source=../lib-check.sh
. "$here/../lib-check.sh"
tarball=${1:?usage: $0 <notes-mlx-variant.tar.gz>}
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
variant=$(sed -n 's/^variant=//p' "$dir/pack-info.txt")
fail=0
bad() { echo "engine/mlx/check.sh: $*" >&2; fail=1; }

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
    if [ "$variant" = macos15 ]; then
        build=$(vtool -show-build "$f" 2>&1) || { bad "$rel: vtool could not read it"; continue; }
        minos=$(printf '%s\n' "$build" | awk '/cmd LC_VERSION_MIN_MACOSX/ {legacy = 1} $1 == "minos" {print $2; exit} legacy && $1 == "version" {print $2; exit}')
        [ -n "$minos" ] || { bad "$rel: no minimum macOS in its load commands"; continue; }
        [ "${minos%%.*}" -le 15 ] || bad "$rel needs macOS $minos; the macos15 pack must run on 15"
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
echo "engine/mlx/check.sh: $tarball ok ($variant, $count Mach-O files, $((bytes / 1024 / 1024)) MiB compressed)"
