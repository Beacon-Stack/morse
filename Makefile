## Morse Makefile

MODULE  := github.com/beacon-stack/morse
BINARY  := morse
BIN_DIR := ./bin
CMD     := ./cmd/morse

VERSION    ?= $(shell git describe --tags --always --dirty 2>/dev/null || echo "dev")
BUILD_TIME := $(shell date -u +%Y-%m-%dT%H:%M:%SZ)
LDFLAGS    := -ldflags "\
  -X $(MODULE)/internal/version.Version=$(VERSION) \
  -X $(MODULE)/internal/version.BuildTime=$(BUILD_TIME)"

IMAGE ?= ghcr.io/beacon-stack/morse

.PHONY: build run dev web test test/race test/frontend lint typecheck check \
        generate clean docker help

## build: Compile the binary into ./bin/morse (run `make web` first to include the UI)
build:
	@mkdir -p $(BIN_DIR)
	go build $(LDFLAGS) -o $(BIN_DIR)/$(BINARY) $(CMD)

## run: Build and run the server
run: build
	$(BIN_DIR)/$(BINARY)

## dev: Run with hot reload via air (install: go install github.com/air-verse/air@latest)
dev:
	air

## web: Build the frontend into web/static (embedded into the binary)
web:
	cd web/ui && npm ci && npm run build

## test: Run all Go tests
test:
	go test ./...

## test/race: Run Go tests with the race detector (what CI runs)
test/race:
	go test -race ./...

## test/frontend: Run frontend tests
test/frontend:
	cd web/ui && npm test

## lint: Run golangci-lint
lint:
	golangci-lint run

## typecheck: Type-check the frontend
typecheck:
	cd web/ui && npm run typecheck

## check: Everything to run before a push
check: lint test typecheck test/frontend
	@echo "all checks passed"

## generate: Regenerate sqlc query code
generate:
	sqlc generate

## clean: Remove build artifacts
clean:
	rm -rf $(BIN_DIR) tmp coverage.out coverage.html

## docker: Build the Docker image locally
docker:
	docker build \
	  --build-arg VERSION=$(VERSION) \
	  --build-arg BUILD_TIME=$(BUILD_TIME) \
	  -t $(IMAGE):$(VERSION) \
	  -t $(IMAGE):latest \
	  -f docker/Dockerfile .

## help: Print this help message
help:
	@grep -E '^## ' Makefile | sed 's/## //'
