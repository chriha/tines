VERSION ?= dev

build:
	go build -ldflags "-X main.version=$(VERSION)" -o bin/tines ./cmd/tines

test:
	go vet ./...
	go test ./...

install:
	go install -ldflags "-X main.version=$(VERSION)" ./cmd/tines

# Tag the next release from the Conventional Commits since the last tag (see README.md § Releasing).
release:
	@scripts/release.sh

.PHONY: build test install release
