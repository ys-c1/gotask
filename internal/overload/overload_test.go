package overload

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestConfigValidateAndGradeZones(t *testing.T) {
	cfg, err := DefaultConfig().Validate()
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Cap != 20000 || cfg.SoftTicks != 40 || cfg.HardTicks != 140 {
		t.Fatalf("默认参数不对: %+v", cfg)
	}
	// 档位边界：age 决定 L1/L2/L3/丢弃区。
	cases := []struct {
		age, want int
	}{
		{0, 1}, {39, 1}, {40, 2}, {79, 2},
		{80, 3}, {119, 3}, {139, 3}, // 越档结果被钳到最高档 L3
		{140, len(cfg.GradeRates)}, // 达到上沿 -> 丢弃区标记
		{999, len(cfg.GradeRates)},
	}
	for _, c := range cases {
		if got := cfg.GradeFor(c.age); got != c.want {
			t.Errorf("GradeFor(age=%d)=%d want %d", c.age, got, c.want)
		}
	}

	bad := []Config{
		{Cap: 0, Drain: 1, SoftTicks: 1, HardTicks: 2},
		{Cap: 10, Drain: 0, SoftTicks: 1, HardTicks: 2},
		{Cap: 10, Drain: 1, SoftTicks: 5, HardTicks: 5},
		{Cap: 10, Drain: 1, SoftTicks: 0, HardTicks: 2},
		{Cap: 10, Drain: 1, SoftTicks: 2, HardTicks: 3, GradeRates: []int{1, -2}},
	}
	for i, b := range bad {
		if _, err := b.Validate(); err == nil {
			t.Errorf("bad[%d] 应校验失败: %+v", i, b)
		}
	}

	// 零值 SoftMark/EscalStep 应补默认而不是报错。
	zc := Config{Cap: 100, Drain: 5, SoftTicks: 10, HardTicks: 30, GradeRates: []int{10, 5, 2}}
	got, err := zc.Validate()
	if err != nil {
		t.Fatal(err)
	}
	if got.SoftMark != 80 || got.EscalStep != 10 {
		t.Fatalf("默认补全不对: SoftMark=%d EscalStep=%d", got.SoftMark, got.EscalStep)
	}
}

func TestSelectVictimValueAndExpiry(t *testing.T) {
	now := 100
	cands := []Event{
		{ID: "high-new", Value: ValueHigh, EnqueueAt: 99}, // 新来的高价值
		{ID: "low-old", Value: ValueLow, EnqueueAt: 0},    // 最老低价值
		{ID: "med", Value: ValueMedium, EnqueueAt: 50},
		{ID: "expired-low", Value: ValueMedium, EnqueueAt: 0, TTL: 10}, // 已过期，优先丢
	}
	v := SelectVictim(cands, now)
	if cands[v].ID != "expired-low" {
		t.Fatalf("过期项应最先被选，选中 %s", cands[v].ID)
	}
	// 去掉过期项后，应选价值最低且入队最早的 low-old。
	cands = cands[:3]
	v = SelectVictim(cands, now)
	if cands[v].ID != "low-old" {
		t.Fatalf("应选最低价值最老事件，选中 %s", cands[v].ID)
	}
	// 高价值到达者与全是低价值队列拼接时，受害者必须是队列里的低价值项，
	// 而不是高价值新来者（事故 bug 的直接回归）。
	q := []Event{{ID: "q-low-1", Value: ValueLow, EnqueueAt: -5}, {ID: "q-low-2", Value: ValueLow, EnqueueAt: -1}}
	in := Event{ID: "EV-HIGH-LATEST", Value: ValueHigh, EnqueueAt: 100}
	all := append(append([]Event{}, q...), in)
	v = SelectVictim(all, now)
	if v == len(q) || all[v].ID == "EV-HIGH-LATEST" {
		t.Fatalf("高价值新来者不应成为受害者，选中 idx=%d %s", v, all[v].ID)
	}
	if all[v].ID != "q-low-1" { // 同价值中入队更早（EnqueueAt=-5）者先丢
		t.Fatalf("同价值应丢最老者，选中 %s", all[v].ID)
	}
	// SelectVictims 顺序与 need 截断。
	got := SelectVictims(all, now, 2)
	if len(got) != 2 || all[got[0]].ID != "q-low-1" || all[got[1]].ID != "q-low-2" {
		t.Fatalf("批量选择顺序不对: %v", got)
	}
	if SelectVictim(nil, now) != -1 {
		t.Fatal("空集合应返回 -1")
	}
}

func TestDropRecordJSONLRoundTripAndReplay(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "drop.jsonl")
	sink, err := NewJSONLSink(path)
	if err != nil {
		t.Fatal(err)
	}
	recs := []*DropRecord{
		{Seq: 1, At: 1, Mode: ModeDropOnly, PolicyVersion: PolicyVersion,
			Reason: ReasonLegacyTailDrop, Event: Event{ID: "H1", Value: ValueHigh, Truth: ValueHigh, EnqueueAt: 1}},
		{Seq: 2, At: 2, Mode: ModeDropOnly, PolicyVersion: PolicyVersion,
			Reason: ReasonLegacyTailDrop, Event: Event{ID: "L1", Value: ValueLow, Truth: ValueLow, EnqueueAt: 2}},
		{Seq: 3, At: 3, Mode: ModeBackpressure, PolicyVersion: PolicyVersion,
			Reason: ReasonBPTimeout, BlockTicks: 140, Grade: 4,
			Event:     Event{ID: "H2", Value: ValueHigh, Truth: ValueHigh, EnqueueAt: 0},
			SoftTicks: 40, HardTicks: 140},
		{Seq: 4, At: 4, Mode: ModeBackpressure, PolicyVersion: PolicyVersion,
			Reason: ReasonValueEvict, ReplacementID: "H3",
			Event:     Event{ID: "BL1", Value: ValueLow, Truth: ValueLow, EnqueueAt: -10},
			SoftTicks: 40, HardTicks: 140},
	}
	for _, r := range recs {
		if err := sink.Append(r); err != nil {
			t.Fatal(err)
		}
	}
	if err := sink.Close(); err != nil {
		t.Fatal(err)
	}

	got, err := ReadJSONL(path)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 4 {
		t.Fatalf("读回记录数=%d want 4", len(got))
	}
	for i, r := range got {
		if r.Seq != recs[i].Seq || r.Event.ID != recs[i].Event.ID || r.Reason != recs[i].Reason {
			t.Fatalf("第 %d 条往返不一致: %+v", i, r)
		}
	}

	rep := Replay(got)
	if rep.Total != 4 || rep.Correct != 2 || rep.MisDrop != 2 {
		t.Fatalf("回放计数不对: %+v", rep)
	}
	if rep.MisShare != 0.5 {
		t.Fatalf("误丢率=%v want 0.5", rep.MisShare)
	}
	if got[0].Verdict != VerdictMisDrop || got[1].Verdict != VerdictCorrect ||
		got[2].Verdict != VerdictMisDrop || got[3].Verdict != VerdictCorrect {
		t.Fatalf("逐条判定不对: %s %s %s %s", got[0].Verdict, got[1].Verdict, got[2].Verdict, got[3].Verdict)
	}
	if !strings.Contains(got[2].ReplayNote, "H2") {
		t.Fatalf("回放说明应含事件 ID: %q", got[2].ReplayNote)
	}

	rp := filepath.Join(dir, "replay.json")
	if err := WriteReplayJSON(rp, rep); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(rp)
	if err != nil || !strings.Contains(string(b), `"mis_drop": 2`) {
		t.Fatalf("回放 JSON 落盘不对: err=%v body=%s", err, b)
	}

	// 坏行必须报错并带行号。
	bad := filepath.Join(dir, "bad.jsonl")
	if err := os.WriteFile(bad, []byte("{not json\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := ReadJSONL(bad); err == nil || !strings.Contains(err.Error(), "第 1 行") {
		t.Fatalf("坏行应报行号，got err=%v", err)
	}
}

func TestMemorySinkCopiesRecords(t *testing.T) {
	m := NewMemorySink()
	r := &DropRecord{Seq: 1, Event: Event{ID: "x"}}
	if err := m.Append(r); err != nil {
		t.Fatal(err)
	}
	r.Event.ID = "mutated" // 调用方后续修改不应影响槽内副本
	all := m.All()
	if all[0].Event.ID != "x" {
		t.Fatal("MemorySink 应保存副本")
	}
	if m.Len() != 1 {
		t.Fatalf("Len=%d", m.Len())
	}
}
