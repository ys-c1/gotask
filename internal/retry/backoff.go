package retry

// DelaysFactor 返回退避间隔序列（毫秒）：d_i = base * factor^i，再用 capMS 封顶。
// factor<=0 时按 2 处理（指数退避）；capMS<=0 表示不封顶。
// 与 Delays 的区别仅在于倍率可配；Delays 是 factor=2 的特例。
func DelaysFactor(times, baseMS, factor, capMS int) []int {
	if times <= 0 || baseMS <= 0 {
		return nil
	}
	if factor <= 0 {
		factor = 2
	}
	out := make([]int, 0, times)
	d := baseMS
	for i := 0; i < times; i++ {
		if capMS > 0 && d > capMS {
			d = capMS
		}
		out = append(out, d)
		// 防止 int 溢出：足够大时停在 cap（若有）或一个安全上限。
		if d > (1<<62)/factor {
			d = (1 << 62) - 1
		} else {
			d *= factor
		}
	}
	return out
}

// DelayAt 返回第 attempt 次退避（attempt 从 0 起）的计划时长（毫秒）。
// capMS 为本次实际生效的上限（自适应时每次退避可能不同）。
func DelayAt(attempt, baseMS, factor, capMS int) int {
	if attempt < 0 || baseMS <= 0 {
		return 0
	}
	if factor <= 0 {
		factor = 2
	}
	d := baseMS
	for i := 0; i < attempt; i++ {
		if capMS > 0 && d > capMS {
			d = capMS
		}
		if d > (1<<62)/factor {
			d = (1 << 62) - 1
		} else {
			d *= factor
		}
	}
	if capMS > 0 && d > capMS {
		d = capMS
	}
	return d
}
