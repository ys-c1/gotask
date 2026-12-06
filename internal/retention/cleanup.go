package retention

// CleanReport 是一次对齐清理的结果计数。
type CleanReport struct {
	Now int

	// 热结果清理。
	ResultsScanned  int
	ResultsPurged   int
	FailedProtected int // 已过基础 TTL、但因失败加长仍被保留的失败结果数

	// 日志清理。
	LogsScanned int
	LogsPurged  int

	// 冷层成对清理。
	ColdScanned    int
	ColdPurged     int
	IndexScanned   int
	IndexPurged    int
	FailedColdKept int // 因失败加长而保留的冷对象数
}

// Cleaner 按对齐后的成对策略执行过期清理。
//
// 清理规则（对应清单第三项的修复）：
//   - 每条记录按自身 Status 取有效 TTL：失败任务在所有成对字段上统一加长；
//   - 结果与日志使用同一锚点基准（FinishedAt / Log.At）与同组 TTL，成对到期；
//   - 冷对象与冷索引成对清理，TTL 一致，不会出现「对象删了索引还在」或反之；
//   - 只删除满足 age >= 有效 TTL 的记录，其余一律保留。
type Cleaner struct {
	p       Policy
	results *ResultTable
	logs    *LogStore
	cold    *ColdStore
	index   *ColdIndex
}

// NewCleaner 建清理器；冷存储/索引可为 nil（纯热表场景）。
func NewCleaner(p Policy, results *ResultTable, logs *LogStore, cold *ColdStore, index *ColdIndex) *Cleaner {
	return &Cleaner{p: p, results: results, logs: logs, cold: cold, index: index}
}

// Clean 执行一次完整清理。
func (c *Cleaner) Clean(now int) CleanReport {
	rep := CleanReport{Now: now}
	c.cleanResults(now, &rep)
	c.cleanLogs(now, &rep)
	c.cleanCold(now, &rep)
	c.cleanIndex(now, &rep)
	return rep
}

func (c *Cleaner) cleanResults(now int, rep *CleanReport) {
	if c.results == nil {
		return
	}
	for _, r := range c.results.All() {
		rep.ResultsScanned++
		ttl := c.p.ResultTTL(r.Status)
		if Expired(r.FinishedAt, now, ttl) {
			c.results.Delete(r.RunID)
			rep.ResultsPurged++
			continue
		}
		// 已超过普通 TTL、但失败加长把它保下来：这正是旧逻辑会误清的那批。
		if r.Status == StatusFailed && Expired(r.FinishedAt, now, c.p.ResultHotDays) {
			rep.FailedProtected++
		}
	}
}

func (c *Cleaner) cleanLogs(now int, rep *CleanReport) {
	if c.logs == nil {
		return
	}
	for runID := range c.logs.entries {
		status := StatusSucceeded
		anchorBase := 0
		if r, ok := c.results.Get(runID); ok {
			status = r.Status
			anchorBase = r.FinishedAt
		}
		ttl := c.p.LogTTL(status)
		removed := c.logs.purgeRun(runID, func(e LogEntry) bool {
			rep.LogsScanned++
			// 日志锚点优先用日志自身时间；缺失时退回结果完成时间。
			anchor := e.At
			if anchor == 0 && anchorBase != 0 {
				anchor = anchorBase
			}
			return !Expired(anchor, now, ttl)
		})
		rep.LogsPurged += removed
	}
}

func (c *Cleaner) cleanCold(now int, rep *CleanReport) {
	if c.cold == nil {
		return
	}
	for _, o := range c.cold.All() {
		rep.ColdScanned++
		ttl := c.p.ColdTTL(o.Status)
		if Expired(o.FinishedAt, now, ttl) {
			c.cold.Delete(o.Key)
			rep.ColdPurged++
			continue
		}
		if o.Status == StatusFailed && Expired(o.FinishedAt, now, c.p.ColdResultDays) {
			rep.FailedColdKept++
		}
	}
}

func (c *Cleaner) cleanIndex(now int, rep *CleanReport) {
	if c.index == nil {
		return
	}
	for _, e := range c.index.byDedup {
		rep.IndexScanned++
		ttl := c.p.IndexTTL(e.Status)
		if Expired(e.FinishedAt, now, ttl) {
			c.index.Delete(e.DedupKey)
			rep.IndexPurged++
		}
	}
}

// LegacyCleanReport 是事故旧清理口径的计数。
type LegacyCleanReport struct {
	Now int

	ResultsScanned         int
	ResultsPurged          int // 统一 ResultHotDays（事故值 7），不区分状态
	FailedResultsPurged    int
	SucceededResultsPurged int
	LogsScanned            int
	LogsPurged             int // 统一 LogDays（事故值 30）
}

// CleanLegacy 复现清单第三项的旧逻辑：过期清理不区分失败任务，
// 结果一律按 p.ResultHotDays、日志一律按 p.LogDays 删除，没有失败加长。
// 它只操作热结果表与日志库，不碰冷索引（旧流程的索引本就缺失）。
func CleanLegacy(results *ResultTable, logs *LogStore, p Policy, now int) LegacyCleanReport {
	rep := LegacyCleanReport{Now: now}
	if results != nil {
		for _, r := range results.All() {
			rep.ResultsScanned++
			if Expired(r.FinishedAt, now, p.ResultHotDays) {
				results.Delete(r.RunID)
				rep.ResultsPurged++
				switch r.Status {
				case StatusFailed:
					rep.FailedResultsPurged++
				case StatusSucceeded:
					rep.SucceededResultsPurged++
				}
			}
		}
	}
	if logs != nil {
		for runID := range logs.entries {
			removed := logs.purgeRun(runID, func(e LogEntry) bool {
				rep.LogsScanned++
				return !Expired(e.At, now, p.LogDays)
			})
			rep.LogsPurged += removed
		}
	}
	return rep
}
