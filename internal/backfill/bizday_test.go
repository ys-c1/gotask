package backfill

import (
	"testing"
	"time"

	"gotask/internal/bizday"
)

func testCenter(t *testing.T, jsonCfg string) *bizday.Center {
	t.Helper()
	cfg, err := bizday.ParseConfig([]byte(jsonCfg))
	if err != nil {
		t.Fatal(err)
	}
	c, err := bizday.NewCenter(cfg)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

const queueTestConfig = `{
  "version": 3,
  "updated_at": "2026-12-08T00:00:00Z",
  "default": { "tenant": "default", "timezone": "Asia/Shanghai", "cutoff": "06:00" },
  "tenants": {
    "cn-cloud":  { "tenant": "cn-cloud",  "timezone": "Asia/Shanghai",  "cutoff": "06:00" },
    "us-store":  { "tenant": "us-store",  "timezone": "America/New_York", "cutoff": "07:00" }
  }
}`

// TestTagRoundBusinessDay 复现事故场景：跨日补跑轮次必须打到昨天的业务日。
func TestTagRoundBusinessDay(t *testing.T) {
	c := testCenter(t, queueTestConfig)
	// cn-cloud 2026-11-27T17:00Z = 本地 11-28 01:00，自然日 11-28、业务日 11-27。
	r := Round{Tenant: "cn-cloud", At: mustParse("2026-11-27T17:00:00Z"), Period: time.Hour}
	task, err := Tag(r, c.Current())
	if err != nil {
		t.Fatal(err)
	}
	if task.BusinessDay != "2026-11-27" {
		t.Fatalf("业务日标签应为 2026-11-27（昨天），实得 %s", task.BusinessDay)
	}
	if task.NaturalDay != "2026-11-28" {
		t.Fatalf("自然日应为 2026-11-28，实得 %s", task.NaturalDay)
	}
	if task.Cutoff != "06:00" || task.ConfigVersion != 3 {
		t.Fatalf("标签应记录口径来源 cutoff=%s version=%d", task.Cutoff, task.ConfigVersion)
	}
	if task.ID == "" {
		t.Fatal("空 ID 应自动生成")
	}
}

// TestDayQueueBatchesByBusinessDay 队列按 (租户,业务日) 分批，昨天的任务不进今天的批。
func TestDayQueueBatchesByBusinessDay(t *testing.T) {
	q := NewDayQueue(testCenter(t, queueTestConfig))
	rounds := []Round{
		// cn：17:00Z(本地次日01:00) 与 21:00Z(本地次日05:00) 都归业务日 11-27。
		{Tenant: "cn-cloud", At: mustParse("2026-11-27T17:00:00Z"), Period: time.Hour},
		{Tenant: "cn-cloud", At: mustParse("2026-11-27T21:00:00Z"), Period: time.Hour},
		// cn：22:00Z 恰好本地 06:00 cutoff -> 业务日 11-28。
		{Tenant: "cn-cloud", At: mustParse("2026-11-27T22:00:00Z"), Period: time.Hour},
		// 美区同一 UTC 时刻归属另算：2026-11-27T12:00Z = NY 07:00 恰好 cutoff -> 业务日 11-27。
		{Tenant: "us-store", At: mustParse("2026-11-27T12:00:00Z"), Period: 24 * time.Hour},
	}
	for _, r := range rounds {
		if _, err := q.Enqueue(r); err != nil {
			t.Fatal(err)
		}
	}
	if q.Len() != 4 {
		t.Fatalf("队列应有 4 个任务，实得 %d", q.Len())
	}
	pending := q.Pending()
	if len(pending) != 3 {
		t.Fatalf("应分成 3 个 (租户,业务日) 批次，实得 %d: %+v", len(pending), pending)
	}
	// 排序：cn-cloud/2026-11-27 在前（起点 11-26T22:00Z），
	// 然后 cn-cloud/2026-11-28（起点 11-27T22:00Z），最后 us-store/2026-11-27（起点 11-27T12:00Z）。
	if pending[0].Tenant != "cn-cloud" || pending[0].BusinessDay != "2026-11-27" || pending[0].Len() != 2 {
		t.Fatalf("第一批不对: %s/%s jobs=%d", pending[0].Tenant, pending[0].BusinessDay, pending[0].Len())
	}
	if pending[1].Tenant != "cn-cloud" || pending[1].BusinessDay != "2026-11-28" || pending[1].Len() != 1 {
		t.Fatalf("第二批不对: %s/%s jobs=%d", pending[1].Tenant, pending[1].BusinessDay, pending[1].Len())
	}
	if pending[2].Tenant != "us-store" || pending[2].BusinessDay != "2026-11-27" {
		t.Fatalf("第三批不对: %s/%s", pending[2].Tenant, pending[2].BusinessDay)
	}
	// 批内按轮次时刻升序。
	if pending[0].Tasks[0].RoundAt != mustParse("2026-11-27T17:00:00Z") ||
		pending[0].Tasks[1].RoundAt != mustParse("2026-11-27T21:00:00Z") {
		t.Fatal("批内任务应按轮次时刻排序")
	}
	// 批次窗口起点是 DST 安全的切分瞬间。
	if !pending[0].StartUTC.Equal(mustParse("2026-11-26T22:00:00Z")) {
		t.Fatalf("cn 业务日 11-27 起点应为 11-26T22:00Z，实得 %s", pending[0].StartUTC)
	}

	// Drain 昨天的批次：取走 2 条，今天的批次仍在队列。
	got := q.Drain("cn-cloud", "2026-11-27")
	if len(got) != 2 {
		t.Fatalf("Drain cn/11-27 应得 2 条，实得 %d", len(got))
	}
	if q.Len() != 2 {
		t.Fatalf("Drain 后队列应剩 2 条，实得 %d", q.Len())
	}
	if _, ok := q.Batch("cn-cloud", "2026-11-27"); ok {
		t.Fatal("已 Drain 的批次不应再存在")
	}
	// 重复 Drain 空批次返回 nil。
	if q.Drain("cn-cloud", "2026-11-27") != nil {
		t.Fatal("空批次 Drain 应返回 nil")
	}
	all := q.DrainAll()
	if len(all) != 2 || q.Len() != 0 {
		t.Fatalf("DrainAll 应取走 2 个批次且队列清空，实得 %d 批 len=%d", len(all), q.Len())
	}
}

// TestBatchByDayPureFunction 验证纯函数分批与缺标签补打。
func TestBatchByDayPureFunction(t *testing.T) {
	c := testCenter(t, queueTestConfig)
	rounds := []Round{
		{Tenant: "cn-cloud", At: mustParse("2026-11-27T17:00:00Z")},
		{Tenant: "cn-cloud", At: mustParse("2026-11-27T22:00:00Z")},
	}
	tasks, err := TagAll(rounds, c.Current())
	if err != nil {
		t.Fatal(err)
	}
	batches, err := BatchByDay(tasks, c.Current())
	if err != nil {
		t.Fatal(err)
	}
	if len(batches) != 2 {
		t.Fatalf("应分 2 批，实得 %d", len(batches))
	}
	// 给一个无标签任务，BatchByDay 应现场补打而不是报错。
	batches2, err := BatchByDay([]Task{{Tenant: "cn-cloud", RoundAt: mustParse("2026-11-27T17:00:00Z")}}, c.Current())
	if err != nil || len(batches2) != 1 || batches2[0].Tasks[0].BusinessDay != "2026-11-27" {
		t.Fatalf("缺标签任务应自动补打: %+v err=%v", batches2, err)
	}
}

// TestEnumerateMissedGrid 验证停机窗口轮次枚举与 schedule.Missed 计数一致。
func TestEnumerateMissedGrid(t *testing.T) {
	lastRun := mustParse("2026-11-27T16:00:00Z")
	to := mustParse("2026-12-05T16:00:00Z")
	rounds := EnumerateMissed("cn-cloud", lastRun, to, time.Hour)
	if len(rounds) != 192 {
		t.Fatalf("192 小时窗口应枚举 192 个整点轮次，实得 %d", len(rounds))
	}
	if rounds[0].At != mustParse("2026-11-27T17:00:00Z") {
		t.Fatalf("首轮应为 lastRun+1h=17:00，实得 %s", rounds[0].At)
	}
	if rounds[len(rounds)-1].At != to {
		t.Fatalf("末轮应等于 to=12-05T16:00，实得 %s", rounds[len(rounds)-1].At)
	}
	if got := EnumerateMissed("x", lastRun, lastRun, time.Hour); got != nil {
		t.Fatal("to 不晚于 lastRun 应返回 nil")
	}
	if got := EnumerateMissed("x", lastRun, to, 0); got != nil {
		t.Fatal("period<=0 应返回 nil")
	}
}

func mustParse(s string) time.Time {
	t, err := time.Parse(time.RFC3339, s)
	if err != nil {
		panic(err)
	}
	return t
}
