#!/bin/sh
set -eu

if [ "$#" -ne 5 ]; then
    echo 'usage: sh build-offline.sh INPUT_DIR OUTPUT SOURCE_SHA256 GO_SHA256 TYPESCRIPT_SHA256' >&2
    exit 1
fi

umask 077
# Do not build if the host cannot give the build a private network namespace.
exec /usr/bin/env -i PATH=/usr/bin:/bin LC_ALL=C TZ=UTC \
    unshare --user --map-root-user --net -- /bin/sh -eu -s -- "$@" <<'BUILD'
inputs=$1
output=$2
work=$(mktemp -d)
staged=
cleanup() {
    if [ -n "$staged" ]; then rm -f -- "$staged"; fi
    rm -rf -- "$work"
}
trap cleanup EXIT
trap 'exit 1' HUP INT TERM

fail() { printf 'offline build: %s\n' "$*" >&2; exit 1; }

[ "$(uname -s -m)" = 'Linux x86_64' ] || fail 'qualification requires Linux x86-64'

pin_input() {
    name=$1
    pin=$2
    case "$pin" in
        *[!0-9a-f]*) fail "invalid SHA-256 pin for $name" ;;
    esac
    [ "${#pin}" -eq 64 ] || fail "invalid SHA-256 pin for $name"
    # Verify a private copy, then extract that same copy.
    cp -- "$inputs/$name" "$work/$name"
    sum=$(sha256sum < "$work/$name")
    [ "${sum%% *}" = "$pin" ] || fail "$name does not match the approved SHA-256"
}
pin_input source.tar "$3"
pin_input go.tar.gz "$4"
pin_input typescript-linux-x64.tgz "$5"

build() (
    tree=$work/$1
    mkdir -p -- "$tree/src" "$tree/home" "$tree/tmp"
    tar --no-same-owner --no-same-permissions -xf "$work/source.tar" -C "$tree/src"
    tar --no-same-owner --no-same-permissions -xzf "$work/go.tar.gz" -C "$tree"
    go=$tree/go/bin/go
    cd "$tree/src"

    export HOME="$tree/home" TMPDIR="$tree/tmp" GOPATH="$tree/gopath"
    export GOCACHE="$tree/cache" GOMODCACHE="$tree/modules"
    export GOENV=off GOWORK=off GOTOOLCHAIN=local
    export GOPROXY=off GOSUMDB=off GOVCS='*:off'
    export CGO_ENABLED=0 GOOS=linux GOARCH=amd64 GOAMD64=v1
    "$go" telemetry off

    # Check the Go graph before using the qualification command or executing the compiler.
    modules=$("$go" list -mod=readonly -m all)
    [ "$modules" = tuktuk ] || fail 'unexpected Go modules in the build graph'
    "$go" build -mod=readonly -o "$tree/qualify" ./release/qualify
    "$tree/qualify" offline-web "$work/typescript-linux-x64.tgz"
    "$go" build -mod=readonly -trimpath -buildvcs=false -ldflags=-buildid= \
        -o "$tree/tuktuk" ./cmd/tuktuk
    "$tree/qualify" artifact "$tree/tuktuk"
)
build first
build second
first=$(sha256sum < "$work/first/tuktuk")
second=$(sha256sum < "$work/second/tuktuk")
[ "$first" = "$second" ] || fail 'the two build digests differ'

staged=$(mktemp -- "$(dirname -- "$output")/.tuktuk-build-XXXXXXXXXX")
cp -- "$work/first/tuktuk" "$staged"
chmod 0755 -- "$staged"
# Publish the completed file without overwriting any existing output.
ln -T -- "$staged" "$output"
printf '%s\n' "${first%% *}"
BUILD
