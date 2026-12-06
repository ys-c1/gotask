package audit

// GapCase 是一条并排核对脚本：Req 是带操作者/请求号的审计请求，
// Do 是该请求的副作用（真实业务操作或注入故障）。
type GapCase struct {
	Req Request
	Do  func() error
}

// GapReport 是"前置版 vs 后置版"两版并排核对的结果。
type GapReport struct {
	// CorpusSize 是请求总数。
	CorpusSize int `json:"corpus_size"`
	// FailureCount 是副作用返回错误（事务失败/回滚/非法请求）的条数。
	FailureCount int `json:"failure_count"`

	// PreLogged 是前置版（O-1：先写审计再执行）落盘的前置记录条数。
	PreLogged int `json:"pre_logged"`
	// PostLogged 是后置版（现状：先执行、事务之后、仅成功路径写审计）的条数。
	PostLogged int `json:"post_logged"`
	// MissingInPost 是顺序颠倒时缺失的审计条数。
	MissingInPost int `json:"missing_in_post"`
	// GapRatio 是缺失占比 = MissingInPost / CorpusSize。
	GapRatio float64 `json:"gap_ratio"`

	// MissingRequestIDs 是后置版丢掉的请求号清单（按语料顺序）。
	MissingRequestIDs []string `json:"missing_request_ids"`
	// FailedRequestIDs 是副作用失败的请求号清单。
	FailedRequestIDs []string `json:"failed_request_ids"`

	// PreOrderTrace 记录前置版每条请求的事件顺序（audit 先于 op）。
	PreOrderTrace []string `json:"pre_order_trace"`
}

// CompareGap 用同一套语料分别跑两种写入顺序并核对缺口。
//
// build 每次调用都返回一套全新的 GapCase：因为语料中的副作用可能
// 共享可变状态（例如配额表），两版必须各自从初始状态起跑，避免
// 前一版的状态污染后一版的失败分布。
//
//	前置版：Recorder.AuditBefore 先持久化 request 记录，再执行 Do；
//	        Do 失败不影响已落盘的审计。
//	后置版：先执行 Do；仅当 Do 返回 nil（成功）才在"事务之后"补一条
//	        审计——这正是被审计指出的实现顺序。
func CompareGap(build func() []GapCase) GapReport {
	// ---- 前置版（合规顺序 O-1）----
	preCases := build()
	preSink := NewMemorySink()
	rec := New(preSink)
	trace := make([]string, 0, len(preCases)*2)
	for _, c := range preCases {
		if _, err := rec.AuditBefore(c.Req); err != nil {
			// 语料身份完整且内存槽不会失败；出现即说明核对工具本身有误。
			panic(err)
		}
		trace = append(trace, "audit:"+c.Req.RequestID)
		_ = c.Do()
		trace = append(trace, "op:"+c.Req.RequestID)
	}
	preLogged := preSink.CountPhase(PhaseRequest)

	// ---- 后置版（顺序颠倒的现状）----
	postCases := build()
	postSink := NewMemorySink()
	var seq int64
	report := GapReport{
		CorpusSize: len(postCases),
		PreLogged:  preLogged,
	}
	for _, c := range postCases {
		opErr := c.Do()
		if opErr != nil {
			// 失败路径：审计写入点在事务之后且只挂在成功路径上，日志缺失。
			report.FailureCount++
			report.FailedRequestIDs = append(report.FailedRequestIDs, c.Req.RequestID)
			report.MissingRequestIDs = append(report.MissingRequestIDs, c.Req.RequestID)
			continue
		}
		seq++
		_ = postSink.Append(&Record{
			Seq:       seq,
			RequestID: c.Req.RequestID,
			Operator:  c.Req.Operator,
			Action:    c.Req.Action,
			Resource:  c.Req.Resource,
			Phase:     PhaseRequest,
			AtMS:      0,
			Result:    "success",
		})
		report.PostLogged++
	}

	report.MissingInPost = report.CorpusSize - report.PostLogged
	if report.CorpusSize > 0 {
		report.GapRatio = float64(report.MissingInPost) / float64(report.CorpusSize)
	}
	report.PreOrderTrace = trace
	return report
}
