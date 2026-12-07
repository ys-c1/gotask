package zombie

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// findRun 按 Key 取核对结果。
func findRun(t *testing.T, rep AuditReport, key string) Confusion {
	t.Helper()
	for _, c := range rep.Runs {
		if c.Key == key {
			return c
		}
	}
	t.Fatalf("缺少核对配置 %s", key)
	return Confusion{}
}

// TestAuditCounts 锁定“100 条语料、13 个僵尸（13%）”下两版的误杀/漏判条数。
func TestAuditCounts(t *testing.T) {
	rep := RunAudit()
	if rep.Total != 100 || CorpusTotal != 100 {
		t.Fatalf("语料总数应为 100，实为 %d（常量 %d）", rep.Total, CorpusTotal)
	}
	if rep.Zombies != 13 || CorpusZombies != 13 {
		t.Fatalf("僵尸数应为 13，实为 %d（常量 %d）", rep.Zombies, CorpusZombies)
	}
	if got := rep.ZombieRatio; got != 0.13 {
		t.Fatalf("僵尸占比应为 0.13，实为 %v", got)
	}

	singleRaw := findRun(t, rep, "single-raw")
	dualRaw := findRun(t, rep, "dual-raw")
	singleConf := findRun(t, rep, "single-confirmed")
	dualConf := findRun(t, rep, "dual-confirmed")

	// 单心跳·原始一判：能抓 4 个失联僵尸，漏掉 9 个“心跳照发”的假死；
	// 同时把 5 个心跳短暂中断但进度正常的健康任务误杀。
	if singleRaw.TP != 4 || singleRaw.FP != 5 || singleRaw.FN != 9 || singleRaw.TN != 82 {
		t.Fatalf("single-raw 混淆矩阵不对: %+v", singleRaw)
	}
	if strings.Join(singleRaw.FalseKilled, ",") !=
		"task-0083,task-0084,task-0085,task-0086,task-0087" {
		t.Fatalf("single-raw 误杀明细不对: %v", singleRaw.FalseKilled)
	}
	if strings.Join(singleRaw.Missed, ",") !=
		"task-0088,task-0089,task-0090,task-0091,task-0092,task-0093,task-0094,task-0095,task-0096" {
		t.Fatalf("single-raw 漏判明细应为 9 个假死任务: %v", singleRaw.Missed)
	}

	// 双信号·原始一判：13 个僵尸全抓到（FN=0），但一判即杀带来同样 5 条误杀。
	if dualRaw.TP != 13 || dualRaw.FP != 5 || dualRaw.FN != 0 || dualRaw.TN != 82 {
		t.Fatalf("dual-raw 混淆矩阵不对: %+v", dualRaw)
	}

	// 单心跳 + 2 轮确认（公平对照）：抖动误杀被确认机制消除（FP=0），
	// 但信号缺口仍在，9 个假死照旧漏判。
	if singleConf.TP != 4 || singleConf.FP != 0 || singleConf.FN != 9 || singleConf.TN != 87 {
		t.Fatalf("single-confirmed 混淆矩阵不对: %+v", singleConf)
	}

	// 落地配置：双信号 + 连续确认。误杀 0、漏判 0。
	if dualConf.TP != 13 || dualConf.FP != 0 || dualConf.FN != 0 || dualConf.TN != 87 {
		t.Fatalf("dual-confirmed 混淆矩阵不对: %+v", dualConf)
	}
	if len(dualConf.Convicted) != 13 {
		t.Fatalf("双信号确认版应判定 13 个僵尸，实为 %d", len(dualConf.Convicted))
	}

	// 画像条数合计与标签一致。
	var profTotal, profZombie int
	for _, st := range rep.ProfileStats {
		profTotal += st.Profile.Count
		if st.Profile.Zombie {
			profZombie += st.Profile.Count
		}
	}
	if profTotal != 100 || profZombie != 13 {
		t.Fatalf("画像合计不对: total=%d zombie=%d", profTotal, profZombie)
	}
}

// TestDetectDualVsSingleFrozenBeat 复现现场故障：心跳新鲜、进度停滞时，
// 双信号判僵尸，单心跳判存活。
func TestDetectDualVsSingleFrozenBeat(t *testing.T) {
	p := DefaultPolicy()
	now := 1000
	frozen := &Task{
		ID: "fz", State: StateRunning, Attempt: 1,
		LastHeartbeatAt: now - 5,   // 心跳 5s 前刚到，新鲜
		LastProgressAt:  now - 200, // 进度 200s 没动
		BadStreak:       p.ConfirmRounds,
	}
	vd := Detect(ModeDualSignal, frozen, now, p)
	if vd.Kind != VerdictZombie || !containsReason(vd.Reasons, ReasonProgressStall) {
		t.Fatalf("双信号应判 progress_stalled 僵尸，实为 %+v", vd)
	}
	vs := Detect(ModeSingleHeartbeat, frozen, now, p)
	if vs.Kind != VerdictAlive {
		t.Fatalf("单心跳在心跳新鲜时应判 alive（这正是漏判根因），实为 %s %v", vs.Kind, vs.Reasons)
	}
	if ProvablyAlive(frozen, now, p) {
		// 双信号下进度不新鲜，ProvablyAlive 必须为 false。
		t.Fatal("进度停滞时 ProvablyAlive 应为 false")
	}

	// 心跳与进度都新鲜才是可证明存活。
	healthy := &Task{ID: "ok", State: StateRunning, LastHeartbeatAt: now - 3, LastProgressAt: now - 10}
	if !ProvablyAlive(healthy, now, p) {
		t.Fatal("双信号新鲜时应可证明存活")
	}

	// 非 running 不参与判定。
	queued := &Task{ID: "q", State: StateQueued, LastHeartbeatAt: 0, LastProgressAt: 0}
	if Detect(ModeDualSignal, queued, now, p).Kind != VerdictIdle {
		t.Fatal("queued 任务应判 idle")
	}
}

func containsReason(xs []string, want string) bool {
	for _, x := range xs {
		if x == want {
			return true
		}
	}
	return false
}

// TestScanDualAutoReassignsAndRescues 端到端：假死轨迹经两轮确认后
// 同轮自动重派，新代次恢复进度并成功完成。
func TestScanDualAutoReassignsAndRescues(t *testing.T) {
	p := DefaultPolicy()
	r, err := NewRegistry(NewMemStore(), p, ModeDualSignal, nil)
	if err != nil {
		t.Fatal(err)
	}
	id := "rescue"
	if _, err := r.Enqueue(id, 0); err != nil {
		t.Fatal(err)
	}
	if _, err := r.Dispatch(id, "worker-A", 0); err != nil {
		t.Fatal(err)
	}
	for now := 10; now <= 100; now += p.ScanEvery {
		if err := r.Heartbeat(id, now); err != nil {
			t.Fatal(err)
		}
	}
	if err := r.ReportProgress(id, 20, 1); err != nil {
		t.Fatal(err)
	}

	// t=100：进度年龄 80，窗口内 -> alive。
	vs, _, err := r.Scan(100)
	if err != nil || vs[0].Kind != VerdictAlive {
		t.Fatalf("t=100 应 alive: %+v err=%v", vs, err)
	}
	// t=110：进度年龄 90，规则为严格大于 90 -> 仍 alive。
	vs, _, err = r.Scan(110)
	if err != nil || vs[0].Kind != VerdictAlive {
		t.Fatalf("t=110 应 alive（临界值不算停滞）: %+v", vs[0])
	}
	// t=120：进度年龄 100 -> 首轮 suspect。
	vs, _, err = r.Scan(120)
	if err != nil || vs[0].Kind != VerdictSuspect || vs[0].Signals.BadStreak != 1 {
		t.Fatalf("t=120 应 suspect streak=1: %+v err=%v", vs, err)
	}
	// t=130：第二轮确认 -> zombie 并自动重派。
	vs, st, err := r.Scan(130)
	if err != nil {
		t.Fatal(err)
	}
	if vs[0].Kind != VerdictZombie || !vs[0].Confirmed {
		t.Fatalf("t=130 应确认 zombie: %+v", vs[0])
	}
	if st.Zombie != 1 || st.Reassigned != 1 || st.Dead != 0 {
		t.Fatalf("本轮处置计数不对: %+v", st)
	}
	tk, ok := r.Get(id)
	if !ok {
		t.Fatal("任务丢失")
	}
	if tk.State != StateRunning || tk.Attempt != 2 || tk.Reassigns != 1 {
		t.Fatalf("应已自动重派到第 2 代次: %+v", tk)
	}
	if tk.Worker != "retry-worker-rescue-2" {
		t.Fatalf("新 worker 标识不对: %s", tk.Worker)
	}
	if tk.LastProgressAt != 130 || tk.LastHeartbeatAt != 130 || tk.BadStreak != 0 || tk.ProgressSeq != 0 {
		t.Fatalf("重派应重置信号时间与序号: %+v", tk)
	}

	// 新 worker 推进并完成。
	if err := r.ReportProgress(id, 140, 1); err != nil {
		t.Fatal(err)
	}
	if err := r.Complete(id, 150); err != nil {
		t.Fatal(err)
	}
	done, _ := r.Get(id)
	if done.State != StateSucceeded {
		t.Fatalf("重派后应能完成，状态=%s", done.State)
	}
}

// TestSingleModeNeverReassignsFrozenBeater 回归测试：同一假死轨迹在
// 单心跳版下跑到 t=200 仍不重派——即线上“任务永远不重派”的缺陷。
func TestSingleModeNeverReassignsFrozenBeater(t *testing.T) {
	p := DefaultPolicy()
	r, err := NewRegistry(NewMemStore(), p, ModeSingleHeartbeat, nil)
	if err != nil {
		t.Fatal(err)
	}
	id := "stuck"
	_, _ = r.Enqueue(id, 0)
	_, _ = r.Dispatch(id, "worker-A", 0)
	if err := r.ReportProgress(id, 20, 1); err != nil {
		t.Fatal(err)
	}
	// 假死进程的心跳一直按节拍到达（这里每个扫描时刻都补一跳）。
	for now := 10; now <= 200; now += p.ScanEvery {
		if err := r.Heartbeat(id, now); err != nil {
			t.Fatal(err)
		}
		vs, st, err := r.Scan(now)
		if err != nil {
			t.Fatal(err)
		}
		for _, v := range vs {
			if v.Kind == VerdictZombie || v.Kind == VerdictSuspect {
				t.Fatalf("单心跳版在心跳新鲜时不应判定 %s @t=%d: %+v", v.Kind, now, v)
			}
		}
		if st.Reassigned != 0 || st.Zombie != 0 {
			t.Fatalf("单心跳版不应有重派 @t=%d: %+v", now, st)
		}
	}
	tk, _ := r.Get(id)
	if tk.State != StateRunning || tk.Attempt != 1 || tk.Reassigns != 0 {
		t.Fatalf("假死任务应仍停在第一代 running 且零重派: %+v", tk)
	}
}

// TestReassignCapGoesDead 重派上限耗尽后转 dead，不再无限重派。
func TestReassignCapGoesDead(t *testing.T) {
	p := DefaultPolicy()
	p.MaxReassign = 1
	r, err := NewRegistry(NewMemStore(), p, ModeDualSignal, nil)
	if err != nil {
		t.Fatal(err)
	}
	id := "cap"
	_, _ = r.Enqueue(id, 0)
	_, _ = r.Dispatch(id, "w1", 0)
	for now := 10; now <= 100; now += 10 {
		_ = r.Heartbeat(id, now)
	}
	_ = r.ReportProgress(id, 20, 1)

	// 两轮确认：t=120 首轮 suspect，t=130 确认 -> 重派 1 次（上限=1），
	// 新代次信号重置在 t=130。
	if vs, _, err := r.Scan(120); err != nil || vs[0].Kind != VerdictSuspect {
		t.Fatalf("t=120 应首轮 suspect: %+v err=%v", vs, err)
	}
	if _, st, err := r.Scan(130); err != nil || st.Reassigned != 1 {
		t.Fatalf("首次僵尸应重派: st=%+v err=%v", st, err)
	}
	// 第二代次再次假死：保持心跳新鲜，进度停在重派时刻 130。
	_ = r.Heartbeat(id, 220)
	if _, _, err := r.Scan(220); err != nil { // pg age=90 临界，alive
		t.Fatal(err)
	}
	_ = r.Heartbeat(id, 230)
	if vs, _, err := r.Scan(230); err != nil || vs[0].Kind != VerdictSuspect {
		t.Fatalf("t=230 应 suspect: %+v err=%v", vs, err)
	}
	_ = r.Heartbeat(id, 240)
	vs, st, err := r.Scan(240)
	if err != nil {
		t.Fatal(err)
	}
	if vs[0].Kind != VerdictZombie {
		t.Fatalf("t=240 应再次确认僵尸: %+v", vs[0])
	}
	if st.Dead != 1 || st.Reassigned != 0 {
		t.Fatalf("上限耗尽应转 dead: %+v", st)
	}
	tk, _ := r.Get(id)
	if tk.State != StateDead || tk.Reassigns != 1 || tk.Attempt != 2 {
		t.Fatalf("应转 dead 且停在第 2 代次: %+v", tk)
	}
	if _, err := r.Reassign(id, 250, []string{ReasonProgressStall}); err == nil {
		t.Fatal("dead 任务不应再接受重派")
	}
}

// TestFileStoreRestartKeepsProgressAndStreak 验证“只在内存里记不够”：
// 落盘后重建存储，最近进度时间、心跳时间、确认轮数都能回查，重启后继续判定。
func TestFileStoreRestartKeepsProgressAndStreak(t *testing.T) {
	dir := t.TempDir()
	store1, err := NewFileStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	j1, err := NewJournal(dir)
	if err != nil {
		t.Fatal(err)
	}
	r1, err := NewRegistry(store1, DefaultPolicy(), ModeDualSignal, j1)
	if err != nil {
		t.Fatal(err)
	}
	const id = "persist-job"
	if _, err := r1.Enqueue(id, 0); err != nil {
		t.Fatal(err)
	}
	if _, err := r1.Dispatch(id, "w1", 100); err != nil {
		t.Fatal(err)
	}
	if err := r1.Heartbeat(id, 120); err != nil {
		t.Fatal(err)
	}
	if err := r1.ReportProgress(id, 180, 3); err != nil {
		t.Fatal(err)
	}

	// tasks.json 中确实持久化了最后进度时间。
	raw, err := os.ReadFile(filepath.Join(dir, "tasks.json"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), `"last_progress_at": 180`) {
		t.Fatalf("tasks.json 未持久化 last_progress_at: %s", raw)
	}
	// 审计日志可独立回放最近进度。
	if at, seq, ok := j1.LastProgress(id); !ok || at != 180 || seq != 3 {
		t.Fatalf("Journal 回放最近进度错误: at=%d seq=%d ok=%v", at, seq, ok)
	}

	// 第一轮扫描命中但未确认，streak=1 也落盘。
	vs, _, err := r1.Scan(1000)
	if err != nil {
		t.Fatal(err)
	}
	if vs[0].Kind != VerdictSuspect {
		t.Fatalf("重启前首轮应 suspect: %+v", vs[0])
	}
	tk, _ := r1.Get(id)
	if tk.BadStreak != 1 {
		t.Fatalf("streak 应推进到 1，实为 %d", tk.BadStreak)
	}

	// —— 模拟调度器/进程重启：用同一目录重建所有持久化组件 ——
	store2, err := NewFileStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	j2, err := NewJournal(dir)
	if err != nil {
		t.Fatal(err)
	}
	r2, err := NewRegistry(store2, DefaultPolicy(), ModeDualSignal, j2)
	if err != nil {
		t.Fatal(err)
	}
	if at, ok := r2.LastProgressAt(id); !ok || at != 180 {
		t.Fatalf("重启后应回查持久化的 LastProgressAt=180，实为 %d ok=%v", at, ok)
	}
	tk2, ok := r2.Get(id)
	if !ok {
		t.Fatal("重启后任务记录丢失")
	}
	if tk2.LastHeartbeatAt != 120 || tk2.ProgressSeq != 3 || tk2.BadStreak != 1 || tk2.State != StateRunning {
		t.Fatalf("重启后信号/确认计数未恢复: %+v", tk2)
	}

	// 重启后第一轮扫描即接上确认进度 -> zombie -> 自动重派。
	vs2, st2, err := r2.Scan(1010)
	if err != nil {
		t.Fatal(err)
	}
	if vs2[0].Kind != VerdictZombie {
		t.Fatalf("重启后应凭持久化 streak 直接确认僵尸: %+v", vs2[0])
	}
	if st2.Reassigned != 1 {
		t.Fatalf("重启后应自动重派 1 次: %+v", st2)
	}
	tk3, _ := r2.Get(id)
	if tk3.Attempt != 2 || tk3.Reassigns != 1 || tk3.LastProgressAt != 1010 {
		t.Fatalf("重派后记录不对: %+v", tk3)
	}
	if n := j2.ReassignCount(id); n != 1 {
		t.Fatalf("审计日志应记录 1 次重派，实为 %d", n)
	}
}

// TestJournalReplayEmpty 空日志回放安全。
func TestJournalReplayEmpty(t *testing.T) {
	j, err := NewJournal(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if evs, err := j.Read(); err != nil || len(evs) != 0 {
		t.Fatalf("空日志应返回空切片: %d %v", len(evs), err)
	}
	if _, _, ok := j.LastProgress("nope"); ok {
		t.Fatal("无进度事件时应 ok=false")
	}
}

// TestPolicyValidate 阈值校验。
func TestPolicyValidate(t *testing.T) {
	if (Policy{}).Validate() == nil {
		t.Fatal("零值 Policy 应校验失败")
	}
	p := DefaultPolicy()
	if p.Validate() != nil {
		t.Fatalf("默认策略应合法: %v", p.Validate())
	}
	bad := DefaultPolicy()
	bad.ProgressTimeout = -1
	if bad.Validate() == nil {
		t.Fatal("负超时应失败")
	}
	bad2 := DefaultPolicy()
	bad2.MaxReassign = -1
	if bad2.Validate() == nil {
		t.Fatal("负重派上限应失败")
	}
}

// TestAuditMarkdownAndTranscript 报告与演示文本包含关键结论。
func TestAuditMarkdownAndTranscript(t *testing.T) {
	md := RunAudit().Markdown()
	for _, want := range []string{
		"僵尸判定的信号集合",
		"`heartbeat`",
		"`progress`",
		"**误杀 0 条、漏判 0 条**",
		"13.0%",
		"task-0088",
		"events.jsonl",
		"go run ./cmd/gotask zombie",
	} {
		if !strings.Contains(md, want) {
			t.Errorf("报告缺少内容 %q", want)
		}
	}
	tr := RescueTranscript()
	if !strings.Contains(tr, "verdict=zombie") || !strings.Contains(tr, "自动重派") {
		t.Fatalf("演示文本应包含双信号自动重派记录:\n%s", tr)
	}
	if !strings.Contains(tr, "单心跳版") || !strings.Contains(tr, "永不重派") {
		t.Fatalf("演示文本应包含单心跳对照结论:\n%s", tr)
	}
}
