# shellcheck shell=bash
# Sourced by engine/mlx/{build,build-wheels,lock,check}.sh: the pins and the helpers the stages share.

mlx_here=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
# shellcheck source=../pins.env source-path=SCRIPTDIR
. "$mlx_here/../pins.env"
: "${OMLX_VERSION:?engine/pins.env has no OMLX_VERSION}" "${PBS_CPYTHON:?no PBS_CPYTHON}" "${MLX_VERSION:?no MLX_VERSION}"

# The directory of the pack's patches: the one definition both stages read. OX_MLX_PATCHES_DIR overrides it
# (scripts/test-mlx-pack-check.sh points it at a fixture).
mlx_patches_dir=${OX_MLX_PATCHES_DIR:-$mlx_here/patches}

# mlx_patches prints every patch of the pack in C-locale name order, one absolute path a line; zero patches is
# zero output. build.sh applies them in this order and check.sh reverses them in the opposite one. A missing
# directory is an error, not zero patches.
mlx_patches() {
    local p
    local files=()
    [ -d "$mlx_patches_dir" ] || { echo "engine/mlx: patches directory $mlx_patches_dir does not exist" >&2; return 1; }
    for p in "$mlx_patches_dir"/*.patch; do
        [ -e "$p" ] || continue
        files+=("$p")
    done
    if [ "${#files[@]}" -gt 0 ]; then
        printf '%s\n' "${files[@]}" | LC_ALL=C sort
    fi
}

# mlx_load_patches fills MLX_PATCH_FILES (empty for zero patches) from mlx_patches. The status is checked here,
# once, because a `done < <(mlx_patches)` loop would hide an enumeration failure from both stages.
mlx_load_patches() {
    local list p
    MLX_PATCH_FILES=()
    list=$(mlx_patches) || return 1
    if [ -n "$list" ]; then
        while IFS= read -r p; do
            MLX_PATCH_FILES+=("$p")
        done <<< "$list"
    fi
    return 0
}

# mlx_apply_patches <site-packages> <log-dir> <tag>: apply MLX_PATCH_FILES (mlx_load_patches first) in order to
# <site-packages>. Sets MLX_PATCH_NAMES and MLX_PATCH_SHAS, one entry per patch, for pack-info.txt. A failed
# patch, a reject or backup file it leaves, or a hashing failure is an error (status 1). The __pycache__ entries
# of every file a patch touches are deleted, so a cache the wheel shipped cannot outlive the source it was
# built from (the pack's bytecode step is `compileall` without --force, which would keep an up-to-date one).
mlx_apply_patches() {
    local site=$1 logs=$2 tag=$3 i p name sha log before after leftovers touched f d stem
    MLX_PATCH_NAMES=()
    MLX_PATCH_SHAS=()
    [ "${#MLX_PATCH_FILES[@]}" -gt 0 ] || return 0
    before="$logs/patch-leftovers-before-$tag.txt"
    after="$logs/patch-leftovers-after-$tag.txt"
    # Called from an `||` list, so errexit is off in here: every step checks its own status.
    mlx_leftovers "$site" > "$before" || { echo "engine/mlx: cannot scan $site for reject files" >&2; return 1; }
    for ((i = 0; i < ${#MLX_PATCH_FILES[@]}; i++)); do
        p=${MLX_PATCH_FILES[$i]}
        name=$(basename "$p")
        if ! sha=$(shasum -a 256 "$p" | cut -d' ' -f1); then
            echo "engine/mlx: cannot hash patch $name" >&2
            return 1
        fi
        MLX_PATCH_NAMES+=("$name")
        MLX_PATCH_SHAS+=("$sha")
        log="$logs/patch-$tag-$name.log"
        if ! patch -p1 --forward --batch --no-backup-if-mismatch -d "$site" < "$p" > "$log" 2>&1; then
            tail -20 "$log" >&2
            echo "engine/mlx: patch $name failed" >&2
            return 1
        fi
        mlx_leftovers "$site" > "$after" || { echo "engine/mlx: cannot scan $site for reject files" >&2; return 1; }
        leftovers=$(comm -13 "$before" "$after") || { echo "engine/mlx: cannot compare reject-file scans" >&2; return 1; }
        if [ -n "$leftovers" ]; then
            printf '%s\n' "$leftovers" >&2
            echo "engine/mlx: patch $name left a reject or backup file" >&2
            return 1
        fi
        # The files the patch touches: its `+++ b/<path>` lines, one path component stripped (-p1).
        touched=$(awk '/^\+\+\+ / {print $2}' "$p") || return 1
        while IFS= read -r f; do
            case $f in '' | /dev/null) continue ;; esac
            f=${f#*/}
            d=$(dirname "$f")
            stem=$(basename "$f")
            stem=${stem%.py}
            rm -f "$site/$d/__pycache__/$stem".*.pyc || { echo "engine/mlx: cannot drop the cache of $f" >&2; return 1; }
        done <<< "$touched"
    done
}

# mlx_leftovers <dir>: the sorted reject and backup files under <dir>; fails when the scan fails.
mlx_leftovers() {
    local list
    list=$(find "$1" -type f \( -name '*.rej' -o -name '*.orig' \) -print) || return 1
    [ -z "$list" ] || printf '%s\n' "$list" | LC_ALL=C sort
}

# The oMLX wheel, the same for both variants: cp311, macosx_15_0 (the floor), universal2.
OMLX_WHEEL_NAME="omlx-${OMLX_VERSION}-cp311-cp311-macosx_15_0_universal2.whl"
# shellcheck disable=SC2034 # read by the stage scripts that source this file
OMLX_WHEEL_URL="https://github.com/jundot/omlx/releases/download/v${OMLX_VERSION}/${OMLX_WHEEL_NAME}"

# mlx_fetch <url> <sha256> <dest>: download, then compare the sha256 before the file is used. A wrong
# digest removes the download: nothing unverified stays where a later step would pick it up.
mlx_fetch() {
    local url=$1 want=$2 dest=$3 got
    curl -fsSL --retry 3 --connect-timeout 20 --max-time 900 -o "$dest" "$url" || { echo "engine/mlx: download failed: $url" >&2; return 1; }
    got=$(shasum -a 256 "$dest" | cut -d' ' -f1)
    if [ "$got" != "$want" ]; then
        rm -f "$dest"
        echo "engine/mlx: $url has sha256 $got, expected $want" >&2
        return 1
    fi
}

# mlx_fetch_python <work> <dest>: the python-build-standalone CPython of pins.env, unpacked as <dest>/python
# (the install_only archive: a relocatable tree whose python/bin/python3 is the interpreter). The archive is
# downloaded to <work>. Prints nothing.
mlx_fetch_python() {
    local work=$1 dest=$2 archive="cpython-${PBS_CPYTHON}+${PBS_RELEASE}-aarch64-apple-darwin-install_only.tar.gz"
    rm -rf "${dest:?}/python"
    mlx_fetch "https://github.com/astral-sh/python-build-standalone/releases/download/${PBS_RELEASE}/${archive//+/%2B}" "$PBS_SHA256" "$work/python.tar.gz" || return 1
    mkdir -p "$dest"
    tar -xzf "$work/python.tar.gz" -C "$dest" || return 1
    [ -x "$dest/python/bin/python3" ] || { echo "engine/mlx: $archive has no python/bin/python3" >&2; return 1; }
}
