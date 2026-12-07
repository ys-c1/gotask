GO ?= go

.PHONY: all test approval-report

all: test

test:
	$(GO) vet ./...
	$(GO) test ./...

approval-report:
	$(GO) run ./cmd/approvalreport -out artifacts
