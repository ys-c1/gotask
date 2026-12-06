GO ?= go

.PHONY: all test report

all: test

test:
	$(GO) vet ./...
	$(GO) test ./...

# 生成指标口径拆分核对产物：文本报表 + JSON 统计 + 补偿差异明细 CSV。
# 命令的进度提示走 stderr，stdout 重定向得到纯文本报表。
REPORT_TXT := artifacts/caliber_report.txt
REPORT_JSON := artifacts/caliber_stats.json
REPORT_CSV := artifacts/caliber_diff_records.csv

report:
	@mkdir -p artifacts
	$(GO) run ./cmd/caliberstat -out $(REPORT_JSON) -diff-csv $(REPORT_CSV) > $(REPORT_TXT)
	@echo "written: $(REPORT_TXT) $(REPORT_JSON) $(REPORT_CSV)"
