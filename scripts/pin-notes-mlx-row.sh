#!/bin/bash
# Emit the pinned fields of an MLX notes catalog row (internal/config/notesmodels.go) for a Hugging Face repo:
#
#   scripts/pin-notes-mlx-row.sh <hf-repo> [--local <dir>]
#
# It resolves the repo's current commit through the Hugging Face API, lists the files at that commit and prints the
# row's Revision, URL and Files block plus the TotalBytes. Every size and sha256 comes from bytes this script read:
#   * a file under --local counts only when it has the API's size AND (an LFS file) the sha256 computed here from the
#     local bytes equals the API's LFS oid; anything else is downloaded at the commit and hashed here;
#   * a file with no LFS pointer is always downloaded and hashed: the API's size for it is never trusted.
# A downloaded LFS file whose hash differs from the API's oid is an error, not a quiet pick of either value.
#
# HF_ENDPOINT (default https://huggingface.co) is the API/download host; tests point it at a local fake.
# Hash long local trees with `nice -n 19`. Needs curl, jq and shasum or sha256sum. Compatible with /bin/bash 3.2.
set -eu
set -o pipefail # a failed digest command must not hide behind the cut that follows it

usage() {
    echo "usage: $0 <hf-repo> [--local <dir>]" >&2
    exit 2
}

repo=
local_dir=
while [ $# -gt 0 ]; do
    case $1 in
    --local)
        [ $# -ge 2 ] || usage
        local_dir=$2
        shift 2
        ;;
    -*) usage ;;
    *)
        [ -z "$repo" ] || usage
        repo=$1
        shift
        ;;
    esac
done
[ -n "$repo" ] || usage
case $repo in
*/*/* | */ | /* | *[!A-Za-z0-9._/-]*) echo "pin: the repo must look like owner/name, got $repo" >&2; exit 2 ;;
*/*) ;;
*) echo "pin: the repo must look like owner/name, got $repo" >&2; exit 2 ;;
esac
if [ -n "$local_dir" ] && [ ! -d "$local_dir" ]; then
    echo "pin: --local $local_dir is not a directory" >&2
    exit 2
fi

endpoint=${HF_ENDPOINT:-https://huggingface.co}
tmp=$(mktemp -d "${TMPDIR:-/tmp}/ox-say-pin.XXXXXX")
trap 'find "$tmp" -depth -delete 2>/dev/null || true' EXIT

if command -v shasum >/dev/null 2>&1; then
    sha() { shasum -a 256 "$1" | cut -d' ' -f1; }
else
    sha() { sha256sum "$1" | cut -d' ' -f1; }
fi
size_of() { wc -c <"$1" | tr -d ' '; }
# check_digest <name> <digest>: a row is never emitted with anything but 64 lowercase hex.
check_digest() {
    case $2 in
    *[!0-9a-f]* | "") echo "pin: $1: the digest is not 64 lowercase hex chars ('$2')" >&2; exit 1 ;;
    esac
    [ ${#2} -eq 64 ] || { echo "pin: $1: the digest is not 64 lowercase hex chars ('$2')" >&2; exit 1; }
}
# The status line must not hide a failure: -f turns an HTTP error into a non-zero exit.
get() { curl -fsSL --retry 3 --retry-delay 2 "$@"; }

get "$endpoint/api/models/$repo" >"$tmp/model.json" || { echo "pin: cannot read the model info of $repo" >&2; exit 1; }
commit=$(jq -r '.sha // empty' "$tmp/model.json")
case $commit in
*[!0-9a-f]* | "") echo "pin: the API gave no 40-hex commit for $repo (got '$commit')" >&2; exit 1 ;;
esac
[ ${#commit} -eq 40 ] || { echo "pin: the API gave no 40-hex commit for $repo (got '$commit')" >&2; exit 1; }

get "$endpoint/api/models/$repo/tree/$commit?recursive=true" >"$tmp/tree.json" || { echo "pin: cannot list $repo at $commit" >&2; exit 1; }
# One TSV row per file: path, API size, LFS oid ("-" when the file has no LFS pointer).
jq -r '.[] | select(.type == "file") | [.path, (.lfs.size // .size | tostring), (.lfs.oid // "-")] | @tsv' "$tmp/tree.json" | LC_ALL=C sort >"$tmp/files.tsv"
[ -s "$tmp/files.tsv" ] || { echo "pin: $repo has no files at $commit" >&2; exit 1; }

base="$endpoint/$repo/resolve/$commit"
total=0
: >"$tmp/rows"
while IFS="$(printf '\t')" read -r name api_size oid; do
    case $name in
    */* | .. | .) echo "pin: $name is not a flat file name; a catalog row lists a flat directory" >&2; exit 1 ;;
    esac
    # The fetcher takes the manifest as name:sha256:bytes words (scripts/fetch-models.sh): a name with a colon, a space or
    # anything outside this set would be split or refused there, after the row had been pinned.
    case $name in
    *[!A-Za-z0-9._+@-]* | "") echo "pin: $name is not a file name the fetcher's manifest accepts (letters, digits and . _ + @ - only)" >&2; exit 1 ;;
    esac
    use_local=0
    if [ "$oid" != "-" ] && [ -n "$local_dir" ] && [ -f "$local_dir/$name" ] &&
        [ "$(size_of "$local_dir/$name")" = "$api_size" ]; then
        if [ "$(sha "$local_dir/$name")" = "$oid" ]; then
            use_local=1
        else
            echo "pin: $name: the local file has the API's size but not its LFS oid; downloading it" >&2
        fi
    fi
    if [ "$use_local" = 1 ]; then
        file=$local_dir/$name
        hash=$oid
        src=local
    else
        file=$tmp/dl
        rm -f "$file"
        get -o "$file" "$base/$name" || { echo "pin: cannot download $name at $commit" >&2; exit 1; }
        hash=$(sha "$file")
        check_digest "$name" "$hash"
        src=download
        if [ "$oid" != "-" ] && [ "$hash" != "$oid" ]; then
            echo "pin: $name: the download hashes to ${hash%"${hash#????????}"}, the API's LFS oid starts ${oid%"${oid#????????}"}" >&2
            exit 1
        fi
    fi
    bytes=$(size_of "$file")
    [ -z "$(printf '%s' "$bytes" | tr -d '0-9')" ] && [ "$bytes" -gt 0 ] || { echo "pin: $name is empty" >&2; exit 1; }
    total=$((total + bytes))
    printf '\t\t{Name: "%s", Bytes: %s, SHA256: "%s"},\n' "$name" "$bytes" "$hash" >>"$tmp/rows"
    echo "pin: $name $bytes bytes sha256 ${hash%"${hash#????????}"} ($src)" >&2
done <"$tmp/files.tsv"

echo "Revision: \"$commit\","
echo "URL: \"$base\","
echo "Files: []NotesFile{"
cat "$tmp/rows"
echo "},"
echo "// TotalBytes: $total"
