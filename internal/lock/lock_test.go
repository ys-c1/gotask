package lock

import (
	"errors"
	"strings"
	"testing"

	"gotask/internal/model"
)

// 无租期：持有者崩溃后锁永不释放，任务卡死。
func TestNoLeaseStuckAfterCrash(t *testing.T) {
	st := NewStore()
	tok, ok := st.Acquire("job", "exec-1", NoLease)
	if !ok {
		t.Fatal("首次获取应成功")
	}
	// exec-1 崩溃，没来得及释放
	st.Advance(100000)
	if _, ok := st.Acquire("job", "exec-2", NoLease); ok {
		t.Fatal("无租期锁崩溃后不应能被接手")
	}
	if st.Fenced("job", tok) {
		t.Fatal("无人接手时旧实例不应被 fencing")
	}
}

// 有租期：崩溃后等租期到期即可被接手，恢复耗时即租期。
func TestLeaseExpiresAndRecovers(t *testing.T) {
	st := NewStore()
	if _, ok := st.Acquire("job", "exec-1", 30); !ok {
		t.Fatal("首次获取应成功")
	}
	// exec-1 崩溃
	st.Advance(30)
	if _, ok := st.Acquire("job", "exec-2", 30); ok {
		t.Fatal("到期时刻锁仍持有，不应被接手")
	}
	st.Advance(31)
	tok2, ok := st.Acquire("job", "exec-2", 30)
	if !ok {
		t.Fatal("租期到期后应能被接手")
	}
	if tok2.Version != 2 {
		t.Fatalf("易主后版本号应加一，实为 %d", tok2.Version)
	}
}

// 任务比租期长时必须续期，否则被误抢。
func TestWorkLongerThanLeaseNeedsRenew(t *testing.T) {
	// 不续期：租期 10，活到 11 就被抢
	st := NewStore()
	st.Acquire("job", "exec-1", 10)
	st.Advance(11)
	if _, ok := st.Acquire("job", "exec-2", 10); !ok {
		t.Fatal("不续期时应被误抢")
	}
	// 按期续期：活到 15 仍持有
	st2 := NewStore()
	g, ok := st2.Guard("job", "exec-1", 10)
	if !ok {
		t.Fatal("首次获取应成功")
	}
	st2.Advance(5)
	if !g.Renew() {
		t.Fatal("续期应成功")
	}
	st2.Advance(10)
	if !g.Renew() {
		t.Fatal("到期时刻续期应成功")
	}
	st2.Advance(15)
	if _, ok := st2.Acquire("job", "exec-2", 10); ok {
		t.Fatal("续期保持期间不应被抢")
	}
	if err := g.Check(); err != nil {
		t.Fatalf("持有期间不应被 fencing：%v", err)
	}
}

// 抢占后旧实例复活：靠版本号识别并自行退出，迟到释放不伤新持锁人。
func TestFencingZombieExit(t *testing.T) {
	st := NewStore()
	old, ok := st.Guard("job", "exec-1", 10)
	if !ok {
		t.Fatal("首次获取应成功")
	}
	// exec-1 停顿（GC/分区）超过租期，exec-2 接手
	st.Advance(11)
	cur, ok := st.Guard("job", "exec-2", 10)
	if !ok {
		t.Fatal("租期到期后应能被接手")
	}
	// exec-1 复活：续期被拒，fencing 生效，自行退出
	if old.Renew() {
		t.Fatal("旧实例续期应被拒")
	}
	if err := old.Check(); !errors.Is(err, model.ErrFenced) {
		t.Fatalf("旧实例应收到 ErrFenced，实为 %v", err)
	}
	if old.Release() {
		t.Fatal("旧实例的迟到释放不应成功")
	}
	if err := cur.Check(); err != nil {
		t.Fatalf("新持锁人不应受影响：%v", err)
	}
	if !cur.Release() {
		t.Fatal("新持锁人释放应成功")
	}
}

// 租期可用区间与两端核对。
func TestBounds(t *testing.T) {
	min, max, err := Bounds(5, 10, 60)
	if err != nil {
		t.Fatal(err)
	}
	if min != 15 || max != 60 {
		t.Fatalf("区间应为 [15, 60]，实为 [%d, %d]", min, max)
	}
	if _, _, err := Bounds(5, 10, 14); err == nil {
		t.Fatal("下界超过可容忍恢复耗时应报错")
	}
	if _, _, err := Bounds(0, 10, 60); !errors.Is(err, model.ErrBadOption) {
		t.Fatalf("非法参数应报 ErrBadOption，实为 %v", err)
	}
	// 短端之下误抢，短端之上恢复耗时随租期线性变长
	if fp, _ := Check(min-1, 5, 10); !fp {
		t.Fatal("低于下界应判误抢")
	}
	fp, waitMin := Check(min, 5, 10)
	if fp || waitMin != 15 {
		t.Fatalf("下界处应不误抢、恢复耗时 15，实为 %v %d", fp, waitMin)
	}
	_, waitMax := Check(max, 5, 10)
	if waitMax != 60 {
		t.Fatalf("上界处恢复耗时应为 60，实为 %d", waitMax)
	}
	if waitMax-waitMin != 45 {
		t.Fatalf("两端恢复耗时差值应为 45，实为 %d", waitMax-waitMin)
	}
}

// 租期可被子类覆盖，长任务单独放宽。
func TestLeaseOverride(t *testing.T) {
	var p LeasePolicy = BasePolicy{Sec: 30}
	if p.Lease("report.daily") != 30 {
		t.Fatal("基类应统一返回默认租期")
	}
	p = LongPolicy{
		BasePolicy: BasePolicy{Sec: 30},
		LongSec:    300,
		IsLong:     func(task string) bool { return strings.HasPrefix(task, "report.") },
	}
	if got := p.Lease("report.daily"); got != 300 {
		t.Fatalf("长任务应放宽到 300，实为 %d", got)
	}
	if got := p.Lease("ping"); got != 30 {
		t.Fatalf("普通任务应走基类 30，实为 %d", got)
	}
}

// 两版逐条统计：无租期卡住占比约一成九，有租期零卡死。
func TestSimulateStuckRatio(t *testing.T) {
	cfg := Sim{Tasks: 1000, CrashP: 0.19, Work: 20, Lease: NoLease, RenewEvery: 5, Seed: 7}
	noLease := Simulate(cfg)
	if len(noLease.Rows) != 1000 {
		t.Fatalf("应逐条记录 1000 条，实为 %d", len(noLease.Rows))
	}
	if noLease.Done+noLease.Stuck != 1000 {
		t.Fatal("完成与卡死应覆盖全部任务")
	}
	ratio := noLease.StuckRatio()
	if ratio < 0.15 || ratio > 0.23 {
		t.Fatalf("无租期卡住占比应约一成九，实为 %.3f", ratio)
	}
	if noLease.Preempted != 0 {
		t.Fatal("无租期无人能接手，不应有抢占")
	}

	cfg.Lease = 15
	leased := Simulate(cfg)
	if leased.Stuck != 0 || leased.Done != 1000 {
		t.Fatalf("有租期应零卡死全部完成，实为卡 %d 完成 %d", leased.Stuck, leased.Done)
	}
	if leased.Crashed != noLease.Crashed {
		t.Fatal("同种子下两版崩溃次数应一致")
	}
	if leased.Preempted != leased.Crashed {
		t.Fatalf("每次崩溃的旧实例复活后都应被 fencing 拦下：%d/%d", leased.Preempted, leased.Crashed)
	}
	if leased.RecoverWait <= 0 || leased.RecoverWait > leased.Crashed*15 {
		t.Fatalf("单次恢复耗时应在 (0, 租期] 内，总耗时实为 %d", leased.RecoverWait)
	}
	// 逐条与汇总一致
	sum := 0
	for _, r := range leased.Rows {
		sum += r.RecoverWait
	}
	if sum != leased.RecoverWait {
		t.Fatalf("逐条合计 %d 与汇总 %d 不一致", sum, leased.RecoverWait)
	}
}

// 核对区间两端：同种子下，租期从 15 放宽到 60，恢复总耗时恰好多出 崩溃数×45。
func TestSimulateRecoverWaitAcrossBounds(t *testing.T) {
	base := Sim{Tasks: 1000, CrashP: 0.19, Work: 20, RenewEvery: 5, Seed: 7}
	base.Lease = 15
	short := Simulate(base)
	base.Lease = 60
	long := Simulate(base)
	if short.Crashed != long.Crashed {
		t.Fatal("同种子下崩溃次数应一致")
	}
	diff := long.RecoverWait - short.RecoverWait
	if want := short.Crashed * 45; diff != want {
		t.Fatalf("两端恢复耗时差值应为 %d，实为 %d", want, diff)
	}
}
