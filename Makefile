SHELL := /bin/bash
export GOWORK := off
export GOTOOLCHAIN := local

GOLANGCI_LINT_VERSION := v2.15.0
GOLANGCI_LINT := $(shell go env GOPATH)/bin/golangci-lint$(if $(filter Windows_NT,$(OS)),.exe)

.PHONY: generate build test integration race fuzz bench vet lint-install lint fmt fmt-check release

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

lint-install:
	GOBIN="$$(dirname "$(GOLANGCI_LINT)")" go install github.com/golangci/golangci-lint/v2/cmd/golangci-lint@$(GOLANGCI_LINT_VERSION)

lint: lint-install
	"$(GOLANGCI_LINT)" run --timeout=10m ./...

fmt: lint-install
	"$(GOLANGCI_LINT)" fmt ./...

fmt-check: lint-install
	@set -euo pipefail; diff=$$("$(GOLANGCI_LINT)" fmt --diff ./...); \
	[[ -z "$$diff" ]] || { printf 'Files need golangci-lint fmt:\n%s\n' "$$diff" >&2; exit 1; }

release:
	bash scripts/release.sh "$(VERSION)"
