package api

import (
	"testing"
	"time"

	"gotask/internal/bizday"
)

// TestBizDayQueueViaAPI 验证对外入口暴露的业务日打标 + 按日队列链路可用。
func TestBizDayQueueViaAPI(t *testing.T) {
	cfg, err := bizday.ParseConfig([]byte(`{
  "version": 1,
  "default": { "tenant": "default", "timezone": "Asia/Shanghai", "cutoff": "06:00" },
  "tenants": {
    "cn-cloud": { "tenant": "cn-cloud", "timezone": "Asia/Shanghai", "cutoff": "06:00" }
  }
}`))
	if err != nil {
		t.Fatal(err)
	}
	center, err := NewBizDayCenter(cfg)
	if err != nil {
		t.Fatal(err)
	}
	q := NewDayQueue(center)
	task, err := q.Enqueue(BackfillRound{
		Tenant: "cn-cloud",
		At:     time.Date(2026, 11, 27, 17, 0, 0, 0, time.UTC),
		Period: time.Hour,
	})
	if err != nil {
		t.Fatal(err)
	}
	if task.BusinessDay != "2026-11-27" || task.NaturalDay != "2026-11-28" {
		t.Fatalf("跨日补跑归属错误: biz=%s nat=%s", task.BusinessDay, task.NaturalDay)
	}
	pending := q.Pending()
	if len(pending) != 1 || pending[0].BusinessDay != "2026-11-27" || pending[0].Len() != 1 {
		t.Fatalf("应形成 cn-cloud/2026-11-27 单批次: %+v", pending)
	}
}
