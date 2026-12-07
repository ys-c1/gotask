GO ?= go

.PHONY: all test audit bizday-demo

all: test

test:
	$(GO) vet ./...
	$(GO) test ./...

# 用 Go 侧 bizday 口径复算 artifacts 证据并与 result.json 对账
audit:
	$(GO) run ./cmd/bizaudit -root . -dump artifacts/results/mismatch.csv

# 业务日切/按日分批/配置热加载演示
bizday-demo:
	$(GO) run ./cmd/gotask bizday artifacts/config/bizday.v1.json
