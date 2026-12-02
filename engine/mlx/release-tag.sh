#!/usr/bin/env bash
# The tag of a pack revision, refused when it is taken: prints notes-mlx-omlx-<OMLX_VERSION>-r<revision>, and fails
# when a published release or a git tag of that name exists (a tag with no release counts: publishing would
# adopt a tag nobody built this pack for). A draft release does not block: a failed earlier run leaves one, and
# publish.sh replaces it. Read-only; needs GH_TOKEN and GITHUB_REPOSITORY.
#   engine/mlx/release-tag.sh <revision>
set -euo pipefail

here=$(cd "$(dirname "$0")" && pwd)
# shellcheck source=lib.sh
. "$here/lib.sh"
revision=${1:?usage: $0 <revision>}
repo=${GITHUB_REPOSITORY:?GITHUB_REPOSITORY is not set}
case $revision in *[!0-9]* | '' | 0*) echo "engine/mlx/release-tag.sh: the revision must be a positive number without leading zeros, not '$revision'" >&2; exit 1 ;; esac
tag="notes-mlx-omlx-${OMLX_VERSION}-r${revision}"

# Both probes must succeed: a failed API call is not "no such tag".
refs=$(gh api "repos/$repo/git/matching-refs/tags/$tag") || { echo "engine/mlx/release-tag.sh: cannot list the tags of $repo" >&2; exit 1; }
if [ "$(printf '%s' "$refs" | jq --arg r "refs/tags/$tag" '[.[] | select(.ref == $r)] | length')" != 0 ]; then
    echo "engine/mlx/release-tag.sh: the git tag $tag exists; its assets are immutable: dispatch the next revision" >&2
    exit 1
fi
releases=$(gh release list --repo "$repo" --limit 1000 --json tagName,isDraft) || { echo "engine/mlx/release-tag.sh: cannot list the releases of $repo" >&2; exit 1; }
if [ "$(printf '%s' "$releases" | jq --arg t "$tag" '[.[] | select(.tagName == $t and (.isDraft | not))] | length')" != 0 ]; then
    echo "engine/mlx/release-tag.sh: the release $tag exists; its assets are immutable: dispatch the next revision" >&2
    exit 1
fi
echo "$tag"
