#!/usr/bin/env bash
# Build the notes MLX pack: oMLX 0.8.4 plus engine/mlx/patches, in a python-build-standalone CPython, arm64-only, for one variant.
#   OX_MLX_WHEELS=<dir> engine/mlx/build.sh <work-dir> <out-dir> <macos15|macos26>
#     -> <out-dir>/notes-mlx-<variant>.tar.gz
#
# <dir> holds the wheels of the wheels stage (build-wheels.sh; in CI the same run's artifact) and its gitwheels.lock.
# The variants differ only in the mlx and mlx-metal wheels (macosx_15_0 or macosx_26_0).
# Everything is installed with --require-hashes --only-binary :all:, into the interpreter's own site-packages
# (the launcher runs `python -I`, which sees no other path). Never `strip`: it invalidates signatures.
# check.sh is the gate on the tarball; the build itself checks only what it needs to continue.
set -euo pipefail

here=$(cd "$(dirname "$0")" && pwd)
# shellcheck source=lib.sh source-path=SCRIPTDIR
. "$here/lib.sh"
work=${1:?usage: OX_MLX_WHEELS=<wheels-dir> $0 <work-dir> <out-dir> <macos15|macos26>}
out=${2:?usage: OX_MLX_WHEELS=<wheels-dir> $0 <work-dir> <out-dir> <macos15|macos26>}
variant=${3:?usage: OX_MLX_WHEELS=<wheels-dir> $0 <work-dir> <out-dir> <macos15|macos26>}
wheels=${OX_MLX_WHEELS:?engine/mlx/build.sh: OX_MLX_WHEELS must name the wheels stage output (wheels and gitwheels.lock)}
case $variant in
    macos15 | macos26) ;;
    *) echo "engine/mlx/build.sh: variant must be macos15 or macos26, not $variant" >&2; exit 1 ;;
esac
[ "$(uname -s)-$(uname -m)" = Darwin-arm64 ] || { echo "engine/mlx/build.sh: an arm64 Mac is required (lipo, codesign)" >&2; exit 1; }
command -v uv > /dev/null || { echo "engine/mlx/build.sh: uv is not on PATH" >&2; exit 1; }
mkdir -p "$work" "$out"
work=$(cd "$work" && pwd)
out=$(cd "$out" && pwd)
wheels=$(cd "$wheels" && pwd)

# The wheels stage lock: once engine/mlx/gitwheels.lock is committed (the pin PR after the tag exists) the
# one in <dir> must equal it, so a later rebuild cannot silently change what the pack installs.
[ -f "$wheels/gitwheels.lock" ] || { echo "engine/mlx/build.sh: $wheels/gitwheels.lock is missing" >&2; exit 1; }
if [ -f "$here/gitwheels.lock" ] && ! cmp -s "$here/gitwheels.lock" "$wheels/gitwheels.lock"; then
    echo "engine/mlx/build.sh: $wheels/gitwheels.lock differs from the pinned engine/mlx/gitwheels.lock" >&2
    exit 1
fi
# The variant lock must pin the mlx of pins.env.
variant_lock="$here/requirements-$variant.lock"
if ! grep -q "/mlx-${MLX_VERSION}-cp311-cp311-" "$variant_lock" || ! grep -q "/mlx_metal-${MLX_VERSION}-" "$variant_lock"; then
    echo "engine/mlx/build.sh: $variant_lock does not pin mlx $MLX_VERSION; run engine/mlx/lock.sh" >&2
    exit 1
fi

pack="$work/pack-$variant"
rm -rf "${pack:?}"
mkdir -p "$pack/bin"
mlx_fetch_python "$work" "$pack"
py="$pack/python/bin/python3"
(cd "$pack/python/bin" && ls) > "$work/bin-before-$variant.txt"

mlx_fetch "$OMLX_WHEEL_URL" "$OMLX_WHEEL_SHA256" "$work/$OMLX_WHEEL_NAME"
printf 'omlx @ file://%s \\\n    --hash=sha256:%s\n' "$work/$OMLX_WHEEL_NAME" "$OMLX_WHEEL_SHA256" > "$work/omlx.lock"

# --no-deps: every dependency is a line of a lock, so nothing is resolved at install time.
if ! uv pip install --python "$py" --cache-dir "$work/uv-cache" --link-mode copy --no-config \
    --no-deps --require-hashes --only-binary :all: --find-links "$wheels" \
    -r "$here/requirements.lock" -r "$wheels/gitwheels.lock" -r "$variant_lock" -r "$work/omlx.lock" \
    > "$work/install-$variant.log" 2>&1; then
    tail -30 "$work/install-$variant.log" >&2
    echo "engine/mlx/build.sh: the hashed install failed" >&2
    exit 1
fi

lib="$pack/python/lib/python3.11"
patch_files=()
patch_names=()
patch_shas=()
while IFS= read -r p; do
    patch_files+=("$p")
done < <(mlx_patches)
if [ "${#patch_files[@]}" -gt 0 ]; then
    leftovers_before="$work/patch-leftovers-before-$variant.txt"
    leftovers_after="$work/patch-leftovers-after-$variant.txt"
    find "$lib/site-packages" -type f \( -name '*.rej' -o -name '*.orig' \) -print | LC_ALL=C sort > "$leftovers_before"
    for ((i = 0; i < ${#patch_files[@]}; i++)); do
        p=${patch_files[$i]}
        name=$(basename "$p")
        if ! sha=$(shasum -a 256 "$p" | cut -d' ' -f1); then
            echo "engine/mlx/build.sh: cannot hash patch $name" >&2
            exit 1
        fi
        patch_names+=("$name")
        patch_shas+=("$sha")
        log="$work/patch-$variant-$name.log"
        if ! patch -p1 --forward --batch --no-backup-if-mismatch -d "$lib/site-packages" < "$p" > "$log" 2>&1; then
            tail -20 "$log" >&2
            echo "engine/mlx/build.sh: patch $name failed" >&2
            exit 1
        fi
        find "$lib/site-packages" -type f \( -name '*.rej' -o -name '*.orig' \) -print | LC_ALL=C sort > "$leftovers_after"
        leftovers=$(comm -13 "$leftovers_before" "$leftovers_after")
        if [ -n "$leftovers" ]; then
            printf '%s\n' "$leftovers" >&2
            echo "engine/mlx/build.sh: patch $name left a reject or backup file" >&2
            exit 1
        fi
    done
fi

# Console scripts uv wrote carry the build machine's interpreter path in their shebang, so they cannot run
# from anywhere else; the launcher is the one entry point. direct_url.json records the build machine's
# paths and nothing reads it at run time.
for f in "$pack"/python/bin/*; do
    grep -qxF -- "$(basename "$f")" "$work/bin-before-$variant.txt" || rm -f "$f"
done
find "$pack/python/lib" -name direct_url.json -delete

# What a server that never builds, installs, edits or draws does not need, left out so the pack fits the size
# gate (the macos26 mlx-metal wheel alone is 35 MB larger than the macos15 one):
#   - pip and setuptools (nothing installs into the tree after this step), tkinter with the Tcl/Tk it loads,
#     IDLE, ensurepip, lib2to3, turtledemo and CPython's own test suite;
#   - the `tests` and `test` directories the wheels carry (numpy, scipy, pandas and pyarrow: about 35 MB compressed);
#   - the public benchmark datasets of oMLX's built-in accuracy eval (omlx/eval/data, 16 MB compressed): each
#     benchmark loads its file inside its own run method, the server never does;
#   - xgrammar's .dSYM debug bundle, a Mach-O that cannot be signed (the codesign gate would fail on it).
# Nothing imported at start-up lives in those places; check.sh imports the entry points to prove it. This is
# deletion, never `strip`.
for d in idlelib tkinter turtledemo ensurepip lib2to3 test site-packages/pip site-packages/setuptools \
    site-packages/pkg_resources site-packages/_distutils_hack; do
    rm -rf "${lib:?}/$d"
done
rm -rf "$lib"/site-packages/omlx/eval/data
rm -f "$lib"/site-packages/distutils-precedence.pth "$lib"/lib-dynload/_tkinter.*.so
rm -rf "$lib"/site-packages/pip-*.dist-info "$lib"/site-packages/setuptools-*.dist-info
rm -rf "${pack:?}"/python/lib/tcl* "${pack:?}"/python/lib/tk* "${pack:?}"/python/lib/itcl* "${pack:?}"/python/lib/thread* "${pack:?}"/python/lib/libtcl*.dylib "${pack:?}"/python/lib/libtk*.dylib
find "$lib/site-packages" -type d \( -name tests -o -name test -o -name '*.dSYM' \) -prune -exec rm -rf {} +
rm -f "$pack/python/bin/pip" "$pack/python/bin/pip3" "$pack/python/bin/pip3.11" "$pack/python/bin/idle3" "$pack/python/bin/idle3.11" "$pack/python/bin/2to3" "$pack/python/bin/2to3-3.11"

# Thin every fat Mach-O to arm64 and sign the changed ones ad hoc; sign anything else whose signature does
# not verify (a Mach-O copied out of a wheel may carry none, and an arm64 kernel kills an unsigned one).
macho="$work/macho-$variant.txt"
find "$pack" -type f -print0 | xargs -0 file --mime-type | sed -n 's/: *application\/x-mach-binary$//p' > "$macho"
thinned=0 signed=0
while IFS= read -r f; do
    archs=$(lipo -archs "$f")
    if [ "$archs" != arm64 ]; then
        case " $archs " in
            *" arm64 "*) ;;
            *) echo "engine/mlx/build.sh: $f has no arm64 slice ($archs)" >&2; exit 1 ;;
        esac
        lipo -thin arm64 "$f" -output "$f.thin"
        cat "$f.thin" > "$f" # keeps the mode and the link count of the original
        rm -f "$f.thin"
        codesign -s - -f "$f" > /dev/null 2>&1
        thinned=$((thinned + 1))
    elif ! codesign --verify --strict "$f" > /dev/null 2>&1; then
        codesign -s - -f "$f" > /dev/null 2>&1
        signed=$((signed + 1))
    fi
done < "$macho"
echo "mach-o files: $(wc -l < "$macho" | tr -d ' '), thinned $thinned, re-signed $signed more"

# Bytecode, so the first start does not compile a hundred thousand lines. unchecked-hash: the tree is
# immutable once shipped, python never has to stat or hash a source to trust its .pyc. A file that does not
# compile (a package's py2 test data) is not a failure of the pack; the log keeps it.
"$py" -I -m compileall -q -j 0 --invalidation-mode unchecked-hash "$pack/python/lib/python3.11" > "$work/compileall-$variant.log" 2>&1 || true
echo "compileall: $(grep -c 'Error compiling' "$work/compileall-$variant.log" || true) files did not compile (see $work/compileall-$variant.log)"

cat > "$pack/bin/omlx" <<'LAUNCHER'
#!/bin/sh
# oMLX's CLI from the pack's own interpreter. -I: no PYTHON* variables, no user site, no cwd on sys.path,
# so the tree behaves the same whatever the daemon's environment holds.
here=$(cd "$(dirname "$0")/.." && pwd)
exec "$here/python/bin/python3" -I -m omlx.cli "$@"
LAUNCHER
chmod 0755 "$pack/bin/omlx"
{
    echo "variant=$variant"
    grep -E '^(OMLX_|PBS_|MLX_)' "$here/../pins.env"
    for ((i = 0; i < ${#patch_files[@]}; i++)); do
        printf 'patch=%s sha256=%s\n' "${patch_names[$i]}" "${patch_shas[$i]}"
    done
} > "$pack/pack-info.txt"

tarball="$out/notes-mlx-$variant.tar.gz"
rm -f "$tarball"
COPYFILE_DISABLE=1 tar -C "$pack" -czf "$tarball" bin python pack-info.txt
echo "built $tarball ($(du -m "$tarball" | cut -f1) MB compressed, $(du -sm "$pack" | cut -f1) MB unpacked)"
