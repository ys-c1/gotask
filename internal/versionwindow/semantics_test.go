package versionwindow

import (
	"testing"
)

// TestV2V3SwapTable 钉死同一字段的语义对调：码 1/2 在两版下含义相反，
// 码 0/3 一致。
func TestV2V3SwapTable(t *testing.T) {
	cases := []struct {
		code         byte
		v2, v3       CanonicalState
		wantMismatch bool
	}{
		{0, StatePending, StatePending, false},
		{1, StateRunning, StateSucceeded, true},
		{2, StateSucceeded, StateRunning, true},
		{3, StateFailed, StateFailed, false},
	}
	for _, c := range cases {
		if stateTableV2[c.code] != c.v2 || stateTableV3[c.code] != c.v3 {
			t.Fatalf("码 %d 表义不对：v2=%v v3=%v", c.code, stateTableV2[c.code], stateTableV3[c.code])
		}
		if (stateTableV2[c.code] != stateTableV3[c.code]) != c.wantMismatch {
			t.Fatalf("码 %d 分歧预期 %v", c.code, c.wantMismatch)
		}
	}
	// 对调同时翻转终态归属。
	if stateTableV2[1].Terminal() == stateTableV3[1].Terminal() {
		t.Fatal("码 1 的终态归属在 v2/v3 间必须相反")
	}
}

// TestAnchorSixteenPercentFromRealDecode 是题面锚点的核心回归：
// 默认 1000 条确定性语料写成头 v3 的真实文件字节，经 ParseV2/ParseV3
// 两套解码器实跑，错位必须恰为 160 条 = 16.0%。
func TestAnchorSixteenPercentFromRealDecode(t *testing.T) {
	ds, err := BuildDataset(DefaultCorpusSize, DefaultConflictPerHundred)
	if err != nil {
		t.Fatal(err)
	}
	if ds.ConflictCount != 160 {
		t.Fatalf("冲突层条数应为 160，实为 %d", ds.ConflictCount)
	}
	v2, f2, err := ParseV2(ds.Raw)
	if err != nil {
		t.Fatalf("ParseV2: %v", err)
	}
	v3, f3, err := ParseV3(ds.Raw)
	if err != nil {
		t.Fatalf("ParseV3: %v", err)
	}
	if f2.Header.SchemaVersion != SchemaVersionV3 || f3.Header.SchemaVersion != SchemaVersionV3 {
		t.Fatal("语料文件头必须是 v3")
	}
	mm := CompareInterpretations(v2, v3)
	if len(mm) != 160 {
		t.Fatalf("错位条数应为 160，实为 %d", len(mm))
	}
	if got := float64(len(mm)) / float64(DefaultCorpusSize); got != 0.16 {
		t.Fatalf("错位率应为 0.16，实为 %v", got)
	}
	// 所有错位记录的原始码必须是 {1,2}，且终态判定相反。
	for _, m := range mm {
		if m.RawState != 1 && m.RawState != 2 {
			t.Fatalf("错位记录 raw=%d 不在对调码集合", m.RawState)
		}
		if m.V2Terminal == m.V3Terminal {
			t.Fatalf("记录 %d 两版终态应相反", m.ID)
		}
	}
	// 一致码记录不应出现在错位清单。
	badIdx := map[int]bool{}
	for _, m := range mm {
		badIdx[m.Index] = true
	}
	for i, r := range ds.Records {
		if (r.State == 0 || r.State == 3) && badIdx[i] {
			t.Fatalf("一致码记录 i=%d state=%d 不应被判错位", i, r.State)
		}
	}
}

// TestDecodeWithHeaderDispatchesToV3 验证头部权威分派与 ParseV3 等价。
func TestDecodeWithHeaderDispatchesToV3(t *testing.T) {
	ds, _ := BuildDataset(100, 16)
	byHeader, f, err := DecodeWithHeader(ds.Raw)
	if err != nil {
		t.Fatal(err)
	}
	if f.Header.SchemaVersion != 3 {
		t.Fatalf("头部版本=%d", f.Header.SchemaVersion)
	}
	v3, _, err := ParseV3(ds.Raw)
	if err != nil {
		t.Fatal(err)
	}
	if len(byHeader) != len(v3) {
		t.Fatal("条数不一致")
	}
	for i := range byHeader {
		if byHeader[i].Canonical != v3[i].Canonical {
			t.Fatalf("头部分派第 %d 条与 v3 解码不一致", i)
		}
	}
	// N=100、每百 16 => 16 条错位。
	mm := CompareInterpretations(mustParseV2(t, ds.Raw), byHeader)
	if len(mm) != 16 {
		t.Fatalf("N=100 应错位 16 条，实为 %d", len(mm))
	}
}

// TestUnknownStateCodeErrors 未知状态码必须报错而不是静默解释。
func TestUnknownStateCodeErrors(t *testing.T) {
	raw, err := EncodeFile(SchemaVersionV3, []Record{{ID: 1, State: 99, Metric: 1}})
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := ParseV3(raw); err == nil {
		t.Fatal("未知 state=99 应返回错误")
	}
}

// TestAdapterMatchesHeader 断点纠正适配器输出与头部权威一致。
func TestAdapterMatchesHeader(t *testing.T) {
	ds, _ := BuildDataset(1000, 16)
	adapted, err := CorrectLegacyToHeader(ds.Raw)
	if err != nil {
		t.Fatal(err)
	}
	v3, _, _ := ParseV3(ds.Raw)
	if mm := CompareInterpretations(adapted, v3); len(mm) != 0 {
		t.Fatalf("适配后应零分歧，实为 %d", len(mm))
	}
}

func mustParseV2(t *testing.T, raw []byte) []InterpretedRecord {
	t.Helper()
	recs, _, err := ParseV2(raw)
	if err != nil {
		t.Fatal(err)
	}
	return recs
}
