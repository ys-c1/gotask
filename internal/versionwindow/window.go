package versionwindow

import (
	"errors"
	"fmt"
	"sync"
	"sync/atomic"

	"gotask/internal/dataversion"
)

// BreakEdge 描述版本代际之间一条“语义断点”：相邻版本 From→To 之间
// 某个共享字段的含义发生了不兼容变更（不是加字段式的兼容升级）。
// 版本窗口能否跨这条边并行读同一文件，由它决定，与版本号数字大小无关。
type BreakEdge struct {
	From        int    `json:"from"`
	To          int    `json:"to"`
	Field       string `json:"field"`
	Description string `json:"description"`
}

// DefaultBreakMap 是本题数据格式的语义断点图：v2→v3 的 state 码 1/2 对调。
var DefaultBreakMap = []BreakEdge{
	{
		From: int(SchemaVersionV2), To: int(SchemaVersionV3), Field: "state",
		Description: "v3 重排 state 状态码：raw=1 由“进行中”变为“已成功”，raw=2 反之",
	},
}

// errVersionNotInTrain 头部版本不在受支持版本序列中。
var errVersionNotInTrain = errors.New("versionwindow: 头部版本不在版本序列中")

func dvMajor(v int) dataversion.Version { return dataversion.Version{Major: v} }

// hasBreakBetween 判断相邻代际 a,b（无需顺序）之间是否存在语义断点。
func hasBreakBetween(breaks []BreakEdge, a, b int) (BreakEdge, bool) {
	for _, e := range breaks {
		if (e.From == a && e.To == b) || (e.From == b && e.To == a) {
			return e, true
		}
	}
	return BreakEdge{}, false
}

// SafeSegment 在版本序列 versions 上，求包含头部版本 d 的最大连续区间
// [lo,hi]，使区间内部不跨过任何语义断点。这就是“按数据文件头判断”的
// 版本窗口跨度区间：窗口内的读端必须共享同一套字段含义。
//
// 例：versions=[2,3]、断点 2↔3、d=3 → 左侧边是断点，区间收缩为 [3,3]，
// 跨度 Span=0；若 3→4 是兼容边，则 d=3 可向右扩到 4，区间为 [3,4]。
func SafeSegment(versions []int, breaks []BreakEdge, d int) (lo, hi int, err error) {
	if len(versions) == 0 {
		return 0, 0, fmt.Errorf("%w: 版本序列为空", errVersionNotInTrain)
	}
	idx := -1
	for i, v := range versions {
		if v == d {
			idx = i
			break
		}
	}
	if idx < 0 {
		return 0, 0, fmt.Errorf("%w: header=v%d", errVersionNotInTrain, d)
	}
	loIdx, hiIdx := idx, idx
	for loIdx > 0 {
		a, b := versions[loIdx-1], versions[loIdx]
		if _, broken := hasBreakBetween(breaks, a, b); broken {
			break
		}
		loIdx--
	}
	for hiIdx < len(versions)-1 {
		a, b := versions[hiIdx], versions[hiIdx+1]
		if _, broken := hasBreakBetween(breaks, a, b); broken {
			break
		}
		hiIdx++
	}
	return versions[loIdx], versions[hiIdx], nil
}

// SafeWindow 是推导出的版本窗口答案。
type SafeWindow struct {
	HeaderVersion int                 `json:"header_version"`
	Lo            int                 `json:"lo"`
	Hi            int                 `json:"hi"`
	LoVersion     dataversion.Version `json:"-"`
	HiVersion     dataversion.Version `json:"-"`
	Span          int                 `json:"span"` // Hi-Lo，单位：版本代
	CrossesBreak  bool                `json:"crosses_break"`
	Break         *BreakEdge          `json:"break,omitempty"`
}

// DeriveSafeWindow 用文件头版本与语义断点图推导安全窗口跨度区间。
func DeriveSafeWindow(headerD int, versions []int, breaks []BreakEdge) (SafeWindow, error) {
	lo, hi, err := SafeSegment(versions, breaks, headerD)
	if err != nil {
		return SafeWindow{}, err
	}
	sw := SafeWindow{
		HeaderVersion: headerD,
		Lo:            lo,
		Hi:            hi,
		LoVersion:     dvMajor(lo),
		HiVersion:     dvMajor(hi),
		Span:          hi - lo,
	}
	// 题面事故组合 {v2,v3} 是否跨断点。
	if e, ok := hasBreakBetween(breaks, int(SchemaVersionV2), int(SchemaVersionV3)); ok &&
		headerD == int(SchemaVersionV3) {
		be := e
		sw.CrossesBreak = true
		sw.Break = &be
	}
	return sw, nil
}

// ReaderTask 是一个并行读任务。ParserVersion 是其**实际**使用的解析器版本
// （由运行的解码器决定，锁按它放行）；DeclaredVersion 只是任务声明，
// 可以与实际不符或夸大兼容性，仅用于审计，不能作为窗口依据。
type ReaderTask struct {
	Name            string
	ParserVersion   int
	DeclaredVersion int
	DeclaresCompat  bool
	Parse           func(data []byte) ([]InterpretedRecord, error)
}

// AdmitBySpan 实现候选跨度策略：以文件头版本 D 为锚，只放行与头部版本
// 距离不超过 w 的实际解析器。w=0 即“锁窗紧端”：只放行与文件头同代的
// 读端；w=1 即“宽端/不锁”：v2、v3 两个任务都放行。
//
// 声明版本不参与判定——这正是“只看任务声明不够”的代码化保证。
func AdmitBySpan(tasks []ReaderTask, headerD, w int) (admitted []ReaderTask, blocked []ReaderTask) {
	for _, t := range tasks {
		if absInt(t.ParserVersion-headerD) <= w {
			admitted = append(admitted, t)
		} else {
			blocked = append(blocked, t)
		}
	}
	return admitted, blocked
}

func absInt(x int) int {
	if x < 0 {
		return -x
	}
	return x
}

// TaskRun 是一个读任务的并行执行结果。
type TaskRun struct {
	Task    ReaderTask
	Records []InterpretedRecord
	Err     error
}

// RunParallel 让所有任务在各自 goroutine 中并行读取同一份字节，
// 用 WaitGroup 汇合，并用原子计数记录实测峰值并发数（供并行度核对）。
// 各任务只读取入参字节、使用各自的解码器，无共享可变状态。
func RunParallel(tasks []ReaderTask, data []byte) (runs []TaskRun, peakParallel int32) {
	runs = make([]TaskRun, len(tasks))
	var active, peak int32
	var wg sync.WaitGroup
	for i, t := range tasks {
		wg.Add(1)
		go func(i int, t ReaderTask) {
			defer wg.Done()
			cur := atomic.AddInt32(&active, 1)
			for {
				p := atomic.LoadInt32(&peak)
				if cur <= p || atomic.CompareAndSwapInt32(&peak, p, cur) {
					break
				}
			}
			defer atomic.AddInt32(&active, -1)
			recs, err := t.Parse(data)
			runs[i] = TaskRun{Task: t, Records: recs, Err: err}
		}(i, t)
	}
	wg.Wait()
	return runs, atomic.LoadInt32(&peak)
}

// GroupMisalignment 以文件头权威解码为基准，统计被放行任务中与权威含义
// 不一致的**去重记录条数**（同一条记录被多个旧读端误读只计一次）。
func GroupMisalignment(authority []InterpretedRecord, runs []TaskRun, headerD int) int {
	bad := make(map[int]struct{})
	for _, run := range runs {
		if run.Err != nil || run.Task.ParserVersion == headerD {
			continue
		}
		for _, m := range CompareInterpretations(run.Records, authority) {
			bad[m.Index] = struct{}{}
		}
	}
	return len(bad)
}

// EndpointRow 是跨度区间某一端的核对行：并行度 P 与错位条数 M。
type EndpointRow struct {
	Label               string  `json:"label"`
	Span                int     `json:"span"`
	AdmittedParallelism int     `json:"admitted_parallelism"` // P：被窗口放行并并行执行的读任务数
	PeakConcurrent      int32   `json:"peak_concurrent"`      // 实测 goroutine 峰值
	BlockedTasks        int     `json:"blocked_tasks"`
	MisalignedRecords   int     `json:"misaligned_records"` // M：去重错位记录条数
	MisalignedRate      float64 `json:"misaligned_rate"`
	AdmittedVersions    []int   `json:"admitted_versions"`
}

// EndpointDelta 是宽端相对紧端的差值（宽 − 紧）。
type EndpointDelta struct {
	SpanDiff        int     `json:"span_diff"`
	ParallelismDiff int     `json:"parallelism_diff"`
	MisalignedDiff  int     `json:"misaligned_records_diff"`
	RatePPDiff      float64 `json:"rate_pp_diff"` // 百分点
}

// EndpointCheck 保存跨度两端核对结果与差值。
type EndpointCheck struct {
	TotalRecords int           `json:"total_records"`
	Tight        EndpointRow   `json:"tight_lock_span0"`
	Wide         EndpointRow   `json:"wide_unlocked_span1"`
	Delta        EndpointDelta `json:"delta_wide_minus_tight"`
}

// CheckEndpoints 对题面的两个并行任务（v2 旧读端 + v3 头部权威读端）
// 核对候选跨度带 [0,1] 的两端：
//
//   - 紧端 w=0（锁窗口）：只放行与文件头 v3 同代的任务，P=1，M=0；
//   - 宽端 w=1（不锁/版本窗口无约束）：v2、v3 都放行并真并行，P=2，
//     v2 语义对调导致 M=160（16.0%）。
func CheckEndpoints(data []byte, group []ReaderTask, total int) (*EndpointCheck, error) {
	authority, f, err := DecodeWithHeader(data)
	if err != nil {
		return nil, fmt.Errorf("头部权威解码失败: %w", err)
	}
	headerD := int(f.Header.SchemaVersion)

	build := func(label string, w int) (EndpointRow, error) {
		admitted, blocked := AdmitBySpan(group, headerD, w)
		runs, peak := RunParallel(admitted, data)
		for _, r := range runs {
			if r.Err != nil {
				return EndpointRow{}, fmt.Errorf("任务 %s 解析失败: %w", r.Task.Name, r.Err)
			}
		}
		m := GroupMisalignment(authority, runs, headerD)
		vers := make([]int, 0, len(admitted))
		for _, t := range admitted {
			vers = append(vers, t.ParserVersion)
		}
		row := EndpointRow{
			Label:               label,
			Span:                w,
			AdmittedParallelism: len(admitted),
			PeakConcurrent:      peak,
			BlockedTasks:        len(blocked),
			MisalignedRecords:   m,
			MisalignedRate:      rate(m, total),
			AdmittedVersions:    vers,
		}
		return row, nil
	}

	tight, err := build("锁窗紧端：跨度 0（只放行文件头同版本）", 0)
	if err != nil {
		return nil, err
	}
	wide, err := build("不锁宽端：跨度 1（v2/v3 直接并行，即题面事故配置）", 1)
	if err != nil {
		return nil, err
	}
	return &EndpointCheck{
		TotalRecords: total,
		Tight:        tight,
		Wide:         wide,
		Delta: EndpointDelta{
			SpanDiff:        wide.Span - tight.Span,
			ParallelismDiff: wide.AdmittedParallelism - tight.AdmittedParallelism,
			MisalignedDiff:  wide.MisalignedRecords - tight.MisalignedRecords,
			RatePPDiff:      (wide.MisalignedRate - tight.MisalignedRate) * 100,
		},
	}, nil
}

func rate(part, total int) float64 {
	if total <= 0 {
		return 0
	}
	return float64(part) / float64(total)
}
