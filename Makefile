.PHONY: build
build:
	npm run build:web
	go build ./cmd/tuktuk
