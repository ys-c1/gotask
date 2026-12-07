GO ?= go

.PHONY: all test lab

all: test

test:
	$(GO) vet ./...
	$(GO) test ./...

lab:
	$(GO) run ./cmd/versionlab
