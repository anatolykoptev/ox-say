# shellcheck shell=bash
# Sourced by engine/mlx/{build,build-wheels,lock,check}.sh: the pins and the helpers the stages share.

mlx_here=$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)
# shellcheck source=../pins.env source-path=SCRIPTDIR
. "$mlx_here/../pins.env"
: "${OMLX_VERSION:?engine/pins.env has no OMLX_VERSION}" "${PBS_CPYTHON:?no PBS_CPYTHON}" "${MLX_VERSION:?no MLX_VERSION}"

# mlx_patches prints every patch of the pack in C-locale name order, one absolute path a line; zero patches is
# zero output. build.sh applies them in this order and check.sh reverses them in the opposite one.
mlx_patches() {
    local p
    local files=()
    [ -d "$mlx_here/patches" ] || return 0
    for p in "$mlx_here"/patches/*.patch; do
        [ -e "$p" ] || continue
        files+=("$p")
    done
    if [ "${#files[@]}" -gt 0 ]; then
        printf '%s\n' "${files[@]}" | LC_ALL=C sort
    fi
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
