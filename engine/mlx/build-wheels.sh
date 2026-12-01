#!/usr/bin/env bash
# The wheels stage: build every direct-git dependency of the pinned oMLX wheel into a wheel.
#   engine/mlx/build-wheels.sh <work-dir> <out-dir>   -> <out-dir>/*.whl and <out-dir>/gitwheels.lock
#
# uv and pip cannot hash a `git+https://...@commit` requirement, so the pack never installs one: each is
# built here once, published as an asset of the pack's own release tag (the `wheels` job of
# notes-mlx-pack.yml), and the pack locks against those assets by hash. gitwheels.lock is that lock
# (`name==version` plus the wheel's sha256); build.sh reads it with --find-links, so it carries no URL.
#
# The git dependencies are read from the oMLX wheel's own metadata, not assumed: a wheel that names one
# that pins.env does not list, or at another commit, fails here.
set -euo pipefail

here=$(cd "$(dirname "$0")" && pwd)
# shellcheck source=lib.sh
. "$here/lib.sh"
work=${1:?usage: $0 <work-dir> <out-dir>}
out=${2:?usage: $0 <work-dir> <out-dir>}
mkdir -p "$work" "$out"
work=$(cd "$work" && pwd)
out=$(cd "$out" && pwd)
[ "$(uname -s)-$(uname -m)" = Darwin-arm64 ] || { echo "engine/mlx/build-wheels.sh: an arm64 Mac is required" >&2; exit 1; }

command -v uv > /dev/null || { echo "engine/mlx/build-wheels.sh: uv is not on PATH" >&2; exit 1; }
mlx_fetch_python "$work" "$work"
py="$work/python/bin/python3"
# The build backends come from a hashed, binary-only lock into a scratch environment, and pip builds with
# --no-build-isolation: no build dependency is fetched outside a hash (a build backend runs arbitrary code).
rm -rf "${work:?}/buildenv"
"$py" -m venv "$work/buildenv"
uv pip install --python "$work/buildenv/bin/python" --cache-dir "$work/uv-cache" --no-config --no-deps \
    --require-hashes --only-binary :all: -r "$here/build-requires.lock" > "$work/buildenv.log" 2>&1 \
    || { tail -20 "$work/buildenv.log" >&2; echo "engine/mlx/build-wheels.sh: installing the build backends failed" >&2; exit 1; }
bpy="$work/buildenv/bin/python"
mlx_fetch "$OMLX_WHEEL_URL" "$OMLX_WHEEL_SHA256" "$work/$OMLX_WHEEL_NAME"

# The git requirements of the oMLX wheel, as "name url@commit" lines, and the pins the same lines must equal.
found=$("$py" -I - "$work/$OMLX_WHEEL_NAME" <<'PY'
import sys, zipfile
z = zipfile.ZipFile(sys.argv[1])
meta = next(n for n in z.namelist() if n.endswith(".dist-info/METADATA"))
for line in z.read(meta).decode().splitlines():
    # An optional extra (omlx[audio] names mlx-audio again) is not installed: only the base requirements are.
    if line.startswith("Requires-Dist:") and "git+" in line and "extra ==" not in line:
        spec = line.split(":", 1)[1].split(";")[0].strip()
        name, url = (p.strip() for p in spec.split(" @ git+", 1))
        print(name.lower(), url)
PY
) || { echo "engine/mlx/build-wheels.sh: could not read the oMLX wheel metadata" >&2; exit 1; }
want=$(for p in MLXLM:mlx-lm MLXEMB:mlx-embeddings MLXVLM:mlx-vlm MLXAUDIO:mlx-audio; do
    repo=OMLX_${p%%:*}_REPO commit=OMLX_${p%%:*}_COMMIT
    echo "${p##*:} ${!repo}@${!commit}"
done)
if [ "$(printf '%s\n' "$found" | sort)" != "$(printf '%s\n' "$want" | sort)" ]; then
    echo "engine/mlx/build-wheels.sh: the git dependencies of $OMLX_WHEEL_NAME differ from engine/pins.env" >&2
    echo "--- the wheel names:" >&2; printf '%s\n' "$found" >&2
    echo "--- pins.env lists:" >&2; printf '%s\n' "$want" >&2
    exit 1
fi

rm -f "$out"/*.whl "$out/gitwheels.lock"
rm -rf "${work:?}/src"
mkdir -p "$work/src"
while read -r name spec; do
    # The wheel must come out byte-identical on every run, or gitwheels.lock (and the pack's hashed lock against
    # it) changes with each build. A wheel records the mtime of every file it holds, and a fresh clone stamps them
    # with the clone time. So: a clone of the full history without blobs (setuptools-scm needs the tags), the commit checked out, and the build
    # told that the time is the commit's own committer time, which wheel and setuptools read from SOURCE_DATE_EPOCH.
    url=${spec%@*} commit=${spec##*@}
    git clone --quiet --filter=blob:none "$url" "$work/src/$name" > "$work/wheel-$name.log" 2>&1 \
        && git -C "$work/src/$name" -c advice.detachedHead=false checkout --quiet "$commit" >> "$work/wheel-$name.log" 2>&1 \
        || { tail -20 "$work/wheel-$name.log" >&2; echo "engine/mlx/build-wheels.sh: fetching $name from $spec failed" >&2; exit 1; }
    [ "$(git -C "$work/src/$name" rev-parse HEAD)" = "$commit" ] || { echo "engine/mlx/build-wheels.sh: $name checked out a commit other than $commit" >&2; exit 1; }
    epoch=$(git -C "$work/src/$name" log -1 --format=%ct "$commit")
    # A zip entry cannot be older than 1980-01-01.
    [ "$epoch" -ge 315532800 ] || { echo "engine/mlx/build-wheels.sh: $name commit time $epoch is before 1980" >&2; exit 1; }
    # setuptools-scm gives mlx-lm a local version (0.32.3.dev8+g0d4d3d0): GitHub rewrites a `+` in an asset
    # name and the wheel filename then stops parsing. no-local-version keeps the public part; the commit is
    # in pins.env and in the release notes of the pack tag.
    envname=SETUPTOOLS_SCM_OVERRIDES_FOR_$(printf '%s' "$name" | tr 'a-z-' 'A-Z_')
    if ! env SOURCE_DATE_EPOCH="$epoch" "$envname"='{local_scheme="no-local-version"}' "$bpy" -m pip wheel --no-build-isolation --no-deps --no-cache-dir --quiet -w "$out" "$work/src/$name" > "$work/wheel-$name.log" 2>&1; then
        tail -20 "$work/wheel-$name.log" >&2
        echo "engine/mlx/build-wheels.sh: building $name from $spec failed" >&2
        exit 1
    fi
done <<< "$found"

# One wheel per dependency, pure python (a git dependency that compiled would be arm64-only and need its
# own review), no `+` in a name.
n=$(printf '%s\n' "$found" | wc -l | tr -d ' ')
count=$(find "$out" -maxdepth 1 -name '*.whl' | wc -l | tr -d ' ')
[ "$count" = "$n" ] || { echo "engine/mlx/build-wheels.sh: built $count wheels for $n dependencies" >&2; exit 1; }
for whl in "$out"/*.whl; do
    case $(basename "$whl") in
        *+*) echo "engine/mlx/build-wheels.sh: $whl has a local version; the asset name would change" >&2; exit 1 ;;
        *-py3-none-any.whl | *-py2.py3-none-any.whl) ;;
        *) echo "engine/mlx/build-wheels.sh: $whl is not a pure-python wheel" >&2; exit 1 ;;
    esac
    base=$(basename "$whl")
    pkg=$(printf '%s' "$base" | cut -d- -f1 | tr '_' '-')
    ver=$(printf '%s' "$base" | cut -d- -f2)
    printf '%s==%s \\\n    --hash=sha256:%s\n' "$pkg" "$ver" "$(shasum -a 256 "$whl" | cut -d' ' -f1)" >> "$out/gitwheels.lock"
done
echo "built $count wheels in $out"
cat "$out/gitwheels.lock"
