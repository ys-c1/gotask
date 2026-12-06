GO ?= go

.PHONY: all test audit-report

all: test

test:
	$(GO) vet ./...
	$(GO) test ./...

audit-report:
	$(GO) run ./cmd/auditreport -out artifacts
