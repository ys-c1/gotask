package progress

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"gotask/internal/backfill"
	"gotask/internal/dataversion"
)

func rec(batch string, r backfill.Range, st State) Record {
	return Record{
		Schema: CurrentSchema, Batch: batch,
		From: r.From, To: r.To, State: st,
		Data:      dataversion.Version{Major: 1, Minor: 0},
		UpdatedAt: 1,
	}
}

func testPlan(t *testing.T) *backfill.Plan {
	t.Helper()
	p, err := backfill.NewPlan(10, 4)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func TestValidateEveryFieldIsRequired(t *testing.T) {
	good := rec("b1", backfill.Range{From: 0, To: 3}, Done)
	good.Cursor = 0
	if err := good.Validate(); err != nil {
		t.Fatalf("合法记录不应报错：%v", err)
	}
	cases := []struct {
		name string
		mut  func(*Record)
		want error
	}{
		{"缺 Schema", func(r *Record) { r.Schema = dataversion.Version{} }, ErrNoSchema},
		{"缺 Batch", func(r *Record) { r.Batch = "" }, ErrNoBatch},
		{"缺 From", func(r *Record) { r.From = -1 }, ErrBadRange},
		{"To 小于 From", func(r *Record) { r.To = r.From - 1 }, ErrBadRange},
		{"缺 State", func(r *Record) { r.State = "" }, ErrBadState},
		{"缺 Data", func(r *Record) { r.Data = dataversion.Version{} }, ErrNoDataVersion},
		{"负重试次数", func(r *Record) { r.Attempts = -1 }, ErrBadAttempts},
		{"游标越界", func(r *Record) { r.Cursor = r.Span() + 1 }, ErrBadCursor},
	}
	for _, c := range cases {
		bad := good
		c.mut(&bad)
		err := bad.Validate()
		if err == nil || !errors.Is(err, c.want) {
			t.Errorf("%s：应返回 %v，实为 %v", c.name, c.want, err)
		}
	}
}

func TestPutRejectsInvalidRecord(t *testing.T) {
	tab := NewTable()
	if err := tab.Put(Record{Batch: "b", From: 0, To: 3, State: Done}); err == nil {
		t.Fatal("缺字段的记录应被拒绝")
	}
	if tab.Len() != 0 {
		t.Fatal("非法记录不应入表")
	}
}

func TestCompletedOnlySameBatchAndData(t *testing.T) {
	tab := NewTable()
	other := dataversion.Version{Major: 1, Minor: 1}
	_ = tab.Put(rec("b1", backfill.Range{From: 0, To: 3}, Done))
	_ = tab.Put(rec("b1", backfill.Range{From: 4, To: 7}, Failed))
	_ = tab.Put(rec("b2", backfill.Range{From: 0, To: 3}, Done))
	r := rec("b1", backfill.Range{From: 8, To: 9}, Done)
	r.Data = other
	_ = tab.Put(r)

	got := tab.Completed("b1", dataversion.Version{Major: 1, Minor: 0})
	if len(got) != 1 || got[0] != (backfill.Range{From: 0, To: 3}) {
		t.Fatalf("只应返回同批次、done、数据版本一致的片：%v", got)
	}
	got = tab.Completed("b1", other)
	if len(got) != 1 || got[0].From != 8 {
		t.Fatalf("数据版本切换后只应信任新版本记录：%v", got)
	}
}

func TestResumeCutsAtCursor(t *testing.T) {
	tab := NewTable()
	p := testPlan(t) // [0,3] [4,7] [8,9]
	_ = tab.Put(rec("b", backfill.Range{From: 0, To: 3}, Done))
	r := rec("b", backfill.Range{From: 4, To: 7}, Running)
	r.Cursor = 2
	_ = tab.Put(r)

	res := tab.Resume(p, "b", dataversion.Version{Major: 1, Minor: 0})
	if !res.Skip[backfill.Range{From: 0, To: 3}] {
		t.Fatalf("完成片应跳过：%+v", res.Skip)
	}
	if len(res.Parts) != 2 || res.Parts[0].Shard.From != 4 || res.Parts[0].Offset != 2 || res.Parts[0].Count != 2 {
		t.Fatalf("running 片应从游标继续：%+v", res.Parts)
	}
	if res.Parts[1].Shard.From != 8 || res.Parts[1].Offset != 0 || res.Parts[1].Count != 2 {
		t.Fatalf("缺失片应整片重跑：%+v", res.Parts[1])
	}
	if res.Skipped != 6 || res.Work != 4 {
		t.Fatalf("跳过/待处理单元不对：%d %d", res.Skipped, res.Work)
	}
	if len(res.Rechecked) != 1 || res.Rechecked[0].From != 8 {
		t.Fatalf("重新核验的片不对：%v", res.Rechecked)
	}
}

func TestResumeRejectsVersionMismatch(t *testing.T) {
	tab := NewTable()
	p := testPlan(t)
	for _, r := range p.Chunks() {
		_ = tab.Put(rec("b", r, Done))
	}
	res := tab.Resume(p, "b", dataversion.Version{Major: 1, Minor: 1})
	if len(res.Skip) != 0 || res.Work != 10 {
		t.Fatalf("数据版本不符应全部重跑：%+v", res)
	}

	// 旧代码写下的低次版本可以沿用。
	res = tab.Resume(p, "b", dataversion.Version{Major: 1, Minor: 0})
	if len(res.Skip) != 3 || res.Work != 0 {
		t.Fatalf("数据版本一致应全部跳过：%+v", res)
	}
}

func TestResumeFailedShardRerun(t *testing.T) {
	tab := NewTable()
	p := testPlan(t)
	_ = tab.Put(rec("b", backfill.Range{From: 0, To: 3}, Failed))
	_ = tab.Put(rec("b", backfill.Range{From: 4, To: 7}, Done))
	res := tab.Resume(p, "b", dataversion.Version{Major: 1, Minor: 0})
	if res.Parts[0].Shard.From != 0 || res.Parts[0].Count != 4 {
		t.Fatalf("失败片应整片重跑：%+v", res.Parts[0])
	}
	if !res.Skip[backfill.Range{From: 4, To: 7}] {
		t.Fatalf("完成片应跳过：%+v", res.Skip)
	}
}

func TestSaveLoadRoundTrip(t *testing.T) {
	tab := NewTable()
	_ = tab.Put(rec("b", backfill.Range{From: 0, To: 3}, Done))
	r := rec("b", backfill.Range{From: 4, To: 7}, Running)
	r.Cursor = 3
	_ = tab.Put(r)

	path := filepath.Join(t.TempDir(), "progress.json")
	if err := tab.Save(path); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(path + ".tmp"); !os.IsNotExist(err) {
		t.Fatal("临时文件应已重命名")
	}
	got, rep, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if rep.State != StateCurrent || rep.InFile != 2 || rep.Skipped != 0 {
		t.Fatalf("读盘报告不对：%+v", rep)
	}
	if got.Len() != 2 {
		t.Fatalf("记录数不对：%d", got.Len())
	}
	back, ok := got.Get("b", backfill.Range{From: 4, To: 7})
	if !ok || back.Cursor != 3 || back.State != Running {
		t.Fatalf("记录内容丢失：%+v", back)
	}
}

func TestDecodeVersionRecognition(t *testing.T) {
	write := func(schema dataversion.Version, records ...Record) []byte {
		snap := Snapshot{Schema: schema, Records: records}
		data, err := json.Marshal(snap)
		if err != nil {
			t.Fatal(err)
		}
		return data
	}
	goodRec := func(schema dataversion.Version) Record {
		r := rec("b", backfill.Range{From: 0, To: 3}, Done)
		r.Schema = schema
		return r
	}
	current := CurrentSchema
	cases := []struct {
		name   string
		data   []byte
		state  LoadState
		usable bool
		loaded int
	}{
		{"当前版本", write(current, goodRec(current)), StateCurrent, true, 1},
		{"旧次版本", write(dataversion.Version{Major: current.Major, Minor: current.Minor - 1}, goodRec(dataversion.Version{Major: current.Major, Minor: current.Minor - 1})), StateLegacy, true, 1},
		{"未来次版本", write(dataversion.Version{Major: current.Major, Minor: current.Minor + 1}, goodRec(dataversion.Version{Major: current.Major, Minor: current.Minor + 1})), StateFuture, false, 0},
		{"主版本不同", write(dataversion.Version{Major: current.Major + 1}, goodRec(dataversion.Version{Major: current.Major + 1})), StateIncompatible, false, 0},
		{"无版本号", write(dataversion.Version{}, goodRec(dataversion.Version{})), StateUnknown, false, 0},
	}
	for _, c := range cases {
		tab, rep, err := DecodeAt(c.data, current)
		if err != nil {
			t.Fatalf("%s：%v", c.name, err)
		}
		if rep.State != c.state || rep.Usable() != c.usable || rep.Loaded() != c.loaded {
			t.Errorf("%s：state=%v usable=%v loaded=%d，期望 %v %v %d",
				c.name, rep.State, rep.Usable(), rep.Loaded(), c.state, c.usable, c.loaded)
		}
		if c.usable && tab.Len() != 1 {
			t.Errorf("%s：可用版本应载入记录", c.name)
		}
		if !c.usable && tab.Len() != 0 {
			t.Errorf("%s：不可用版本不应载入记录", c.name)
		}
	}
}

func TestLegacyRecordInheritsHeaderVersion(t *testing.T) {
	// 模拟只写文件头、记录内没有 schema 的旧格式。
	old := dataversion.Version{Major: CurrentSchema.Major, Minor: CurrentSchema.Minor - 1}
	r := rec("b", backfill.Range{From: 0, To: 3}, Done)
	r.Schema = dataversion.Version{}
	data, _ := json.Marshal(Snapshot{Schema: old, Records: []Record{r}})
	tab, rep, err := DecodeAt(data, CurrentSchema)
	if err != nil {
		t.Fatal(err)
	}
	if rep.State != StateLegacy || tab.Len() != 1 {
		t.Fatalf("旧格式应可读出并继承文件头版本：%+v", rep)
	}
}

func TestCleanupByBatchAndTime(t *testing.T) {
	tab := NewTable()
	for i, b := range []string{"b1", "b2", "b3"} {
		for _, r := range testPlan(t).Chunks() {
			x := rec(b, r, Done)
			x.UpdatedAt = int64(i + 1)
			_ = tab.Put(x)
		}
	}
	if tab.Len() != 9 {
		t.Fatalf("应有 9 行：%d", tab.Len())
	}
	if n := tab.DeleteBatch("b2"); n != 3 {
		t.Fatalf("按批删除应删 3 行：%d", n)
	}
	if tab.Len() != 6 || len(tab.Batches()) != 2 {
		t.Fatalf("批次数不对：%d %v", tab.Len(), tab.Batches())
	}
	if n := tab.PruneBefore(3); n != 3 {
		t.Fatalf("按时间清理应删 3 行：%d", n)
	}
	if tab.Len() != 3 {
		t.Fatalf("剩余行数不对：%d", tab.Len())
	}
}
