#!/bin/sh
set -eu

mode=${1-all}
case "$#:$mode" in
    0:all|1:all|1:tui|1:web) ;;
    *) printf 'Usage: %s [all|tui|web]\n' "$0" >&2; exit 2 ;;
esac

CDPATH= cd -- "$(dirname -- "$0")/../.."

if [ "$mode" != web ]; then
    printf '%s\n' '== Terminal rendering =='
    GOENV=off GOWORK=off GOTOOLCHAIN=local GOPROXY=off GOSUMDB=off GOVCS='*:off' \
        go test -mod=readonly -run '^$' \
        -bench '^BenchmarkTerminalRender$/^(turns=90|history-reflow|streaming)$' \
        -benchtime=130ms -benchmem ./internal/tui
fi

if [ "$mode" != tui ]; then
    printf '%s\n' '== Browser rendering (build assets first) =='
    make web
    exec node release/bench/web.mjs
fi
