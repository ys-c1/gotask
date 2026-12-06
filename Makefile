GO ?= go

.PHONY: all test sim

all: test

test:
	$(GO) vet ./...
	$(GO) test ./...

sim:
	$(GO) run ./cmd/wakesim --out artifacts/wake-sim-results.json
