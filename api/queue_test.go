package api

import (
	"testing"
)

// 验证对外入口 api 包暴露的队列兼容能力可用，且与 internal/queue 行为一致。
func TestQueueCompatibilitySurface(t *testing.T) {
	if QueueVersionCurrent != 2 || QueueVersionLegacy != 1 {
		t.Fatalf("版本常量不对：legacy=%d current=%d", QueueVersionLegacy, QueueVersionCurrent)
	}
	if QueueHeaderVersionKey != "X-Gotask-Schema-Version" {
		t.Fatalf("头部版本键不对：%q", QueueHeaderVersionKey)
	}
	fieldSet := QueueCompatibilityFieldSet()
	if len(fieldSet) < 10 {
		t.Fatalf("兼容字段集合不应为空/过短：%d", len(fieldSet))
	}

	legacy := []byte(`{"header":{"message_id":"m1"},"body":{"id":"api-old","steps":[{"name":"fetch"}],"trace_id":"t-1","ext":{"k":"v"}}}`)
	task, info, err := DecodeQueueMessage(legacy)
	if err != nil {
		t.Fatalf("api 解码旧消息失败：%v", err)
	}
	if !info.Legacy || task.ID != "api-old" || task.Priority != QueueDefaultPriority {
		t.Fatalf("api 旧消息兼容解码错：%+v task=%+v", info, task)
	}
	if got := task.ExtraString("trace_id"); got != "t-1" {
		t.Fatalf("api 未知字段未保留：%q", got)
	}

	rep, err := RunQueueAudit(QueueAuditOptions{N: 100, Dir: t.TempDir()})
	if err != nil {
		t.Fatalf("api 查验入口失败：%v", err)
	}
	if rep.NaiveFail != 14 || rep.LegacyExecOK != 14 || rep.CompatFail != 0 {
		t.Fatalf("api 查验数字错：naive=%d legacyExec=%d compatFail=%d",
			rep.NaiveFail, rep.LegacyExecOK, rep.CompatFail)
	}
}
