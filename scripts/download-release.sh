#!/bin/sh
# Download verified Actions packages and replace the local release directory.
set -eu

fail() {
    printf '%s\n' "agent-wake: $*" >&2
    exit 1
}

case "${1:-}" in
    -h|--help)
        printf '%s\n' "Usage: sh scripts/download-release.sh [run-id]"
        exit 0
        ;;
esac
[ "$#" -le 1 ] || fail "expected at most one workflow run ID"
command -v gh >/dev/null 2>&1 || fail "GitHub CLI (gh) is required"

repo=$(CDPATH= cd -- "$(dirname -- "$0")/.." && pwd -P)
repository=near-notfaraway/agent-wake
output=$repo/release
run_id=${1:-}
if [ -z "$run_id" ]; then
    run_id=$(gh run list --repo "$repository" --workflow build-release.yml \
        --branch master --status success --limit 1 --json databaseId \
        --jq '.[0].databaseId // empty')
fi
case "$run_id" in
    ''|0|*[!0-9]*) fail "a successful workflow run ID is required" ;;
esac
status=$(gh run view "$run_id" --repo "$repository" --json status,conclusion \
    --jq '.status + ":" + .conclusion')
[ "$status" = completed:success ] || fail "workflow run $run_id has not succeeded"
[ ! -L "$output" ] || fail "release directory must not be a symlink"
[ ! -e "$output" ] || [ -d "$output" ] || fail "release must be a directory"

lock=$repo/.release-download.lock
mkdir "$lock" 2>/dev/null || fail "another release download is in progress: $lock"
stage=
cleanup() {
    if [ -n "$stage" ]; then
        if [ -d "$stage/previous" ] && [ ! -e "$output" ]; then
            mv "$stage/previous" "$output" || {
                printf '%s\n' "Restore the previous release from $stage/previous before retrying" >&2
                return 1
            }
        fi
        rm -rf -- "$stage"
    fi
    rmdir "$lock"
}
trap cleanup EXIT
trap 'exit 1' HUP INT TERM
stage=$(mktemp -d "$repo/.release-download-XXXXXX")
for attempt in 1 2 3; do
    if gh run download "$run_id" --repo "$repository" --name agent-wake-release \
        --dir "$stage/download"; then
        break
    fi
    [ "$attempt" -lt 3 ] || fail "cannot download agent-wake-release from run $run_id"
    rm -rf -- "$stage/download"
    printf '%s\n' "Retrying artifact download ($attempt/2)" >&2
done

packages="agent-wake_darwin_amd64.tar.gz agent-wake_darwin_arm64.tar.gz agent-wake_linux_amd64.tar.gz agent-wake_linux_arm64.tar.gz"
for file in $packages checksums.txt; do
    [ -f "$stage/download/$file" ] && [ ! -L "$stage/download/$file" ] ||
        fail "artifact is missing a regular file: $file"
done
awk '
    NF != 2 || length($1) != 64 || $1 ~ /[^0-9a-f]/ ||
    $2 !~ /^agent-wake_(darwin|linux)_(amd64|arm64)\.tar\.gz$/ || seen[$2]++ { exit 1 }
    END { if (NR != 4) exit 1 }
' "$stage/download/checksums.txt" || fail "artifact must contain exactly four platform checksums"
(
    cd "$stage/download"
    if command -v sha256sum >/dev/null 2>&1; then
        sha256sum -c checksums.txt
    elif command -v shasum >/dev/null 2>&1; then
        shasum -a 256 -c checksums.txt
    else
        fail "sha256sum or shasum is required"
    fi
)
for package in $packages; do
    entries=$(tar -tzf "$stage/download/$package") || fail "invalid package: $package"
    [ "$entries" = agent-wake ] || fail "unexpected contents in package: $package"
done

# Prepare the full replacement before renaming, preserving unrelated local files.
mkdir "$stage/release"
if [ -d "$output" ]; then
    cp -R "$output/." "$stage/release/"
fi
for file in $packages checksums.txt; do
    rm -f -- "$stage/release/$file"
    cp "$stage/download/$file" "$stage/release/$file"
done
if [ -d "$output" ]; then
    mv "$output" "$stage/previous"
fi
mv "$stage/release" "$repo/"
printf '%s\n' "Downloaded workflow run $run_id to $output"
