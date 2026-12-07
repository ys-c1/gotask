// 单向与双向兼容两版的回滚模拟。
package dataversion

// RollbackCase 是一次回滚事件：数据按 DataWritten 版本写入，服务从 Cur 回退到 Target。
type RollbackCase struct {
	Name        string
	Cur         Version
	Target      Version
	DataWritten Version
}

// RollbackReport 是一组回滚事件的统计。
type RollbackReport struct {
	Total           int
	OneWayBlocked   int
	TwoWayBlocked   int
	OneWayBlockRate float64
	TwoWayBlockRate float64
	OneWayFailures  []string
	TwoWayFailures  []string
}

// Simulate 把单向与双向兼容两版摊开，对同一组回滚事件分别判定。
//
// 单向（现状）：旧版任务读高版本数据一律失败，即 Target.Minor < DataWritten.Minor 即受阻。
// 双向：Target 必须在回滚窗口内，且 Target 依赖的字段在回滚点仍未被物理删除；
//
//	字段提前删除（PurgedTooEarly）同样记为受阻。
func Simulate(w RollbackWindow, reg *Registry, cases []RollbackCase) RollbackReport {
	r := RollbackReport{Total: len(cases)}
	for _, c := range cases {
		// 单向：只看版本高低。
		if c.DataWritten.Major != c.Target.Major || c.Target.Minor < c.DataWritten.Minor {
			r.OneWayBlocked++
			r.OneWayFailures = append(r.OneWayFailures, c.Name)
		}
		// 双向：先看窗口，再看保留字段。
		blocked := false
		if !Rollbackable(c.Cur, w, c.Target) {
			blocked = true
		} else if reg != nil {
			retained, err := reg.RetainedFor(c.Target)
			if err != nil {
				blocked = true
			} else {
				for _, f := range retained {
					if PurgedTooEarly(f, c.Cur, c.Target) {
						blocked = true
						break
					}
				}
			}
		}
		if blocked {
			r.TwoWayBlocked++
			r.TwoWayFailures = append(r.TwoWayFailures, c.Name)
		}
	}
	if r.Total > 0 {
		r.OneWayBlockRate = float64(r.OneWayBlocked) / float64(r.Total)
		r.TwoWayBlockRate = float64(r.TwoWayBlocked) / float64(r.Total)
	}
	return r
}
