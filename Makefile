GO ?= go

.PHONY: all test budgetcheck

all: test

test:
	$(GO) vet ./...
	$(GO) test ./...

# 端到端超时预算约束核对：打印总预算/各层配置表、40% 越界审计与约束内外差值。
budgetcheck:
	$(GO) run ./cmd/budgetcheck
