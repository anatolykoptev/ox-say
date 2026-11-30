#!/usr/bin/env bash
# Publish a checked pack as one release: every asset on a DRAFT first, the release made public only when the set is
# complete, so a failed run leaves nothing public and a retry replaces the draft.
#   engine/mlx/publish.sh <revision> <assets-dir>
# <assets-dir> holds notes-mlx-macos15.tar.gz, notes-mlx-macos26.tar.gz, the git-dependency wheels and gitwheels.lock
# (exactly the files of the same run's wheels and pack jobs). SHA256SUMS is written here, over all of them.
# Needs GH_TOKEN with contents: write, GITHUB_REPOSITORY and GITHUB_SHA (the commit the tag must point at).
set -euo pipefail

here=$(cd "$(dirname "$0")" && pwd)
revision=${1:?usage: $0 <revision> <assets-dir>}
assets=${2:?usage: $0 <revision> <assets-dir>}
repo=${GITHUB_REPOSITORY:?GITHUB_REPOSITORY is not set}
sha=${GITHUB_SHA:?GITHUB_SHA is not set}
assets=$(cd "$assets" && pwd)

tag=$("$here/release-tag.sh" "$revision")
for f in notes-mlx-macos15.tar.gz notes-mlx-macos26.tar.gz gitwheels.lock; do
    [ -s "$assets/$f" ] || { echo "engine/mlx/publish.sh: $assets/$f is missing" >&2; exit 1; }
done
ls "$assets"/*.whl > /dev/null || { echo "engine/mlx/publish.sh: no git-dependency wheel in $assets" >&2; exit 1; }

# A draft from a failed earlier run: a draft has no tag yet, so deleting it loses nothing. `gh release view` does
# not find drafts; the list does.
stale=$(gh release list --repo "$repo" --limit 1000 --json tagName,isDraft,name \
    --jq "[.[] | select(.tagName == \"$tag\" and .isDraft)] | length") || { echo "engine/mlx/publish.sh: cannot list the releases" >&2; exit 1; }
if [ "$stale" != 0 ]; then
    echo "engine/mlx/publish.sh: replacing the draft $tag of an earlier run"
    gh release delete "$tag" --repo "$repo" --yes
fi

(cd "$assets" && rm -f SHA256SUMS && sha256sum -- ./*.tar.gz ./*.whl gitwheels.lock | sed 's| \./| |' > SHA256SUMS && cat SHA256SUMS)

gh release create "$tag" --repo "$repo" --draft --target "$sha" --title "$tag" \
    --notes "Notes MLX pack: two variants, the git-dependency wheels and their lock. Built by notes-mlx-pack.yml from $sha; pins in engine/pins.env." \
    "$assets"/*.tar.gz "$assets"/*.whl "$assets/gitwheels.lock" "$assets/SHA256SUMS"
gh release edit "$tag" --repo "$repo" --draft=false

# The tag was created by publishing; it must point at the commit this run built. A pack that does not travel with
# its commit is withdrawn, so the revision can be dispatched again.
got=$(gh api "repos/$repo/git/ref/tags/$tag" --jq '.object.type + " " + .object.sha') || got=unreadable
if [ "$got" != "commit $sha" ]; then
    echo "engine/mlx/publish.sh: the tag $tag is '$got', expected 'commit $sha'; withdrawing the release" >&2
    gh release delete "$tag" --repo "$repo" --yes --cleanup-tag || true
    exit 1
fi
echo "published $tag"
