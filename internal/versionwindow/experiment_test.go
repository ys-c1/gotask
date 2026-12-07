package versionwindow

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestRunLabDefaultProducesAnswerAndArtifacts 端到端跑默认实验台到临时目录，
// 校验全部不变量通过、关键数字与答案落进 stats.json/REPORT.md/数据文件。
func TestRunLabDefaultProducesAnswerAndArtifacts(t *testing.T) {
	dir := t.TempDir()
	rep, results, err := RunLab(LabOptions{OutDir: dir})
	if err != nil {
		t.Fatalf("RunLab: %v", err)
	}
	if !rep.AllOK() {
		for _, c := range rep.Checks {
			if !c.OK {
				t.Errorf("不变量失败 %s: %s", c.Name, c.Detail)
			}
		}
		t.Fatal("存在未通过不变量")
	}
	if len(results) != 1000 {
		t.Fatalf("逐条结果应为 1000 行，实为 %d", len(results))
	}
	if rep.AnchorRate != 0.16 || len(rep.Anchor) != 160 {
		t.Fatalf("锚点数字不对：%d %.4f", len(rep.Anchor), rep.AnchorRate)
	}
	if rep.SafeWindow.Span != 0 || rep.SafeWindow.Lo != 3 || rep.SafeWindow.Hi != 3 {
		t.Fatalf("安全窗口答案不对：%+v", rep.SafeWindow)
	}
	if rep.Endpoint.Delta.ParallelismDiff != 1 || rep.Endpoint.Delta.MisalignedDiff != 160 {
		t.Fatalf("端点差值不对：%+v", rep.Endpoint.Delta)
	}
	if rep.Rollback.RollbackEvents != 2 || rep.Rollback.CurrentSnapshotRecords != 1000 ||
		rep.Rollback.PartialSnapshotVisible || !rep.Rollback.AtomicWriteFailureKeeps ||
		rep.Rollback.TempFilesLeft != 0 {
		t.Fatalf("回滚报告不对：%+v", rep.Rollback)
	}

	// 产物文件齐全。
	for _, name := range []string{"REPORT.md", "stats.json", "results.jsonl",
		filepath.Join("data", CorpusFileName)} {
		p := filepath.Join(dir, name)
		if _, err := os.Stat(p); err != nil {
			t.Fatalf("产物缺失 %s: %v", name, err)
		}
	}
	// 数据文件确实是头 v3 的 GTDW。
	raw, err := os.ReadFile(filepath.Join(dir, "data", CorpusFileName))
	if err != nil {
		t.Fatal(err)
	}
	h, err := ReadHeader(raw)
	if err != nil {
		t.Fatal(err)
	}
	if h.SchemaVersion != 3 {
		t.Fatalf("落盘数据文件头版本=%d", h.SchemaVersion)
	}
	// stats.json 可解析且含关键答案。
	statsBytes, err := os.ReadFile(filepath.Join(dir, "stats.json"))
	if err != nil {
		t.Fatal(err)
	}
	var stats LabReport
	if err := json.Unmarshal(statsBytes, &stats); err != nil {
		t.Fatalf("stats.json 不是合法 JSON: %v", err)
	}
	if stats.AnchorRate != 0.16 || stats.SafeWindow.Span != 0 {
		t.Fatal("stats.json 关键字段不对")
	}
	// REPORT.md 必须包含题目要求的全部可核对字符串。
	md, err := os.ReadFile(filepath.Join(dir, "REPORT.md"))
	if err != nil {
		t.Fatal(err)
	}
	text := string(md)
	for _, want := range []string{
		"16.0%", "160", "跨度", "并行度", "错位条数",
		"[v3, v3]", "ΔP=+1", "ΔM=+160",
		"按数据文件头", "任务声明", "回滚", "半新半旧",
		"go run ./cmd/versionlab",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("REPORT.md 缺少关键内容 %q", want)
		}
	}
	// results.jsonl 行数与错位标记数。
	lines := strings.Split(strings.TrimSpace(string(mustRead(t, filepath.Join(dir, "results.jsonl")))), "\n")
	if len(lines) != 1000 {
		t.Fatalf("results.jsonl 应有 1000 行，实为 %d", len(lines))
	}
	mis := 0
	for _, ln := range lines {
		var rr RecordResult
		if err := json.Unmarshal([]byte(ln), &rr); err != nil {
			t.Fatalf("results.jsonl 行非法: %v", err)
		}
		if rr.Misaligned {
			mis++
		}
	}
	if mis != 160 {
		t.Fatalf("results.jsonl 错位标记应为 160，实为 %d", mis)
	}
}

// TestRunLabCustomCalibrationConsistent 自定义 N=100/16 每百时实验仍自洽：
// 错位 16 条、端点差值随语料、全部不变量通过。
func TestRunLabCustomCalibrationConsistent(t *testing.T) {
	dir := t.TempDir()
	rep, _, err := RunLab(LabOptions{N: 100, ConflictPerHundred: 16, OutDir: dir})
	if err != nil {
		t.Fatal(err)
	}
	if !rep.AllOK() {
		for _, c := range rep.Checks {
			if !c.OK {
				t.Errorf("不变量失败 %s: %s", c.Name, c.Detail)
			}
		}
	}
	if len(rep.Anchor) != 16 || rep.AnchorRate != 0.16 {
		t.Fatalf("N=100 应错位 16， got %d %.4f", len(rep.Anchor), rep.AnchorRate)
	}
	if rep.Endpoint.Wide.MisalignedRecords != 16 || rep.Endpoint.Delta.MisalignedDiff != 16 {
		t.Fatalf("端点应随语料为 16：%+v", rep.Endpoint.Delta)
	}
}

// TestCLIRunWritesArtifactsAndReturnsZero 命令行入口跑到临时目录并返回 0。
func TestCLIRunWritesArtifactsAndReturnsZero(t *testing.T) {
	dir := t.TempDir()
	code := CLI([]string{"-outdir", dir})
	if code != 0 {
		t.Fatalf("CLI 退出码=%d", code)
	}
	if _, err := os.Stat(filepath.Join(dir, "REPORT.md")); err != nil {
		t.Fatalf("CLI 未写出 REPORT.md: %v", err)
	}
}

func mustRead(t *testing.T, p string) []byte {
	t.Helper()
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	return b
}
