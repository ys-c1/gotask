// 任务读取数据前的版本窗口准入。
package dataversion

import "gotask/internal/model"

// 准入结论。
const (
	Admit    = "admit"     // 在窗口内，放行执行
	Reject   = "reject"    // 已登记但超出窗口，拒绝执行
	WaitNext = "wait_next" // 版本查不到，等下一轮再查
)

// Check 是任务读取数据前的版本窗口检查：
//   - 数据版本未在 known 中登记：查不到，等下一轮；
//   - 已登记但不在任务读取区间内：超出窗口，拒绝执行；
//   - 在区间内：放行。
func Check(task Support, data Version, known []Version) (string, error) {
	seen := false
	for _, v := range known {
		if v == data {
			seen = true
			break
		}
	}
	if !seen {
		return WaitNext, model.ErrVersionUnknown
	}
	if !task.Contains(data) {
		return Reject, model.ErrOutsideWindow
	}
	return Admit, nil
}
