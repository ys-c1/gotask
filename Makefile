GO ?= go

.PHONY: all test audit

all: test

test:
	$(GO) vet ./...
	$(GO) test ./... -count=1

audit:
	$(GO) run ./cmd/gotask compat-audit
