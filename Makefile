SHELL := /bin/bash
export GOWORK := off
export GOTOOLCHAIN := local

.PHONY: generate build test integration race fuzz bench vet fmt-check release

generate:
	bash scripts/generate.sh

build:
	go build ./cmd/broker ./cmd/brokerctl

test:
	go test -count=1 -timeout=10m ./...

integration:
	go test -count=1 -timeout=15m -tags=integration ./...

race:
	go test -race -count=1 -timeout=15m ./...

# Discover every compiled fuzz target instead of silently testing only one decoder.
fuzz:
	@set -euo pipefail; found=0; packages=$$(go list ./...); \
	for package in $$packages; do \
	  targets=$$(go test -run='^$$' -list='^Fuzz' "$$package" | awk '/^Fuzz[A-Za-z0-9_]+$$/ {print $$0}'); \
	  for target in $$targets; do \
	    found=1; go test -run='^$$' -fuzz="^$${target}$$" -fuzztime="$${FUZZ_TIME:-10s}" -parallel=2 "$$package"; \
	  done; \
	done; \
	[[ $$found == 1 ]] || { echo 'No fuzz targets discovered.' >&2; exit 1; }

bench:
	go test -run='^$$' -bench=. -benchmem ./...

vet:
	go vet ./...

fmt-check:
	@set -euo pipefail; files=$$(gofmt -l $$(find . -name '*.go' -not -path './.git/*' -not -path './dist/*')); \
	[[ -z "$$files" ]] || { printf 'Files need gofmt:\n%s\n' "$$files" >&2; exit 1; }

release:
	bash scripts/release.sh "$(VERSION)"
