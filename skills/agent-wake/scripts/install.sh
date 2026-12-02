#!/bin/sh
# Install the current platform package from release; stdout is the executable path.
set -eu
umask 077

fail() {
    printf '%s\n' "agent-wake: $*" >&2
    exit 1
}

digest() {
    if command -v sha256sum >/dev/null 2>&1; then
        sha256sum "$1" | awk '{print $1}'
    elif command -v shasum >/dev/null 2>&1; then
        shasum -a 256 "$1" | awk '{print $1}'
    else
        fail "sha256sum or shasum is required"
    fi
}

release_dir=
while [ "$#" -gt 0 ]; do
    case "$1" in
        --release-dir)
            [ "$#" -ge 2 ] || fail "--release-dir requires a directory"
            release_dir=$2
            shift 2
            ;;
        -h|--help)
            printf '%s\n' "Usage: sh install.sh [--release-dir <local-release-directory>]"
            exit 0
            ;;
        *) fail "unknown argument: $1" ;;
    esac
done

case "$(uname -s)" in
    Darwin) system=darwin ;;
    Linux) system=linux ;;
    *) fail "supported systems are macOS and Linux" ;;
esac
case "$(uname -m)" in
    arm64|aarch64) arch=arm64 ;;
    x86_64|amd64) arch=amd64 ;;
    *) fail "supported architectures are arm64 and amd64" ;;
esac

data_home=${XDG_DATA_HOME:-"$HOME/.local/share"}
case "$data_home" in
    /*) ;;
    *) fail "XDG_DATA_HOME must be an absolute path" ;;
esac
mkdir -p "$data_home/agent-wake/packages"
root=$(CDPATH= cd -- "$data_home/agent-wake" && pwd -P)
bin_dir=$HOME/.local/bin
mkdir -p "$bin_dir"
[ ! -e "$bin_dir/agent-wake" ] || [ -L "$bin_dir/agent-wake" ] ||
    fail "$bin_dir/agent-wake already exists and is not a symlink"
lock=$root/.install.lock
mkdir "$lock" 2>/dev/null || fail "installation is already in progress: $lock"
stage=
cleanup() {
    [ -z "$stage" ] || rm -rf -- "$stage"
    rmdir "$lock"
}
trap cleanup EXIT
trap 'exit 1' HUP INT TERM

stage=$(mktemp -d "$root/.install-XXXXXX")
archive=agent-wake_${system}_${arch}.tar.gz
base=${AGENT_WAKE_RELEASE_URL:-https://github.com/near-notfaraway/agent-wake/releases/latest/download}

fetch() {
    if [ -n "$release_dir" ]; then
        cp "$release_dir/$1" "$stage/$1" || fail "cannot read $release_dir/$1"
    else
        command -v curl >/dev/null 2>&1 || fail "curl is required to download a package"
        curl --fail --silent --show-error --location \
            --proto '=https' --proto-redir '=https' \
            --connect-timeout 15 --max-time 300 \
            --output "$stage/$1" "${base%/}/$1" ||
            fail "cannot download $1; check the latest GitHub Release, HTTPS mirror, or use --release-dir"
    fi
}

fetch checksums.txt
expected=$(awk -v name="$archive" '
    $2 == name { value = $1; count++ }
    END { if (count != 1) exit 1; print value }
' "$stage/checksums.txt") || fail "release checksum entry is missing or duplicated for $archive"
[ "${#expected}" -eq 64 ] || fail "invalid package checksum"
case "$expected" in
    *[!0-9a-f]*) fail "invalid package checksum" ;;
esac

# Older installers cache only the CLI, even from an archive containing both files.
destination=$root/packages/bundle-$expected
[ ! -L "$destination" ] || fail "installed package directory must not be a symlink"
if [ -e "$destination" ]; then
    for binary in agent-wake agent-wake-system-listener; do
        [ -f "$destination/$binary" ] && [ -x "$destination/$binary" ] &&
            [ -f "$destination/$binary.sha256" ] ||
            fail "existing installation is incomplete: $binary; preserve any running service before repairing it"
        [ "$(digest "$destination/$binary")" = "$(cat "$destination/$binary.sha256")" ] ||
            fail "existing installation checksum mismatch: $binary; preserve any running service before repairing it"
    done
else
    fetch "$archive"
    [ "$(digest "$stage/$archive")" = "$expected" ] || fail "package checksum mismatch; retry after release finishes updating"

    # Extract to stdout so archive paths and symlinks cannot write outside staging.
    for binary in agent-wake agent-wake-system-listener; do
        tar -xOzf "$stage/$archive" "$binary" > "$stage/$binary" &&
            [ -s "$stage/$binary" ] ||
            fail "package has no $binary executable; use a Release that includes both binaries"
        chmod 755 "$stage/$binary"
        digest "$stage/$binary" > "$stage/$binary.sha256"
    done
    "$stage/agent-wake" --help >/dev/null || fail "package executable cannot run on this system"
    rm "$stage/$archive" "$stage/checksums.txt"
    mv "$stage" "$destination"
    stage=$(mktemp -d "$root/.install-XXXXXX")
fi
ln -sfn "$destination/agent-wake" "$bin_dir/agent-wake"
printf '%s\n' "$destination/agent-wake" > "$stage/current"
mv "$stage/current" "$root/current"
case ":${PATH:-}:" in
    *":$bin_dir:"*) ;;
    *) printf '%s\n' 'Add agent-wake to PATH: export PATH="$HOME/.local/bin:$PATH"' >&2 ;;
esac
printf '%s\n' "$destination/agent-wake"
