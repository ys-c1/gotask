GO ?= go

.PHONY: all test batch-demo bench

all: test

test:
	$(GO) vet ./...
	$(GO) test ./...

batch-demo:
	$(GO) run ./cmd/batchaudit

bench:
	$(GO) test ./internal/approval/ -bench=. -benchmem -run=^$$
