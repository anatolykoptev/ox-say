#!/usr/bin/env bash
# Package a release for get.sh: builds the engines in distribution mode and the
# ox-say binary, lays them out as get.sh expects and writes the tarball plus
# SHA256SUMS into dist/.
#   scripts/package-release.sh <version>      e.g. v0.2.0
set -euo pipefail

version=${1:?usage: $0 <version>}
root=$(cd "$(dirname "$0")/.." && pwd -P)
work="$root/build/engine-dist"
stage="$root/build/release/ox-say"
dist="$root/dist"
# One package per architecture, built on a Mac of that architecture: the
# engines, the dictation app and the Go binary all target $(uname -m).
arch=$(uname -m)
case $arch in
    x86_64) goarch=amd64; baseline=check-no-avx512.sh ;;
    arm64) goarch=arm64; baseline=check-arm64-baseline.sh ;;
    *) echo "package-release.sh: unsupported architecture $arch" >&2; exit 1 ;;
esac
asset=ox-say-macos-$arch.tar.gz

# OX_SAY_WITH_AEC: the package ships ox-aec to every user (echo cancellation is on by default);
# the require below makes a build that left none fail here instead of packaging short.
OX_SAY_DIST=1 OX_SAY_WITH_AEC=1 "$root/engine/build.sh" "$work"
VERSION="$version" "$root/app/dictation/build.sh"
(cd "$root" && CGO_ENABLED=0 GOOS=darwin GOARCH=$goarch go build -trimpath \
    -ldflags "-s -w -X main.version=$version" -o "$root/build/ox-say-dist" ./cmd/ox-say)

# The engines must stay within the architecture's distribution baseline:
# x86_64 without AVX-512 (most Intel MacBooks have none), arm64 without the
# i8mm/BF16/SME an M1 lacks. One such instruction is a SIGILL there, and a
# build machine that has it would slip it in silently. The guards fail
# closed on an otool error.
for bin in tts-server ox-stt ox-gigaam ox-align ox-llm $( [ -f "$work/out/ox-diar" ] && echo ox-diar ) $( [ -f "$work/out/ox-clean" ] && echo ox-clean ) $( [ -f "$work/out/ox-aec" ] && echo ox-aec ) $( [ -f "$work/out/audiocpp_server" ] && echo audiocpp_server ); do
    "$root/scripts/$baseline" "$work/out/$bin"
done

rm -rf "$root/build/release" "$dist"
mkdir -p "$stage/bin" "$stage/engine/licenses" "$stage/launchd" "$stage/scripts" "$dist"
echo "$version" > "$stage/VERSION"
cp "$root/build/ox-say-dist" "$stage/bin/ox-say"
cp "$work"/out/tts-server "$work"/out/ox-stt "$work"/out/ox-gigaam "$work"/out/ox-align "$work"/out/ox-llm "$stage/engine/"
# ox-diar: the arm64 package only (the Intel smoke failed, plan Task 20a).
if [ -f "$work/out/ox-diar" ]; then
    cp "$work/out/ox-diar" "$stage/engine/"
fi
# ox-clean (voice cleanup): both packages. The Intel one runs it too (plan decision 8); release.yml asserts it.
if [ -f "$work/out/ox-clean" ]; then
    cp "$work/out/ox-clean" "$stage/engine/"
fi
# ox-aec (meeting echo cancellation): required, both packages — the build above asked for it with
# OX_SAY_WITH_AEC=1, so a missing binary is a broken build, not an engine to skip. Both packages
# carry it (echo cancellation is on by default for every install); release.yml asserts it.
if [ ! -x "$work/out/ox-aec" ]; then
    echo "package-release.sh: OX_SAY_WITH_AEC=1 was set but $work/out has no ox-aec — refusing to package without it" >&2
    exit 1
fi
cp "$work/out/ox-aec" "$stage/engine/"
# ox-tinyasr (TinyASR language packs): both packages; a distribution build always makes it. It is not in the
# baseline loop above: its Rust library picks i8mm/AVX-512 kernels at run time, which those scans cannot tell from
# unguarded instructions.
cp "$work/out/ox-tinyasr" "$stage/engine/"
# VoxCPM2's server: the arm64 package only.
if [ -f "$work/out/audiocpp_server" ]; then
    cp "$work/out/audiocpp_server" "$stage/engine/"
fi
# The precompiled Metal libraries: each engine probes <bin>.metallib next to
# the binary and falls back to the shader source embedded in it, so a package
# without them would still run — with the old first-run shader compile for
# every user. That compile is what this release removes, so refuse to package
# without the libraries. arm64 also carries <bin>-tensor.metallib (Metal4
# devices; only a macOS 26 SDK toolchain builds them).
metallibs="tts-server.metallib ox-stt.metallib ox-align.metallib ox-llm.metallib"
if [ "$arch" = arm64 ]; then
    metallibs="$metallibs ox-gigaam.metallib ox-gigaam-tensor.metallib audiocpp_server.metallib tts-server-tensor.metallib ox-stt-tensor.metallib ox-align-tensor.metallib ox-llm-tensor.metallib"
fi
for lib in $metallibs; do
    if [ -s "$work/out/$lib" ]; then
        continue
    fi
    case $lib in
        *-tensor.metallib)
            echo "package-release.sh: $lib missing from $work/out — it builds only with the Metal toolchain on the macOS 26 SDK (xcodebuild -downloadComponent MetalToolchain on Xcode 26)" >&2 ;;
        *)
            echo "package-release.sh: $lib missing from $work/out — it needs the Metal toolchain (xcodebuild -downloadComponent MetalToolchain)" >&2 ;;
    esac
    exit 1
done
cp "$work"/out/*.metallib "$stage/engine/"
cp "$work"/out/licenses/* "$stage/engine/licenses/"
# Every engine binary the build produced must be in the stage: the expected set is read off the
# build output itself, so an engine name dropped from the copies above fails here.
"$root/scripts/check-package-contents.sh" "$work/out" "$stage/engine"
cp "$root"/launchd/*.plist.in "$stage/launchd/"
cp "$root"/scripts/install-release.sh "$root"/scripts/lib-install.sh "$root"/scripts/fetch-models.sh \
    "$root"/scripts/uninstall.sh "$root"/app/dictation/install-app.sh "$stage/scripts/"
mkdir -p "$stage/app"
ditto "$root/build/dictation/OxSayDictation.app" "$stage/app/OxSayDictation.app"
cp "$root"/LICENSE "$root"/NOTICE "$root"/README.md "$stage/"

# The Go binary is statically linked: ship the license of every module it
# links, the way engine/licenses does for the C++ engines, plus the Go
# runtime's own. A module with no license file fails the package — shipping a
# binary without its notices is worse than no build.
modpath=$(cd "$root" && go list -m)
(cd "$root" && CGO_ENABLED=0 GOOS=darwin GOARCH=$goarch go list -deps -f '{{with .Module}}{{.Path}} {{.Dir}}{{end}}' ./cmd/ox-say | sort -u) \
    > "$work/go-modules.txt"
while read -r mod dir; do
    if [ -z "${mod:-}" ] || [ -z "${dir:-}" ] || [ "$mod" = "$modpath" ]; then
        continue
    fi
    dst="$stage/licenses/go/${mod//\//_}"
    mkdir -p "$dst"
    found=
    for f in "$dir"/LICENSE* "$dir"/LICENCE* "$dir"/COPYING* "$dir"/NOTICE*; do
        if [ -f "$f" ]; then
            cp "$f" "$dst/"
            found=1
        fi
    done
    if [ -z "$found" ]; then
        echo "module $mod ($dir) ships no LICENSE/COPYING/NOTICE — cannot package a binary that links it" >&2
        exit 1
    fi
done < "$work/go-modules.txt"
# Go's own license lives at GOROOT/LICENSE in a source install; Homebrew puts
# it one level above libexec.
golicense=$(go env GOROOT)/LICENSE
[ -f "$golicense" ] || golicense=$(dirname "$(go env GOROOT)")/LICENSE
if [ ! -f "$golicense" ]; then
    echo "Go's LICENSE not found under $(go env GOROOT) or its parent" >&2
    exit 1
fi
mkdir -p "$stage/licenses/go/go"
cp "$golicense" "$stage/licenses/go/go/LICENSE"

# The word lists embedded in the daemon (internal/wordlists/data, go:embed) carry their own licences, which
# NOTICE points at: ship them next to the Go modules' ones. A missing file fails the package.
mkdir -p "$stage/licenses/wordlists"
for f in LICENSE.ru LICENSE.en README.md; do
    if [ ! -f "$root/internal/wordlists/data/$f" ]; then
        echo "internal/wordlists/data/$f is missing — the embedded word lists need their licences in the archive" >&2
        exit 1
    fi
    cp "$root/internal/wordlists/data/$f" "$stage/licenses/wordlists/$f"
done

# Modes. A file the owner cannot write stops the installer when it meets the same file from an earlier install
# (the 0400 FluidAudio licences, and the 0444 Go licences copied out of the read-only module cache). Licences ship
# 0644; every other file at least owner-writable. release.yml asserts it on the built archive.
find "$stage/engine/licenses" "$stage/licenses" -type f -exec chmod 0644 {} +
find "$stage" ! -perm -u+w -exec chmod u+w {} +

# COPYFILE_DISABLE: no AppleDouble ._ files for extended attributes in the archive
COPYFILE_DISABLE=1 tar -C "$root/build/release" -czf "$dist/$asset" ox-say
(cd "$dist" && shasum -a 256 "$asset" > SHA256SUMS)
cat "$dist/SHA256SUMS"
