// Package schedule 算错过的轮次与补跑数量。
package schedule

import "gotask/internal/model"

// Missed 返回从上次执行到现在的轮次数。
func Missed(lastRun, now, every int) int {
	if every <= 0 || now <= lastRun {
		return 0
	}
	return (now - lastRun) / every
}

// Plan 按策略决定实际补跑几轮：不补跑返回零，补跑受上限约束。
func Plan(p model.Plan, lastRun, now int) int {
	m := Missed(lastRun, now, p.Every)
	if !p.Catch {
		if m > 0 {
			return 1
		}
		return 0
	}
	if p.MaxRun > 0 && m > p.MaxRun {
		return p.MaxRun
	}
	return m
}

// NextAt 返回下一次触发时刻，供调度器登记。
func NextAt(lastRun, every int) int {
	if every <= 0 {
		return lastRun
	}
	return lastRun + every
}
