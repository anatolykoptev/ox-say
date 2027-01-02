# shellcheck shell=bash
# Sourced by engine/build.sh: the Rust half of ox-tinyasr (TinyASR language packs). Building it needs Rust, which a
# plain source install may not have: there the engine is skipped with a line saying so. A distribution build
# (OX_SAY_DIST=1) always builds it and fails without the pinned toolchain.

# want_tinyasr <out-dir>: true when this build makes ox-tinyasr. When it does not, a binary an earlier build left in
# out-dir is removed, so the installer cannot pick it up.
want_tinyasr() {
    if [ "${OX_SAY_DIST:-0}" = 1 ] || rustup which --toolchain "$TINYASR_RUST" cargo > /dev/null 2>&1; then
        return 0
    fi
    # Otherwise the cargo on PATH builds it, and the library's edition 2024 needs 1.85.
    local minor
    minor=$(cargo --version 2> /dev/null | sed -n 's/^cargo 1\.\([0-9]*\)\..*/\1/p')
    if [ "${minor:-0}" -ge 85 ]; then
        return 0
    fi
    echo "engine/build.sh: no Rust 1.85 or newer (cargo) on PATH — skipping ox-tinyasr, the TinyASR language packs; install it from https://rustup.rs"
    rm -f "$1/ox-tinyasr" "$1/licenses/tinyasr.LICENSE" "$1/licenses/silero-vad.LICENSE"
    return 1
}

# build_tinyasr_lib <engine-dir> <work-dir> <arch>: fetches the pinned library (only what the build needs, the whole
# repository is large) and builds libtinyasr.a. Sets tinyasr_src, tinyasr_lib and tinyasr_gen (the directory of
# the generated header that embeds the Silero voice activity model the library takes).
build_tinyasr_lib() {
    local here=$1 work=$2 arch=$3 triple cargo stamp actual
    tinyasr_src="$work/tinyasr"
    tinyasr_gen="$work/tinyasr-gen"
    case $arch in
        arm64) triple=aarch64-apple-darwin ;;
        x86_64) triple=x86_64-apple-darwin ;;
    esac
    stamp="$TINYASR_REPO $TINYASR_COMMIT"
    if ! fresh "$tinyasr_src" "$stamp"; then
        rm -rf "$tinyasr_src"
        git init --quiet "$tinyasr_src"
        git -C "$tinyasr_src" remote add origin "$TINYASR_REPO"
        git -C "$tinyasr_src" sparse-checkout set --no-cone /Cargo.toml /LICENSE /src /include /models/silero_vad.onnx.gz
        git -C "$tinyasr_src" fetch --quiet --depth 1 --filter=blob:none origin "$TINYASR_COMMIT"
        git -C "$tinyasr_src" checkout --quiet FETCH_HEAD
        actual=$(git -C "$tinyasr_src" rev-parse HEAD)
        if [ "$actual" != "$TINYASR_COMMIT" ]; then
            echo "tinyasr is $actual, expected the commit $TINYASR_COMMIT" >&2
            exit 1
        fi
        echo "$stamp" > "$tinyasr_src/.ox-say-stamp"
    fi
    cp "$here/tinyasr/Cargo.lock" "$tinyasr_src/Cargo.lock"

    # The pinned toolchain's own binaries: under `rustup run` another cargo and rustc earlier on PATH (Homebrew's)
    # still win, and the pin would not hold.
    local rustc=""
    if cargo=$(rustup which --toolchain "$TINYASR_RUST" cargo 2> /dev/null); then
        rustc=$(rustup which --toolchain "$TINYASR_RUST" rustc)
    elif [ "${OX_SAY_DIST:-0}" = 1 ]; then
        echo "engine/build.sh: a distribution build needs Rust $TINYASR_RUST: rustup toolchain install $TINYASR_RUST" >&2
        exit 1
    else
        cargo=cargo
    fi
    # RUSTFLAGS is cleared for distribution: a target-cpu=native of the caller would put this CPU's instructions
    # into the code every Mac runs. 13.3 is the deployment target of the other engines' distribution builds.
    local env=(CARGO_TARGET_DIR="$work/tinyasr-target")
    if [ -n "$rustc" ]; then
        env+=(RUSTC="$rustc")
    fi
    if [ "${OX_SAY_DIST:-0}" = 1 ]; then
        env+=(RUSTFLAGS= MACOSX_DEPLOYMENT_TARGET=13.3)
    fi
    (cd "$tinyasr_src" && env "${env[@]}" "$cargo" build --release --locked --features c-api --target "$triple") \
        > "$work/tinyasr-cargo.log" 2>&1 || {
        tail -30 "$work/tinyasr-cargo.log" >&2
        exit 1
    }
    # shellcheck disable=SC2034 # read by engine/build.sh
    tinyasr_lib="$work/tinyasr-target/$triple/release/libtinyasr.a"

    mkdir -p "$tinyasr_gen"
    gunzip -c "$tinyasr_src/models/silero_vad.onnx.gz" > "$tinyasr_gen/silero_vad.onnx"
    (cd "$tinyasr_gen" && xxd -i -n kSileroVad silero_vad.onnx |
        sed 's/^unsigned/static const unsigned/' > silero_vad_onnx.h)
}
