package shard

import (
	"fmt"
	"sync"
	"testing"
)

func approx(a, b float64) bool {
	d := a - b
	if d < 0 {
		d = -d
	}
	return d < 1e-12
}

func TestKeyCanonicalAndValid(t *testing.T) {
	k := MustKey("B1", "v3", "p-0007")
	if got := k.String(); got != "gotask-shard:B1:v3:p-0007" {
		t.Fatalf("规范键编码不对：%q", got)
	}
	// 相同三元组 => 相同键；任意执行者视角都一样。
	if MustKey("B1", "v3", "p-0007").String() != k.String() {
		t.Fatal("纯函数键必须稳定")
	}
	// 批次/版本/坐标任一不同 => 键不同。
	cases := []Key{
		MustKey("B2", "v3", "p-0007"),
		MustKey("B1", "v4", "p-0007"),
		MustKey("B1", "v3", "p-0008"),
	}
	for i, c := range cases {
		if c.String() == k.String() {
			t.Fatalf("case %d 键不应相等", i)
		}
	}
	// 分隔符注入与空白必须被拒绝，杜绝拼接碰撞。
	bad := []Key{
		{Batch: "", Version: "v1", Partition: "p-1"},
		{Batch: "b:1", Version: "v1", Partition: "p-1"},
		{Batch: "b/1", Version: "v1", Partition: "p-1"},
		{Batch: "b 1", Version: "v1", Partition: "p-1"},
		{Batch: "b\n1", Version: "v1", Partition: "p-1"},
		{Batch: "b", Version: "", Partition: "p-1"},
		{Batch: "b", Version: "v1", Partition: ""},
	}
	for i, k := range bad {
		if k.Valid() {
			t.Fatalf("非法键 case %d 应校验失败：%+v", i, k)
		}
		if _, err := NewKey(k.Batch, k.Version, k.Partition); err == nil {
			t.Fatalf("NewKey case %d 应返回错误", i)
		}
	}
}

func TestPartitionOfDeterministicAndBalanced(t *testing.T) {
	// 同一业务键跨重启/跨进程永远同一坐标。
	a, err := PartitionOf("order-8848", 16)
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 10; i++ {
		b, _ := PartitionOf("order-8848", 16)
		if a != b {
			t.Fatal("分区投影不确定")
		}
	}
	if _, err := PartitionOf("x", 0); err == nil {
		t.Fatal("n<=0 应报错")
	}
	// 均匀性 sanity：2000 个业务键落 16 桶，最热桶占比不应超过 30%。
	buckets := make([]int, 16)
	for i := 0; i < 2000; i++ {
		p, _ := PartitionOf(fmt.Sprintf("biz-%06d", i), 16)
		if p < 0 || p >= 16 {
			t.Fatalf("坐标越界：%d", p)
		}
		buckets[p]++
	}
	for b, n := range buckets {
		if float64(n)/2000 > 0.30 {
			t.Fatalf("桶 %d 过热：%d (%.1f%%)", b, n, float64(n)/20)
		}
	}
	k, p, err := KeyForBiz("B", "v1", "order-8848", 16)
	if err != nil || p != a || k.Partition != PartitionID(a) {
		t.Fatalf("KeyForBiz 不一致：k=%+v p=%d err=%v", k, p, err)
	}
}

func TestStabilityConditionsComplete(t *testing.T) {
	ids := map[string]bool{}
	for _, c := range StabilityConditions {
		if c.ID == "" || c.Rule == "" || c.EnforcedBy == "" {
			t.Fatalf("条件条目不完整：%+v", c)
		}
		ids[c.ID] = true
	}
	for _, want := range []string{"C1", "C2", "C3", "C4", "C5", "C6", "C7", "C8", "C9"} {
		if !ids[want] {
			t.Fatalf("缺少稳定性条件 %s", want)
		}
	}
}

// TestReplayCanonicalThirtyPercent 复现题述统计：
// 同一事故（S=1000，D=300，重启后执行者编号换新代际）下，
// 旧的含执行者键方案重复处理占比恰为 30%；稳定键方案为 0。
func TestReplayCanonicalThirtyPercent(t *testing.T) {
	in := DefaultIncident()
	if in.Shards != 1000 || in.Done != 300 {
		t.Fatalf("标准场景参数被改动：%+v", in)
	}
	legacy, stable := ReplayBoth(in)

	if legacy.Duplicates != 300 {
		t.Fatalf("旧键重复分片应为 300，实为 %d", legacy.Duplicates)
	}
	if !approx(legacy.DupRateWave2, 0.30) {
		t.Fatalf("旧键第二轮重复占比应为 0.30，实为 %.4f", legacy.DupRateWave2)
	}
	if legacy.KeysChangedDone != 300 {
		t.Fatalf("已完成分片键漂移数应为 300，实为 %d", legacy.KeysChangedDone)
	}
	if legacy.CheckpointHits != 0 || legacy.Skipped != 0 {
		t.Fatalf("新代际编号下旧检查点应全部不可见：hits=%d skipped=%d", legacy.CheckpointHits, legacy.Skipped)
	}
	if legacy.OrphanCheckpoints != 300 {
		t.Fatalf("孤儿检查点应为 300，实为 %d", legacy.OrphanCheckpoints)
	}
	if legacy.Wave2ActualRuns != 1000 {
		t.Fatalf("旧键第二轮应全量执行 1000，实为 %d", legacy.Wave2ActualRuns)
	}

	if stable.Duplicates != 0 {
		t.Fatalf("稳定键不应有重复，实为 %d", stable.Duplicates)
	}
	if stable.Skipped != 300 || stable.CheckpointHits != 300 {
		t.Fatalf("稳定键应命中并跳过 300 个已完成分片：hits=%d skipped=%d", stable.CheckpointHits, stable.Skipped)
	}
	if stable.OrphanCheckpoints != 0 {
		t.Fatalf("稳定键不应有孤儿检查点，实为 %d", stable.OrphanCheckpoints)
	}
	if !approx(stable.DupRateWave2, 0) || !approx(stable.KeyChangeRateDone, 0) {
		t.Fatalf("稳定键比率应为 0：dup=%.4f change=%.4f", stable.DupRateWave2, stable.KeyChangeRateDone)
	}
	if stable.Wave2ActualRuns != 700 {
		t.Fatalf("稳定键第二轮应只执行 700，实为 %d", stable.Wave2ActualRuns)
	}
}

// TestReplaySweepAcrossProgress 扫描不同进度/规模：
// 旧键（新代际编号）重复率恒等于 D/S；稳定键恒为 0。
func TestReplaySweepAcrossProgress(t *testing.T) {
	for _, S := range []int{100, 1000} {
		for _, E := range []int{4, 8} {
			for _, D := range []int{0, 10, 30, 50, S / 2} {
				in := Incident{Batch: "B", Version: "v1", Shards: S, Executors: E, Done: D, Rotation: 1, Renumber: RenumberFresh}
				l := Replay(in, SchemeLegacyExec)
				s := Replay(in, SchemeStableBiz)
				if l.Duplicates != D {
					t.Fatalf("S=%d E=%d D=%d 旧键重复应=%d 实=%d", S, E, D, D, l.Duplicates)
				}
				if !approx(l.DupRateWave2, float64(D)/float64(S)) {
					t.Fatalf("S=%d D=%d 旧键率应为 %v 实=%v", S, D, float64(D)/float64(S), l.DupRateWave2)
				}
				if s.Duplicates != 0 || s.Skipped != D {
					t.Fatalf("S=%d D=%d 稳定键应跳过 %d 重复 0：dup=%d skip=%d", S, D, D, s.Duplicates, s.Skipped)
				}
			}
		}
	}
}

// TestProofExecutorComponentForcesDuplicate 是「键含执行者 ⇒ 重启必然重复」的可执行证明：
// 键在执行者分量上是可拼接区分的；一旦重启使该分量变化，
// 以旧键存储的检查点不可能被新键查询命中，已完成分片只能重跑。
func TestProofExecutorComponentForcesDuplicate(t *testing.T) {
	// 抽象旧键模型：K = batch|version|execNo|slot，各分量定界拼接。
	legacyK := func(b, v string, execNo, slot int) string {
		return fmt.Sprintf("%s|%s|exec-%d|slot-%d", b, v, execNo, slot)
	}
	batch, ver := "B1", "v1"
	// 首轮分片 s=7 由 0 号执行者的 1 号槽位处理并写检查点。
	first := legacyK(batch, ver, 0, 1)
	checkpoint := map[string]struct{}{first: {}}

	// 重启后执行者编号变化（0 -> 7，新注册序号/新实例号），同一业务分片的新键：
	restarted := legacyK(batch, ver, 7, 1)
	if restarted == first {
		t.Fatal("执行者编号变化后键必须变化")
	}
	if _, hit := checkpoint[restarted]; hit {
		t.Fatal("新键不应命中旧检查点")
	}
	// 结论：该已完成分片在恢复波必然被当作未处理而重新执行。
	// 对照：稳定键只由 batch/version/partition 决定，与执行者分量无关。
	stableFirst := MustKey(batch, ver, PartitionID(7)).String()
	cp := NewCheckpoint()
	cp.Mark(MustKey(batch, ver, PartitionID(7)))
	if !cp.Done(MustKey(batch, ver, PartitionID(7))) {
		t.Fatal("稳定键重启后必须命中同一检查点")
	}
	_ = stableFirst

	// 在真实回放实现上再验证一次：置换式重排（编号池不变、顺序变化）下，
	// 每个分片的旧键执行者分量同样改变（Rotation=1 且 E>1 时无不动点）。
	in := Incident{Batch: "B", Version: "v1", Shards: 64, Executors: 8, Done: 64, Rotation: 1, Renumber: RenumberPermute}
	for s := 0; s < in.Shards; s++ {
		k1 := WaveKey(in, SchemeLegacyExec, 1, s)
		k2 := WaveKey(in, SchemeLegacyExec, 2, s)
		if k1 == k2 {
			t.Fatalf("置换重排后分片 %d 的执行者键不应保持不变", s)
		}
	}
}

// TestPermutationModeExposesAliasMisalignment 记录最小编号变化的附带危害：
// 纯置换下新键可能与别的分片的旧键元组别名，造成错对齐；
// 稳定键在任何模式下都不受影响。
func TestPermutationModeExposesAliasMisalignment(t *testing.T) {
	in := Incident{Batch: "B", Version: "v1", Shards: 100, Executors: 4, Done: 30, Rotation: 1, Renumber: RenumberPermute}
	l := Replay(in, SchemeLegacyExec)
	if l.KeysChangedDone != 30 {
		t.Fatalf("置换后所有已完成分片键都应变化：%d/30", l.KeysChangedDone)
	}
	t.Logf("置换模式：重复=%d 错对齐=%d 孤儿=%d", l.Duplicates, l.MisalignedHits, l.OrphanCheckpoints)
	if l.MisalignedHits == 0 && l.Duplicates == 0 {
		t.Fatal("置换模式下旧键方案应出现重复或别名错对齐，至少其一")
	}
	s := Replay(in, SchemeStableBiz)
	if s.Duplicates != 0 || s.MisalignedHits != 0 || s.Skipped != 30 {
		t.Fatalf("稳定键在置换模式下必须完全免疫：%+v", s)
	}
}

func TestQueueLeaseLifecycle(t *testing.T) {
	q := NewQueue(10)
	q.EnqueueAll([]*Shard{
		{Key: MustKey("B", "v1", "p-0000")},
		{Key: MustKey("B", "v1", "p-0001")},
		{Key: MustKey("B", "v1", "p-0002")},
	})
	if q.Depth() != 3 {
		t.Fatalf("深度应为 3，实 %d", q.Depth())
	}
	l1, s1, ok := q.Claim("exec-A", 0)
	if !ok || s1.Key.Partition != "p-0000" || l1.Executor != "exec-A" || l1.ExpiresAt != 10 {
		t.Fatalf("首次领取不对：%+v %+v ok=%v", l1, s1, ok)
	}
	if q.Depth() != 2 || q.Inflight() != 1 {
		t.Fatal("领取后深度/租约数不对")
	}
	if _, _, ok := q.Claim("exec-B", 1); !ok {
		t.Fatal("第二个执行者应能领取")
	}
	if _, _, ok := q.Ack(l1.Token); !ok {
		t.Fatal("Ack 应成功")
	}
	if q.Inflight() != 1 {
		t.Fatal("Ack 后应剩 1 个租约")
	}
	// Nack 重排队：领取 -> 放回 -> 再领，Attempts 递增。
	q2 := NewQueue(10)
	sh := &Shard{Key: MustKey("B", "v1", "p-0009")}
	q2.Enqueue(sh)
	l, got, ok := q2.Claim("exec-C", 0)
	if !ok || got.Key.Partition != "p-0009" || l.Attempts != 1 {
		t.Fatalf("首次领取异常：%+v", l)
	}
	if _, _, ok := q2.Nack(l.Token, true); !ok {
		t.Fatal("Nack 应成功")
	}
	if q2.Depth() != 1 {
		t.Fatal("Nack 重排后深度应恢复 1")
	}
	l2, _, ok := q2.Claim("exec-C", 5)
	if !ok || l2.Attempts != 2 {
		t.Fatalf("重领后 Attempts 应为 2：%+v", l2)
	}
	// 租约过期回收。
	q3 := NewQueue(10)
	q3.Enqueue(&Shard{Key: MustKey("B", "v1", "p-0010")})
	l3, _, _ := q3.Claim("exec-D", 0)
	if got := q3.ReclaimExpired(9); len(got) != 0 {
		t.Fatalf("未到过期时间不应回收：%v", got)
	}
	if got := q3.ReclaimExpired(10); len(got) != 1 {
		t.Fatalf("到期应回收 1 个：%v", got)
	}
	if q3.Depth() != 1 || q3.Inflight() != 0 {
		t.Fatal("回收后应回到待领、无租约")
	}
	if _, _, ok := q3.Claim("exec-E", 11); !ok {
		t.Fatal("回收后应可被重新领取")
	}
	_ = l3
}

func TestQueueConcurrentClaimsUnique(t *testing.T) {
	q := NewQueue(30)
	const N = 200
	shards := make([]*Shard, N)
	for i := 0; i < N; i++ {
		shards[i] = &Shard{Key: MustKey("B", "v1", PartitionID(i))}
	}
	q.EnqueueAll(shards)

	var mu sync.Mutex
	claimed := map[string]int{}
	var wg sync.WaitGroup
	for w := 0; w < 8; w++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for {
				l, s, ok := q.Claim(fmt.Sprintf("exec-%d", id), 0)
				if !ok {
					return
				}
				mu.Lock()
				claimed[s.Key.String()]++
				mu.Unlock()
				_, _, _ = q.Ack(l.Token)
			}
		}(w)
	}
	wg.Wait()
	if len(claimed) != N {
		t.Fatalf("应恰好领取 %d 个不同分片，实 %d", N, len(claimed))
	}
	for k, n := range claimed {
		if n != 1 {
			t.Fatalf("分片 %s 被领取 %d 次", k, n)
		}
	}
	if q.Depth() != 0 || q.Inflight() != 0 {
		t.Fatalf("收尾队列应为空：depth=%d inflight=%d", q.Depth(), q.Inflight())
	}
}

func TestRegistryBatchReverseLookupAndAlignment(t *testing.T) {
	r := NewRegistry()
	// 批次 B1：v1 下 order-1 落在 p-0001；v2 重分片（桶数变化）后落在 p-0007。
	v1Key := MustKey("B1", "v1", "p-0001").String()
	v2Key := MustKey("B1", "v2", "p-0007").String()
	r.Record(Result{Batch: "B1", Version: "v1", ShardKey: v1Key, Partition: "p-0001", BizKey: "order-1", Executor: "e0", Status: StatusSucceeded, At: 1})
	dup := r.Record(Result{Batch: "B1", Version: "v1", ShardKey: v1Key, Partition: "p-0001", BizKey: "order-1", Executor: "e3", Status: StatusSucceeded, At: 9})
	if !dup {
		t.Fatal("同一分片键第二次登记应报告重复执行")
	}
	r.Record(Result{Batch: "B1", Version: "v2", ShardKey: v2Key, Partition: "p-0007", BizKey: "order-1", Executor: "w-2", Status: StatusSucceeded, At: 20})
	r.Record(Result{Batch: "B1", Version: "v2", ShardKey: MustKey("B1", "v2", "p-0008").String(), Partition: "p-0008", BizKey: "order-2", Status: StatusFailed, At: 21})
	r.Record(Result{Batch: "B2", Version: "v1", ShardKey: MustKey("B2", "v1", "p-0000").String(), BizKey: "order-9", Status: StatusSucceeded, At: 2})

	keys := r.BatchKeys("B1")
	if len(keys) != 3 || keys[0] > keys[1] { // 字典序且有序
		t.Fatalf("B1 反查键不对：%v", keys)
	}
	got := r.ByBatch("B1")
	if len(got) != 3 {
		t.Fatalf("ByBatch 应返回 3 条最新结果，实 %d", len(got))
	}
	// 最新结果应是第二次（执行者 e3、Attempt=2）。
	latest, ok := r.Get(v1Key)
	if !ok || latest.Executor != "e3" || latest.Attempt != 2 {
		t.Fatalf("最新结果/Attempt 不对：%+v ok=%v", latest, ok)
	}
	if h := r.History(v1Key); len(h) != 2 {
		t.Fatalf("历史应保留 2 次执行，实 %d", len(h))
	}
	aligned := r.AlignByBiz("B1", "order-1")
	if len(aligned) != 2 {
		t.Fatalf("order-1 跨版本应对齐到 2 个分片键：%v", aligned)
	}
	rep := r.BatchReport("B1")
	if rep.DistinctShards != 3 || rep.TotalExecutions != 4 || rep.RepeatedRuns != 1 {
		t.Fatalf("批次报告计数不对：%+v", rep)
	}
	if rep.Succeeded != 2 || rep.Failed != 1 {
		t.Fatalf("最新状态口径不对：成功=%d 失败=%d", rep.Succeeded, rep.Failed)
	}
	if rep.Versions["v1"] != 1 || rep.Versions["v2"] != 2 {
		t.Fatalf("版本分布不对：%v", rep.Versions)
	}
	if rep.CrossVersionBizKeys != 1 {
		t.Fatalf("跨版本业务键应为 1，实 %d", rep.CrossVersionBizKeys)
	}
	if len(r.Batches()) != 2 || r.Batches()[0] != "B1" {
		t.Fatalf("批次列表不对：%v", r.Batches())
	}
}

func TestExecuteGateAndRestartResume(t *testing.T) {
	cp := NewCheckpoint()
	reg := NewRegistry()
	s := &Shard{Key: MustKey("B", "v1", "p-0003"), BizKey: "order-3"}
	calls := 0
	work := func() error { calls++; return nil }

	executed, err := Execute(cp, reg, s, "exec-1", 0, work)
	if err != nil || !executed || calls != 1 || !cp.Done(s.Key) {
		t.Fatalf("首次执行应成功：executed=%v err=%v calls=%d done=%v", executed, err, calls, cp.Done(s.Key))
	}
	// 同键重放（重复投递/重启后同键）：闸门跳过，work 不再调用。
	executed, err = Execute(cp, reg, s, "exec-9", 5, work)
	if err != nil || executed || calls != 1 {
		t.Fatalf("已完成键应跳过：executed=%v err=%v calls=%d", executed, err, calls)
	}
	if rep := reg.BatchReport("B"); rep.DistinctShards != 1 || rep.TotalExecutions != 1 {
		t.Fatalf("跳过不应产生新结果记录：%+v", rep)
	}

	// 模拟重启：新队列 + 同一检查点/登记（持久化视角），恢复只入队未完成分片。
	q := NewQueue(30)
	all := []*Shard{s, {Key: MustKey("B", "v1", "p-0004"), BizKey: "order-4"}}
	n := q.EnqueueResumable(all, cp)
	if n != 1 || q.Depth() != 1 {
		t.Fatalf("重启恢复应只入队 1 个未完成分片：n=%d depth=%d", n, q.Depth())
	}
	l, got, ok := q.Claim("exec-new", 10)
	if !ok || got.Key.Partition != "p-0004" {
		t.Fatal("恢复后应领取未完成的 p-0004")
	}
	executed, err = Execute(cp, reg, got, l.Executor, 10, func() error { calls++; return nil })
	if err != nil || !executed || calls != 2 {
		t.Fatalf("未完成分片应执行一次：executed=%v err=%v calls=%d", executed, err, calls)
	}
	_, _, _ = q.Ack(l.Token)

	// 失败不写检查点，可重试。
	sf := &Shard{Key: MustKey("B", "v1", "p-0005")}
	bad := fmt.Errorf("boom")
	executed, err = Execute(cp, reg, sf, "e", 1, func() error { return bad })
	if !executed || err != bad || cp.Done(sf.Key) {
		t.Fatalf("失败应调用 work、透传错误且不标记完成：exec=%v err=%v done=%v", executed, err, cp.Done(sf.Key))
	}
	latest, _ := reg.Get(sf.Key.String())
	if latest.Status != StatusFailed {
		t.Fatal("应登记失败结果")
	}
	executed, err = Execute(cp, reg, sf, "e", 2, work)
	if err != nil || !executed || !cp.Done(sf.Key) {
		t.Fatalf("重试应成功：executed=%v err=%v", executed, err)
	}
}

// TestEndToEndRestartStableKey 用生产 API 跑完整事故：
// 首轮处理 17/50 后重启，新执行者编号全部变化；稳定键下每个分片恰好执行一次。
func TestEndToEndRestartStableKey(t *testing.T) {
	const S = 50
	batch, ver := "B-E2E", "v1"
	all := make([]*Shard, S)
	for i := 0; i < S; i++ {
		all[i] = &Shard{Key: MustKey(batch, ver, PartitionID(i)), BizKey: fmt.Sprintf("biz-%d", i)}
	}
	cp := NewCheckpoint()
	reg := NewRegistry()
	execCalls := map[string]int{}
	var mu sync.Mutex
	workFor := func(s *Shard) func() error {
		return func() error {
			mu.Lock()
			execCalls[s.Key.String()]++
			mu.Unlock()
			return nil
		}
	}
	drain := func(q *Queue, workers []string, now int) {
		var wg sync.WaitGroup
		for _, w := range workers {
			wg.Add(1)
			go func(id string) {
				defer wg.Done()
				for {
					l, s, ok := q.Claim(id, now)
					if !ok {
						return
					}
					if _, err := Execute(cp, reg, s, l.Executor, now, workFor(s)); err != nil {
						_, _, _ = q.Nack(l.Token, true)
						continue
					}
					_, _, _ = q.Ack(l.Token)
				}
			}(w)
		}
		wg.Wait()
	}

	q1 := NewQueue(100)
	q1.EnqueueAll(all)
	// 首轮只让前 17 个分片落盘完成（模拟崩溃点）：直接顺序领取执行 17 个。
	for i := 0; i < 17; i++ {
		l, s, ok := q1.Claim(fmt.Sprintf("old-exec-%d", i%4), 0)
		if !ok {
			t.Fatal("首轮领取失败")
		}
		if _, err := Execute(cp, reg, s, l.Executor, 0, workFor(s)); err != nil {
			t.Fatal(err)
		}
		_, _, _ = q1.Ack(l.Token)
	}
	if cp.Len() != 17 {
		t.Fatalf("首轮应完成 17，cp=%d", cp.Len())
	}

	// 重启：执行者编号体系整个换掉（old-exec-* -> worker-7..10），新队列恢复。
	q2 := NewQueue(100)
	if n := q2.EnqueueResumable(all, cp); n != S-17 {
		t.Fatalf("恢复应入队 33，实 %d", n)
	}
	drain(q2, []string{"worker-7", "worker-8", "worker-9", "worker-10"}, 100)

	if cp.Len() != S {
		t.Fatalf("最终检查点应为 %d，实 %d", S, cp.Len())
	}
	totalCalls := 0
	for k, n := range execCalls {
		if n != 1 {
			t.Fatalf("分片 %s 实际执行 %d 次（必须恰好 1）", k, n)
		}
		totalCalls += n
	}
	if totalCalls != S {
		t.Fatalf("总 work 调用应为 %d，实 %d", S, totalCalls)
	}
	rep := reg.BatchReport(batch)
	if rep.DistinctShards != S || rep.RepeatedRuns != 0 || rep.Succeeded != S {
		t.Fatalf("批次对齐报告异常：%+v", rep)
	}

	// 放置层：执行者集合换成新编号后，同一批分片的键集合不变、映射仍确定。
	p1, err := AssignByBusinessKey(all, []Executor{{ID: "old-0"}, {ID: "old-1"}, {ID: "old-2"}, {ID: "old-3"}})
	if err != nil {
		t.Fatal(err)
	}
	p2, err := AssignByBusinessKey(all, []Executor{{ID: "worker-7"}, {ID: "worker-8"}, {ID: "worker-9"}, {ID: "worker-10"}})
	if err != nil {
		t.Fatal(err)
	}
	if len(p1) != S || len(p2) != S {
		t.Fatal("放置结果数量不对")
	}
	keys1 := map[string]bool{}
	for _, p := range p1 {
		keys1[p.ShardKey] = true
	}
	for _, p := range p2 {
		if !keys1[p.ShardKey] {
			t.Fatalf("重启后分片键集合发生变化：%s", p.ShardKey)
		}
	}
	if d := Distribution(p2); len(d) != 4 {
		t.Fatalf("应分布到 4 个执行者：%v", d)
	}
	changed := PlacementChanged(p1, p2)
	t.Logf("执行者换编号后归属变化的分片数=%d（变化的是放置，不是键）", len(changed))
}

func TestAssignErrorsAndDeterminism(t *testing.T) {
	if _, err := AssignByBusinessKey(nil, nil); err == nil {
		t.Fatal("无执行者应报错")
	}
	shards := []*Shard{
		{Key: MustKey("B", "v1", "p-0002")},
		{Key: MustKey("B", "v1", "p-0000")},
		{Key: MustKey("B", "v1", "p-0001")},
	}
	execs := []Executor{{ID: "a"}, {ID: "b"}}
	p1, err := AssignByBusinessKey(shards, execs)
	if err != nil {
		t.Fatal(err)
	}
	p2, _ := AssignByBusinessKey(shards, execs)
	for i := range p1 {
		if p1[i] != p2[i] {
			t.Fatalf("放置必须确定性：%+v vs %+v", p1[i], p2[i])
		}
	}
	// 排序后 Ordinal 在每个执行者名下从 0 连续。
	seen := map[string]int{}
	for _, p := range p1 {
		if p.Ordinal != seen[p.ExecutorID] {
			t.Fatalf("Ordinal 不连续：%+v", p)
		}
		seen[p.ExecutorID]++
	}
}
