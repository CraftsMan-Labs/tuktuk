define offline
set -eu; \
[ "$$(uname -s -m)" = 'Linux x86_64' ] || { echo 'Qualification requires Linux x86-64.' >&2; exit 1; }; \
work=$$(mktemp -d); \
trap 'rm -rf -- "$$work"' EXIT; \
trap 'exit 1' HUP INT TERM; \
offline() { \
	env -i PATH="$$PATH" HOME="$$HOME" XDG_CONFIG_HOME="$$work/config" LC_ALL=C TZ=UTC \
		GOENV=off GOWORK=off GOTOOLCHAIN=local GOPROXY=off GOSUMDB=off GOVCS='*:off' \
		GOOS=linux GOARCH=amd64 GOAMD64=v1 CGO_ENABLED=0 "$$@"; \
}; \
offline go telemetry off
endef

.DEFAULT_GOAL := build
PREFIX ?= $(HOME)/.local
.PHONY: build install web check perf adoption
build: web
	@$(offline); \
	offline go build -mod=readonly ./cmd/tuktuk

install: build
	install -Dm755 tuktuk "$(DESTDIR)$(PREFIX)/bin/tuktuk"

web:
	@$(offline); \
	modules=$$(offline go list -mod=readonly -m all); \
	printf 'Go modules:\n%s\n' "$$modules"; \
	[ "$$modules" = tuktuk ] || { echo 'Unexpected Go modules in the build graph.' >&2; exit 1; }; \
	offline go run -mod=readonly ./release/qualify web

check: web
	@$(offline); \
	offline go test -mod=readonly ./...; \
	offline CGO_ENABLED=1 go test -mod=readonly -race ./...; \
	offline go build -mod=readonly -trimpath -buildvcs=false -ldflags=-buildid= \
		-o "$$work/tuktuk" ./cmd/tuktuk; \
	offline go run -mod=readonly ./release/qualify artifact "$$work/tuktuk"

perf:
	@./release/bench/render.sh

adoption:
	@$(offline); \
	gh api 'repos/CraftsMan-Labs/tuktuk/traffic/clones' \
		--jq '"GitHub clones (last 14 days): \(.count) total, \(.uniques) unique"'; \
	gh api --paginate --slurp 'repos/CraftsMan-Labs/tuktuk/issues?state=all&per_page=100' > "$$work/issues.json"; \
	offline go run -mod=readonly ./release/adoption count < "$$work/issues.json"
