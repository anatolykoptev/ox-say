#!/usr/bin/env bash
# Publish a checked pack as one release. The order is the safety:
#   1. preflight: refuse when a published release or a git tag of that name exists (a failed read is an error);
#   2. reserve the tag at the intended commit (a lightweight ref), before any release exists;
#   3. create a DRAFT release for that tag with every asset (--verify-tag: it can only attach to the reserved tag);
#   4. verify the draft, by its release ID, has exactly the expected assets, then publish by ID.
# Nothing happens after publication: no ref check, and a published release or a tag is never deleted. Before
# publication a failure deletes only the draft this run created (by ID, never by tag name). The reserved tag stays
# (an unpublished tag is harmless, and a revision that failed is not reused: dispatch the next one).
# Publishers are serialized by the workflow's concurrency group.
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
assets=$(cd "$assets" && pwd)

# 1. Preflight.
tag=$("$here/release-tag.sh" "$revision")
for f in notes-mlx-macos15.tar.gz notes-mlx-macos26.tar.gz gitwheels.lock; do
    [ -s "$assets/$f" ] || { echo "engine/mlx/publish.sh: $assets/$f is missing" >&2; exit 1; }
done
ls "$assets"/*.whl > /dev/null || { echo "engine/mlx/publish.sh: no git-dependency wheel in $assets" >&2; exit 1; }
(cd "$assets" && rm -f SHA256SUMS && sha256sum -- ./*.tar.gz ./*.whl gitwheels.lock | sed 's| \./| |' > SHA256SUMS && cat SHA256SUMS)

# drafts_of_tag: the IDs of the draft releases that name the tag. A failed read fails the call.
drafts_of_tag() {
    gh api --paginate "repos/$repo/releases" --jq ".[] | select(.draft and .tag_name == \"$tag\") | .id"
}

# State: "none" (nothing of ours to clean), "creating" (a draft may exist, ID unknown), "draft" (ID known), "published"
# (publication was attempted: from here nothing is ever deleted).
state=none
draft_id=""
before=""
cleanup() {
    local rc=$?
    case $state in
        draft) gh api -X DELETE "repos/$repo/releases/$draft_id" > /dev/null 2>&1 \
            && echo "engine/mlx/publish.sh: deleted the draft $draft_id of this run" >&2 ;;
        creating)
            # The create call failed after it may have made a draft: delete the drafts for this tag that did not
            # exist before this run created it, by ID.
            local now id
            now=$(drafts_of_tag 2> /dev/null) || now=""
            for id in $now; do
                case " $before " in *" $id "*) ;; *) gh api -X DELETE "repos/$repo/releases/$id" > /dev/null 2>&1 && echo "engine/mlx/publish.sh: deleted the draft $id of this run" >&2 ;; esac
            done ;;
    esac
    exit "$rc"
}
trap cleanup EXIT

# 2. Reserve the tag at the commit this run built. Failing here (it exists: another writer won) stops without
# deleting anything.
gh api "repos/$repo/git/refs" -f "ref=refs/tags/$tag" -f "sha=$sha" > /dev/null \
    || { echo "engine/mlx/publish.sh: cannot create the tag $tag at $sha (it exists, or the API failed); nothing was changed" >&2; exit 1; }

# 3. The draft, with every asset, attached to the reserved tag only.
before=$(drafts_of_tag | tr '\n' ' ') || { echo "engine/mlx/publish.sh: cannot list the releases" >&2; exit 1; }
state=creating
gh release create "$tag" --repo "$repo" --verify-tag --draft --title "$tag" \
    --notes "Notes MLX pack: two variants, the git-dependency wheels and their lock. Built by notes-mlx-pack.yml from $sha; pins in engine/pins.env." \
    "$assets"/*.tar.gz "$assets"/*.whl "$assets/gitwheels.lock" "$assets/SHA256SUMS"
ids=$(drafts_of_tag) || { echo "engine/mlx/publish.sh: cannot list the releases" >&2; exit 1; }
new=0
for id in $ids; do
    case " $before " in *" $id "*) ;; *) draft_id=$id; new=$((new + 1)) ;; esac
done
[ "$new" = 1 ] || { echo "engine/mlx/publish.sh: expected one new draft for $tag, found $new (drafts: $ids)" >&2; exit 1; }
state=draft

# 4. By ID: still a draft, with exactly the assets this run staged (names and sizes), then publish.
want=$(cd "$assets" && for f in *.tar.gz *.whl gitwheels.lock SHA256SUMS; do printf '%s %s\n' "$f" "$(wc -c < "$f" | tr -d ' ')"; done | sort)
got=$(gh api "repos/$repo/releases/$draft_id" --jq 'select(.draft) | .assets[] | "\(.name) \(.size)"' | sort) \
    || { echo "engine/mlx/publish.sh: cannot read the draft $draft_id" >&2; exit 1; }
if [ "$want" != "$got" ]; then
    echo "engine/mlx/publish.sh: the draft $draft_id does not hold the staged assets" >&2
    echo "--- staged:" >&2; printf '%s\n' "$want" >&2
    echo "--- draft:" >&2; printf '%s\n' "$got" >&2
    exit 1
fi
state=published
gh api -X PATCH "repos/$repo/releases/$draft_id" -F draft=false > /dev/null
echo "published $tag (release $draft_id)"
