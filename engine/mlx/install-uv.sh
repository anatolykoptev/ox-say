#!/usr/bin/env bash
# Install the uv of engine/pins.env (UV_VERSION, checked against UV_SHA256) into <dir> and print its bin directory.
#   engine/mlx/install-uv.sh <dir>
# The workflows add the printed directory to PATH; a local build may use any uv instead.
set -euo pipefail

here=$(cd "$(dirname "$0")" && pwd)
# shellcheck source=lib.sh
. "$here/lib.sh"
dir=${1:?usage: $0 <dir>}
mkdir -p "$dir"
mlx_fetch "https://github.com/astral-sh/uv/releases/download/${UV_VERSION}/uv-aarch64-apple-darwin.tar.gz" "$UV_SHA256" "$dir/uv.tar.gz"
tar -xzf "$dir/uv.tar.gz" -C "$dir"
"$dir/uv-aarch64-apple-darwin/uv" --version | grep -q "^uv ${UV_VERSION} " || { echo "engine/mlx/install-uv.sh: the installed uv is not ${UV_VERSION}" >&2; exit 1; }
echo "$dir/uv-aarch64-apple-darwin"
