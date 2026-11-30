#!/usr/bin/env bash
# Publish a checked pack as one release, in this order, and delete nothing, ever:
#   1. preflight: refuse when a published release or a git tag of that name exists (a failed read is an error);
#   2. reserve the tag as a lightweight ref at the commit this run built;
#   3. create a DRAFT release for that tag through the REST API; its id and upload_url come from that response, and
#      every later step uses them (never a lookup by tag name);
#   4. upload every asset to that upload_url, verify the draft by ID (exact names and sizes), publish by ID.
# A failure at any step exits non-zero and leaves the draft and the reserved tag as they are: the revision is burned,
# the next dispatch takes the next one, and an owner removes a leftover draft by hand. Cleaning up would need the
# script to guess which release is its own, and a wrong guess deletes someone else's. The pack release is never marked
# the repository's "latest" (make_latest=false on create and on publish): the app's installer and updater read
# releases/latest. Publishers of one revision are serialized by the workflow's concurrency group.
#   engine/mlx/publish.sh <revision> <assets-dir>
# <assets-dir> holds notes-mlx-macos15.tar.gz, notes-mlx-macos26.tar.gz, the git-dependency wheels and gitwheels.lock
# (the files of the same run's wheels and pack jobs). SHA256SUMS is written here, over all of them.
# Needs GH_TOKEN with contents: write, GITHUB_REPOSITORY and GITHUB_SHA (the commit the tag must point at).
set -euo pipefail

here=$(cd "$(dirname "$0")" && pwd)
revision=${1:?usage: $0 <revision> <assets-dir>}
assets=${2:?usage: $0 <revision> <assets-dir>}
repo=${GITHUB_REPOSITORY:?GITHUB_REPOSITORY is not set}
sha=${GITHUB_SHA:?GITHUB_SHA is not set}
token=${GH_TOKEN:?GH_TOKEN is not set}
assets=$(cd "$assets" && pwd)

# 1. Preflight.
tag=$("$here/release-tag.sh" "$revision")
for f in notes-mlx-macos15.tar.gz notes-mlx-macos26.tar.gz gitwheels.lock; do
    [ -s "$assets/$f" ] || { echo "engine/mlx/publish.sh: $assets/$f is missing" >&2; exit 1; }
done
ls "$assets"/*.whl > /dev/null || { echo "engine/mlx/publish.sh: no git-dependency wheel in $assets" >&2; exit 1; }
(cd "$assets" && rm -f SHA256SUMS && sha256sum -- ./*.tar.gz ./*.whl gitwheels.lock | sed 's| \./| |' > SHA256SUMS && cat SHA256SUMS)

# 2. Reserve the tag. Failing here (it exists: another writer won) stops with nothing changed.
gh api "repos/$repo/git/refs" -f "ref=refs/tags/$tag" -f "sha=$sha" > /dev/null \
    || { echo "engine/mlx/publish.sh: cannot create the tag $tag at $sha (it exists, or the API failed); nothing was changed" >&2; exit 1; }

# 3. The draft. make_latest is a string field of the API, hence -f.
created=$(gh api -X POST "repos/$repo/releases" -f "tag_name=$tag" -f "name=$tag" -f "target_commitish=$sha" \
    -f "body=Notes MLX pack: two variants, the git-dependency wheels and their lock. Built by notes-mlx-pack.yml from $sha; pins in engine/pins.env." \
    -F draft=true -f make_latest=false --jq '"\(.id) \(.upload_url)"') \
    || { echo "engine/mlx/publish.sh: creating the draft failed; the tag $tag stays reserved" >&2; exit 1; }
release_id=${created%% *}
upload_url=${created#* }
upload_url=${upload_url%%\{*}
case $release_id in '' | *[!0-9]*) echo "engine/mlx/publish.sh: the draft response has no release id ('$created')" >&2; exit 1 ;; esac
case $upload_url in https://uploads.github.com/repos/"$repo"/releases/"$release_id"/assets) ;; *) echo "engine/mlx/publish.sh: unexpected upload url '$upload_url'" >&2; exit 1 ;; esac
echo "draft release $release_id for $tag"

# 4. Upload by that URL. The token goes to curl through a 0600 header file, not an argument.
hdr=$(mktemp "${TMPDIR:-/tmp}/publish-hdr.XXXXXX")
trap 'rm -f "$hdr"' EXIT
chmod 600 "$hdr"
printf 'Authorization: Bearer %s\n' "$token" > "$hdr"
for f in "$assets"/*.tar.gz "$assets"/*.whl "$assets/gitwheels.lock" "$assets/SHA256SUMS"; do
    name=$(basename "$f")
    curl -fsS --retry 3 --max-time 1800 -X POST -H "@$hdr" -H "Accept: application/vnd.github+json" \
        -H "Content-Type: application/octet-stream" --data-binary "@$f" "$upload_url?name=$name" > /dev/null \
        || { echo "engine/mlx/publish.sh: uploading $name to draft $release_id failed; the draft and the tag stay" >&2; exit 1; }
done

# By ID: still a draft, with exactly the assets this run staged (names and sizes).
want=$(cd "$assets" && for f in *.tar.gz *.whl gitwheels.lock SHA256SUMS; do printf '%s %s\n' "$f" "$(wc -c < "$f" | tr -d ' ')"; done | sort)
got=$(gh api "repos/$repo/releases/$release_id" --jq 'select(.draft) | .assets[] | "\(.name) \(.size)"' | sort) \
    || { echo "engine/mlx/publish.sh: cannot read the draft $release_id" >&2; exit 1; }
if [ "$want" != "$got" ]; then
    echo "engine/mlx/publish.sh: the draft $release_id does not hold the staged assets; it stays unpublished" >&2
    echo "--- staged:" >&2; printf '%s\n' "$want" >&2
    echo "--- draft:" >&2; printf '%s\n' "$got" >&2
    exit 1
fi
gh api -X PATCH "repos/$repo/releases/$release_id" -F draft=false -f make_latest=false > /dev/null
echo "published $tag (release $release_id)"
