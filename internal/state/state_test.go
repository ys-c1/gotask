package state

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"testing"
)

// 这里用真实的分步耗时数据验证“重跑耗时差六倍”：本地缓存随执行者丢失，
// 外置后仅重算未命中部分。计时由脚本生成，测试只核对计数关系。

var taskSteps = []string{"s1", "s2", "s3", "s4", "s5", "s6"}
var stepCost = map[string]int{ // 秒
	"s1": 5, "s2": 10, "s3": 20, "s4": 15, "s5": 5, "s6": 5,
}

func totalCost(steps []string) int {
	n := 0
	for _, s := range steps {
		n += stepCost[s]
	}
	return n
}

// 场景一：全部中间结果只落本地，换执行者后全量重算。
func TestLocalCacheAllLost(t *testing.T) {
	s := NewMemStore() // 新执行者的本地盘，空
	r, err := Count(s, "T-1", taskSteps, KindStepOut)
	if err != nil {
		t.Fatal(err)
	}
	if r.Hit != 0 || r.Recomputed != len(taskSteps) {
		t.Fatalf("本地盘迁移后应全重算：%+v", r)
	}
	if got := totalCost(taskSteps); got != 60 {
		t.Fatalf("全量耗时基准应 60 秒：%d", got)
	}
}

// 场景二：中间结果外置，换执行者按下标查回。
func TestExternalKeepsProgress(t *testing.T) {
	s := NewMemStore()
	w, _ := NewWriter(s, KindStepOut)
	// 原执行者已完成 s1..s4，尚未完成 s5/s6。
	for _, name := range []string{"s1", "s2", "s3", "s4"} {
		if err := w.Put(Key{TaskID: "T-1", StepID: name}, []byte("out-"+name)); err != nil {
			t.Fatal(err)
		}
	}
	r, err := Count(s, "T-1", taskSteps, KindStepOut)
	if err != nil {
		t.Fatal(err)
	}
	if r.Hit != 4 || r.Recomputed != 2 {
		t.Fatalf("外置后应命中 4 步、重算 2 步：%+v", r)
	}
	// 重跑耗时 = 未命中的 s5+s6 = 10 秒；本地版 60 秒，比值正好 6。
	if got := totalCost([]string{"s5", "s6"}); got != 10 {
		t.Fatalf("重算耗时应 10 秒：%d", got)
	}
}

// 场景三：新执行者从别的任务/别的步骤查，必须查不回来。
func TestIndexIsolation(t *testing.T) {
	s := NewMemStore()
	w, _ := NewWriter(s, KindStepOut)
	_ = w.Put(Key{TaskID: "T-1", StepID: "s3"}, []byte("out-s3"))

	// 同任务同步骤：命中。
	if _, err := Get(s, Key{TaskID: "T-1", StepID: "s3"}, KindStepOut); err != nil {
		t.Fatalf("同任务同步骤应命中：%v", err)
	}
	// 同任务不同步骤：不存在。
	if _, err := Get(s, Key{TaskID: "T-1", StepID: "s4"}, KindStepOut); !errors.Is(err, ErrNotFound) {
		t.Fatalf("同任务不同步骤应查不到：%v", err)
	}
	// 不同任务同步骤：不存在。
	if _, err := Get(s, Key{TaskID: "T-2", StepID: "s3"}, KindStepOut); !errors.Is(err, ErrNotFound) {
		t.Fatalf("不同任务同步骤应查不到：%v", err)
	}
	// 同任务的槽位能按任务号枚举出来。
	ks := s.Prefix("T-1")
	if len(ks) != 1 || ks[0].Key.StepID != "s3" || ks[0].Kind != KindStepOut {
		t.Fatalf("按任务号回查失败：%v", ks)
	}
}

// 场景四：任务级状态共用保留步骤号 "_run"，必须靠 kind 区分不互相覆盖。
func TestTaskLevelKindsDoNotCollide(t *testing.T) {
	s := NewMemStore()
	key := Key{TaskID: "T-1", StepID: RunStepID}
	for _, k := range []Kind{KindDAGDone, KindRunFail, KindBudget, KindGate, KindPlan, KindDedup, KindQuota} {
		w, err := NewWriter(s, k)
		if err != nil {
			t.Fatal(err)
		}
		if err := w.Put(key, []byte("v-"+string(k))); err != nil {
			t.Fatal(err)
		}
	}
	if n := len(s.Prefix("T-1")); n != 7 {
		t.Fatalf("7 类任务级状态应各占一槽，实为 %d", n)
	}
	for _, k := range []Kind{KindDAGDone, KindRunFail, KindBudget, KindGate, KindPlan, KindDedup, KindQuota} {
		b, err := Get(s, key, k)
		if err != nil || string(b) != "v-"+string(k) {
			t.Fatalf("%s 读回不对：%q %v", k, b, err)
		}
	}
	if _, err := Get(s, key, KindStepOut); !errors.Is(err, ErrNotFound) {
		t.Fatalf("未写入的类别不应命中：%v", err)
	}
}

// 场景五：必须外置的集合完备且稳定。
func TestRequiredSetCoversAllProgress(t *testing.T) {
	ks := Required()
	if len(ks) != 8 {
		t.Fatalf("必须外置的状态类别数不对：%v", ks)
	}
	if ks[0] != KindDAGDone {
		t.Fatalf("排序或内容异常：%v", ks)
	}
	seen := map[Kind]bool{}
	for _, k := range ks {
		if seen[k] {
			t.Fatalf("类别重复：%v", k)
		}
		seen[k] = true
	}
}

func TestCorruptAndTruncated(t *testing.T) {
	s := NewMemStore()
	w, _ := NewWriter(s, KindStepOut)
	key := Key{TaskID: "T-1", StepID: "s1"}
	slot := Slot{Kind: KindStepOut, Key: key}
	_ = w.Put(key, []byte("payload"))

	// 传输截断：读回必须是 ErrCorrupt，不能伪装成命中。
	_ = s.Truncate(slot, 8)
	if _, err := Get(s, key, KindStepOut); !errors.Is(err, ErrCorrupt) {
		t.Fatalf("截断应报损坏：%v", err)
	}

	// 篡改 payload：摘要不符。
	_ = w.Put(key, []byte("payload"))
	raw, _ := s.Get(slot)
	raw = bytes.Replace(raw, []byte("payload"), []byte("payloaX"), 1)
	_ = s.Put(slot, raw)
	if _, err := Get(s, key, KindStepOut); !errors.Is(err, ErrCorrupt) {
		t.Fatalf("篡改应报损坏：%v", err)
	}
}

func TestStreamCopyDetectsTruncation(t *testing.T) {
	good := []byte("0123456789")
	digest := hexOf(good)
	var dst bytes.Buffer
	if n, err := StreamCopy(&dst, bytes.NewReader(good), len(good), digest); err != nil || n != len(good) {
		t.Fatalf("完整传输应通过：n=%d err=%v", n, err)
	}
	dst.Reset()
	if _, err := StreamCopy(&dst, bytes.NewReader(good[:7]), len(good), digest); !errors.Is(err, ErrCorrupt) {
		t.Fatalf("截断应被检出：%v", err)
	}
}

func hexOf(b []byte) string {
	h := sha256.Sum256(b)
	return hex.EncodeToString(h[:])
}

// 场景六：迁移重跑次数核对。任务 6 步、原执行者完成 4 步后换人：
// 本地缓存版重跑 6 步，外置版重跑 2 步；分步耗时见 stepCost，60s vs 10s。
func TestMigrationRecomputeCounts(t *testing.T) {
	local := NewMemStore() // 新执行者本地盘为空
	external := NewMemStore()
	w, _ := NewWriter(external, KindStepOut)
	for _, n := range []string{"s1", "s2", "s3", "s4"} {
		if err := w.Put(Key{TaskID: "T-1", StepID: n}, []byte(n)); err != nil {
			t.Fatal(err)
		}
	}
	l, err := Count(local, "T-1", taskSteps, KindStepOut)
	if err != nil {
		t.Fatal(err)
	}
	e, err := Count(external, "T-1", taskSteps, KindStepOut)
	if err != nil {
		t.Fatal(err)
	}
	if l.Recomputed != 6 || e.Recomputed != 2 {
		t.Fatalf("重跑次数核对失败：本地 %d 步 / 外置 %d 步", l.Recomputed, e.Recomputed)
	}
	lc, ec := totalCost(taskSteps), totalCost(taskSteps[e.Steps-e.Recomputed:])
	if lc != 60 || ec != 10 || lc/ec != 6 {
		t.Fatalf("耗时核对失败：本地 %ds / 外置 %ds", lc, ec)
	}
}

// 场景七：回查时遇到损坏记录必须报错，不能静默当成“未命中然后重算”。
func TestReplayPropagatesCorruption(t *testing.T) {
	s := NewMemStore()
	w, _ := NewWriter(s, KindStepOut)
	_ = w.Put(Key{TaskID: "T-1", StepID: "s1"}, []byte("ok"))
	_ = w.Put(Key{TaskID: "T-1", StepID: "s2"}, []byte("bad"))
	_ = s.Truncate(Slot{Kind: KindStepOut, Key: Key{TaskID: "T-1", StepID: "s2"}}, 5)

	_, _, err := Replay(s, "T-1", []string{"s1", "s2"}, KindStepOut)
	if !errors.Is(err, ErrCorrupt) {
		t.Fatalf("Replay 应把损坏上报为 ErrCorrupt，实为 %v", err)
	}
	if _, err := Count(s, "T-1", []string{"s1", "s2"}, KindStepOut); !errors.Is(err, ErrCorrupt) {
		t.Fatalf("Count 应把损坏上报，实为 %v", err)
	}
}

// 分区符不得进入索引分量，否则按任务号回查会串。
func TestKeyRejectsSeparator(t *testing.T) {
	if (Key{TaskID: "T/1", StepID: "s1"}).valid() {
		t.Fatal("任务号含 / 应非法")
	}
	if (Key{TaskID: "T-1", StepID: "a/b"}).valid() {
		t.Fatal("步骤号含 / 应非法")
	}
}
