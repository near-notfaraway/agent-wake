#!/bin/sh
# Build the current native CGO package and checksum the tracked release directory.
set -eu

repo=$(CDPATH= cd -- "$(dirname -- "$0")/.." && pwd -P)
cd "$repo"
system=$(go env GOHOSTOS)
arch=$(go env GOHOSTARCH)
case "$system/$arch" in
    darwin/arm64|darwin/amd64|linux/arm64|linux/amd64) ;;
    *)
        printf '%s\n' "Unsupported package target: $system/$arch" >&2
        exit 1
        ;;
esac
[ "$(go env GOOS)/$(go env GOARCH)" = "$system/$arch" ] || {
    printf '%s\n' "Package builds require the native Go target and C compiler" >&2
    exit 1
}

output=$repo/release
stage=$(mktemp -d "${TMPDIR:-/tmp}/agent-wake-package-XXXXXX")
trap 'rm -rf -- "$stage"' EXIT
trap 'exit 1' HUP INT TERM

CGO_ENABLED=1 go build -trimpath -ldflags='-s -w' \
    -o "$stage/agent-wake" ./cmd/agent-wake
"$stage/agent-wake" --help >/dev/null
archive=agent-wake_${system}_${arch}.tar.gz
COPYFILE_DISABLE=1 tar -czf "$stage/$archive" -C "$stage" agent-wake
mkdir -p "$output"
for package in "$output"/agent-wake_*.tar.gz; do
    [ -f "$package" ] || continue
    case "$package" in
        "$output"/agent-wake_v*.tar.gz) rm -- "$package" ;;
    esac
done
mv "$stage/$archive" "$output/$archive"

cd "$output"
for package in agent-wake_*.tar.gz; do
    if command -v sha256sum >/dev/null 2>&1; then
        sha256sum "$package"
    else
        shasum -a 256 "$package"
    fi
done > "$stage/checksums.txt"
mv "$stage/checksums.txt" checksums.txt
printf '%s\n' "$output/$archive"
