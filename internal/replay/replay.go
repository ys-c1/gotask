// Package replay 用确定性模拟复算“进度落地 / 不落地”的重复回填占比，
// 以及落地记录每少一个字段时，重启要多花多少工作量和时间。
//
// 口径说明（报告与测试都依赖这些约定）：
//   - Total 个工作单元，按 Chunk 切分片；
//   - 第一轮跑到 CrashAt 处崩溃，之前的工作单元均已成功处理；
//   - 每个工作单元的处理耗时 UnitMS 毫秒，用于把工作量折算成运行时间；
//   - “重复回填”指第二轮重新处理了第一轮已经成功处理过的工作单元；
//   - 模拟里每个分片的重试预算独立，AttemptsUsed 表示崩溃分片已消耗的重试次数，
//     退避等待按 internal/retry 的序列累加。
//
// 这些数字是模拟时钟，不是生产压测；换生产参数时直接替换 Scenario 即可。
package replay

import (
	"encoding/json"
	"fmt"
	"sort"

	"gotask/internal/dataversion"
	"gotask/internal/progress"
	"gotask/internal/retry"
)

// Scenario 是一次回填运行的参数。
type Scenario struct {
	Total        int // 工作单元总数
	Chunk        int // 每个分片的单元数
	CrashAt      int // 崩溃点：第 CrashAt 个单元失败，此前单元成功
	UnitMS       int // 每单元处理耗时（毫秒）
	AttemptsUsed int // 崩溃时当前分片已消耗的重试次数
	RetryTimes   int
	BaseMS       int
	CapMS        int
}

// DefaultScenario 描述“六成处崩溃”的默认现场。
func DefaultScenario() Scenario {
	return Scenario{
		Total:        10000,
		Chunk:        100,
		CrashAt:      6050, // 第 61 个分片第 50 单元失败，此前 6050 个单元已成功
		UnitMS:       10,
		AttemptsUsed: 3,
		RetryTimes:   3,
		BaseMS:       200,
		CapMS:        5000,
	}
}

// Fields 表示进度记录里实际存了哪些字段。
type Fields struct {
	Schema    bool
	Batch     bool
	Shard     bool
	State     bool
	Data      bool
	Cursor    bool
	Attempts  bool
	UpdatedAt bool
}

// FullFields 是推荐的完整字段集。
func FullFields() Fields {
	return Fields{Schema: true, Batch: true, Shard: true, State: true, Data: true, Cursor: true, Attempts: true, UpdatedAt: true}
}

// Result 是一轮“崩溃 + 重启”的统计。
type Result struct {
	Name           string  // 变体名
	FirstWork      int     // 第一轮实际处理单元
	SecondWork     int     // 第二轮实际处理单元
	Duplicate      int     // 第二轮中重复处理的单元
	DuplicateRatio float64 // 重复单元占两轮实际处理量的比例（重复量/(第一轮+第二轮)）
	TwoPassShare   float64 // 重复单元占两轮名义总量的比例（重复量/(2×Total)）
	ExtraWork      int     // 相对理想续跑（从崩溃点继续）多处理的单元
	DurationMS     int     // 第二轮耗时（含重试退避），模拟时钟
	Rows           int     // 每个批次写入的进度行数
	Note           string  // 清理/版本等额外影响
}

// FailedShard 返回崩溃点所在分片的起始偏移。
func (s Scenario) FailedShard() int { return (s.Completed() / s.span()) * s.span() }

// Completed 返回崩溃前已成功处理的单元数。
func (s Scenario) Completed() int {
	if s.CrashAt < 0 || s.CrashAt > s.Total {
		return 0
	}
	return s.CrashAt
}

func (s Scenario) span() int { return maxOne(s.Chunk) }

func maxOne(n int) int {
	if n <= 0 {
		return 1
	}
	return n
}

// IdealSecondWork 是理论最优续跑：从崩溃点继续。
func (s Scenario) IdealSecondWork() int { return s.Total - s.Completed() }

// Estimate 只折算耗时，不改变记录。
func (s Scenario) Estimate(work int) int { return work * s.UnitMS }

// Run 按字段集模拟第一轮落盘与第二轮续跑。
func (s Scenario) Run(name string, f Fields) Result {
	span := s.span()
	completed := s.Completed()

	// 能定位到“本批次的某个分片”：缺任一项都读不出可用的行，只能整批重来。
	identifiable := f.Schema && f.Batch && f.Shard && f.State
	// 能跳过已完成分片：还必须知道输入数据版本，否则无法确认旧结果仍然有效。
	reusable := identifiable && f.Data

	start, second := 0, s.Total
	duplicate := completed // 未落地时，崩溃前成功的单元全部重做

	if reusable {
		start = s.FailedShard() // 分片粒度的断点
		if f.Cursor {
			start = completed // 游标粒度的断点
		}
		second = s.Total - start
		duplicate = completed - start
	}

	duration := s.Estimate(second)

	// 重试次数没有落盘时，重启后预算被重置，崩溃分片会再消耗一遍。
	if reusable && !f.Attempts && s.AttemptsUsed > 0 {
		retryWork := s.AttemptsUsed * span
		second += retryWork
		duplicate += retryWork
		duration += s.Estimate(retryWork)
		delays := retry.Delays(s.RetryTimes, s.BaseMS, s.CapMS)
		for i := 0; i < s.AttemptsUsed && i < len(delays); i++ {
			duration += delays[i]
		}
	}

	r := Result{
		Name:       name,
		FirstWork:  completed,
		SecondWork: second,
		Duplicate:  duplicate,
		DurationMS: duration,
		ExtraWork:  second - s.IdealSecondWork(),
	}
	if identifiable {
		r.Rows = s.Shards()
	}
	switch {
	case !f.Schema:
		r.Note = "缺格式版本，无法确认记录可读，整批重跑"
	case !f.Batch:
		r.Note = "缺批次号，无法隔离本批次进度，整批重跑"
	case !f.Shard:
		r.Note = "缺分片区间，无法定位断点，整批重跑"
	case !f.State:
		r.Note = "缺状态，无法区分完成与半途，整批重跑"
	case !f.Data:
		r.Note = "缺数据版本，无法确认旧结果仍有效，整批重跑"
	case !f.Cursor:
		r.Note = "只能按分片续跑，崩溃分片整段重做"
	}
	if identifiable && !f.UpdatedAt {
		r.Note = appendNote(r.Note, "缺时间戳，无法按时间清理，行数随批次线性增长")
	}
	total := r.FirstWork + r.SecondWork
	if total > 0 {
		r.DuplicateRatio = float64(r.Duplicate) / float64(total)
	}
	if s.Total > 0 {
		r.TwoPassShare = float64(r.Duplicate) / float64(2*s.Total)
	}
	return r
}

func appendNote(old, add string) string {
	if old == "" {
		return add
	}
	return old + "；" + add
}

// Chronic 模拟“反复重启”的累计代价：每次推进 restartEvery 个单元就崩溃一次，
// 最多尝试 maxRuns 次。返回累计实际处理单元、重复单元、最终保留的进度和是否跑完。
//
// 无落地时每次重启都从 0 开始，进度永远停在原地；
// 按分片落地时每个分片至多多做一遍，总量不超过 2×Total。
func (s Scenario) Chronic(restartEvery, maxRuns int, f Fields) (work, duplicate, done int, finished bool) {
	if restartEvery <= 0 || maxRuns <= 0 || s.Total <= 0 {
		return 0, 0, 0, false
	}
	span := s.span()
	reusable := f.Schema && f.Batch && f.Shard && f.State && f.Data

	for run := 0; run < maxRuns; run++ {
		startAt := 0
		if reusable {
			startAt = (done / span) * span
			if f.Cursor {
				startAt = done
			}
		}
		crash := startAt + restartEvery
		if crash >= s.Total {
			// 最后一段跑完。
			work += s.Total - startAt
			done = s.Total
			finished = true
			break
		}
		work += crash - startAt
		if reusable {
			done = crash
			if !f.Cursor {
				// 游标不落盘，崩溃分片内已完成的单元在重启后不可见，
				// 但该分片之前的已完成分片仍然有效。
				done = (crash / span) * span
			}
		}
	}
	duplicate = work - done
	return work, duplicate, done, finished
}

func (s Scenario) Shards() int {
	span := s.span()
	return (s.Total + span - 1) / span
}

// Compare 并排比较无落地、仅分片完成态、分片+游标三种落地粒度。
func (s Scenario) Compare() []Result {
	return []Result{
		s.Run("无落地（每次重启从头跑）", Fields{}),
		s.Run("按分片落地（完成态+重试次数）", Fields{Schema: true, Batch: true, Shard: true, State: true, Data: true, Attempts: true, UpdatedAt: true}),
		s.Run("按分片+游标落地", FullFields()),
	}
}

// Ablation 逐个去掉字段，返回相对完整字段集多付出的工作量与时间。
func (s Scenario) Ablation() []Result {
	base := FullFields()
	variants := []struct {
		name string
		f    Fields
	}{
		{"完整字段集（基线）", base},
		{"缺 Cursor", with(base, func(f *Fields) { f.Cursor = false })},
		{"缺 Attempts", with(base, func(f *Fields) { f.Attempts = false })},
		{"缺 Data 版本", with(base, func(f *Fields) { f.Data = false })},
		{"缺 State", with(base, func(f *Fields) { f.State = false })},
		{"缺 Shard 区间", with(base, func(f *Fields) { f.Shard = false })},
		{"缺 Batch", with(base, func(f *Fields) { f.Batch = false })},
		{"缺 Schema", with(base, func(f *Fields) { f.Schema = false })},
		{"缺 UpdatedAt", with(base, func(f *Fields) { f.UpdatedAt = false })},
	}
	out := make([]Result, 0, len(variants))
	for _, v := range variants {
		out = append(out, s.Run(v.name, v.f))
	}
	return out
}

// Sensitivity 让崩溃点在 30%~75% 之间移动，展示无落地与按分片落地两种方案
// 的重复回填比例。重复占比 = 第二轮重复处理的单元 / 两轮总处理单元。
func (s Scenario) Sensitivity(fractions []float64) []Result {
	var out []Result
	for _, frac := range fractions {
		sc := s
		sc.CrashAt = int(float64(s.Total) * frac)
		none := sc.Run("无落地", Fields{})
		shard := sc.Run("按分片", Fields{Schema: true, Batch: true, Shard: true, State: true, Data: true, Attempts: true, UpdatedAt: true})
		full := sc.Run("按分片+游标", FullFields())
		out = append(out, Result{
			Name:           fmt.Sprintf("%.0f%% 处崩溃", frac*100),
			DuplicateRatio: none.DuplicateRatio,
			TwoPassShare:   none.TwoPassShare,
			SecondWork:     none.SecondWork,
			Duplicate:      none.Duplicate,
			Note: fmt.Sprintf("按分片 %.2f%%，按分片+游标 %.2f%%；第二轮工作量 %d→%d",
				shard.DuplicateRatio*100, full.DuplicateRatio*100, none.SecondWork, shard.SecondWork),
		})
	}
	return out
}

func with(f Fields, fn func(*Fields)) Fields {
	fn(&f)
	return f
}

// CleanupReport 描述进度表随批次增长与两种清理方式的效果。
type CleanupReport struct {
	Batches    int
	ShardsPer  int
	RowsBefore int
	RowsOne    int // 删除一个批次后
	RowsOld    int // 再按时间清理旧批次后
}

// CleanupDemo 构造 Batches 个批次的进度表，演示按批次与按时间清理。
func CleanupDemo(batches, shardsPer int) CleanupReport {
	rep := CleanupReport{Batches: batches, ShardsPer: shardsPer}
	if batches <= 0 || shardsPer <= 0 {
		return rep
	}
	t := progress.NewTable()
	for b := 0; b < batches; b++ {
		for s := 0; s < shardsPer; s++ {
			_ = t.Put(progress.Record{
				Schema:    progress.CurrentSchema,
				Batch:     batchName(b),
				From:      s * 100,
				To:        s*100 + 99,
				State:     progress.Done,
				Data:      dataversion.Version{Major: 1, Minor: 0},
				Attempts:  0,
				Cursor:    100,
				UpdatedAt: int64(b),
			})
		}
	}
	rep.RowsBefore = t.Len()
	rep.RowsOne = rep.RowsBefore - t.DeleteBatch(batchName(0))
	// 保留最近两个批次，更早的全部按时间清理。
	rep.RowsOld = t.Len() - t.PruneBefore(int64(batches-2))
	return rep
}

func batchName(i int) string {
	const alphabet = "abcdefghijklmnopqrstuvwxyz"
	return string(alphabet[i%len(alphabet)]) + "-batch"
}

// VersionCase 是代码升级后读旧进度的一次判定。
type VersionCase struct {
	Written string
	Reader  string
	State   string
	Usable  bool
	Records int
	Skipped int
	Action  string
}

// VersionCheck 演示不同落盘版本在当前代码下的识别结果。
func VersionCheck(written, current dataversion.Version) VersionCase {
	// 复用 progress 的解码逻辑，保证文档与实现同源。
	// 手工构造文件头，模拟“旧代码写下的、头部版本为 written 的进度文件”。
	data, _ := json.Marshal(progress.Snapshot{
		Schema: written,
		Records: []progress.Record{{
			Schema: written, Batch: "b-1", From: 0, To: 99,
			State: progress.Done, Data: dataversion.Version{Major: 1, Minor: 0},
			Attempts: 1, Cursor: 100, UpdatedAt: 1,
		}},
	})
	_, rep, _ := progress.DecodeAt(data, current)
	tc := VersionCase{Written: written.String(), Reader: current.String(), State: rep.State.String(), Usable: rep.Usable(), Records: rep.Loaded(), Skipped: rep.Skipped}
	switch rep.State {
	case progress.StateCurrent, progress.StateLegacy:
		tc.Action = "沿用可用进度"
	default:
		tc.Action = "不信任，整批重跑"
	}
	return tc
}

// VersionMatrix 返回当前代码读取不同版本进度文件的判定矩阵。
func VersionMatrix() []VersionCase {
	current := progress.CurrentSchema
	return []VersionCase{
		VersionCheck(dataversion.Version{Major: current.Major, Minor: current.Minor}, current),
		VersionCheck(dataversion.Version{Major: current.Major, Minor: current.Minor + 1}, current),
		VersionCheck(dataversion.Version{Major: current.Major, Minor: current.Minor + 2}, current),
		VersionCheck(dataversion.Version{Major: current.Major + 1, Minor: 0}, current),
		VersionCheck(dataversion.Version{}, current),
	}
}

// SortedVersions 把版本列表排好序，供展示。
func SortedVersions(vs []dataversion.Version) []dataversion.Version {
	out := append([]dataversion.Version(nil), vs...)
	sort.Slice(out, func(i, j int) bool { return dataversion.Compare(out[i], out[j]) < 0 })
	return out
}
