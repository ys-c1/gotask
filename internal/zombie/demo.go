package zombie

import (
	"fmt"
	"strings"
)

// rescueJob 是演示用的固定任务 ID。
const rescueJob = "demo-job"

// runRescueScript 用同一条“假死但心跳照发”的故障轨迹驱动指定模式，
// 返回逐拍记录。时间线固定：
//
//	t=0   派发 worker-A，两信号初始化为 0
//	t=10..100 每 10s 一次心跳（假死进程的心跳协程仍活着）
//	t=20  最后一次进度上报 seq=1，此后任务再无推进
//	t=100/110/120/130 四轮扫描
//
// 双信号版应在 t=120 suspect、t=130 确认 zombie 并自动重派，随后救活；
// 单心跳版四轮全部 alive，任务永远卡死。
func runRescueScript(mode Mode, label string) []string {
	p := DefaultPolicy()
	r, err := NewRegistry(NewMemStore(), p, mode, nil)
	if err != nil {
		panic(err)
	}
	var lines []string
	lines = append(lines, fmt.Sprintf("[%s] 任务 %s：t=0 派给 worker-A；心跳每 10s 一次（持续到 t=100）；最后进度 t=20 seq=1",
		label, rescueJob))

	if _, err := r.Enqueue(rescueJob, 0); err != nil {
		panic(err)
	}
	if _, err := r.Dispatch(rescueJob, "worker-A", 0); err != nil {
		panic(err)
	}
	for t := 10; t <= 100; t += p.ScanEvery {
		if err := r.Heartbeat(rescueJob, t); err != nil {
			panic(err)
		}
	}
	if err := r.ReportProgress(rescueJob, 20, 1); err != nil {
		panic(err)
	}

	for _, now := range []int{100, 110, 120, 130} {
		vs, st, err := r.Scan(now)
		if err != nil {
			panic(err)
		}
		if len(vs) != 1 {
			panic(fmt.Sprintf("期望 1 条判定，实为 %d", len(vs)))
		}
		v := vs[0]
		reason := "-"
		if len(v.Reasons) > 0 {
			reason = "[" + strings.Join(v.Reasons, ",") + "]"
		}
		lines = append(lines, fmt.Sprintf(
			"  scan t=%d: verdict=%-7s hb_age=%3d pg_age=%3d streak=%d reasons=%s",
			now, v.Kind, v.Signals.HeartbeatAge, v.Signals.ProgressAge, v.Signals.BadStreak, reason))
		if v.IsZombie() {
			tk, _ := r.Get(rescueJob)
			lines = append(lines, fmt.Sprintf(
				"    -> 确认僵尸，同轮自动重派：attempt=%d worker=%s reassigns=%d，两信号时间重置 t=%d（本轮重派计数=%d，dead=%d）",
				tk.Attempt, tk.Worker, tk.Reassigns, tk.LastProgressAt, st.Reassigned, st.Dead))
		}
	}

	tk, _ := r.Get(rescueJob)
	if mode == ModeDualSignal && tk.State == StateRunning && tk.Attempt == 2 {
		if err := r.ReportProgress(rescueJob, 140, 1); err != nil {
			panic(err)
		}
		if err := r.Complete(rescueJob, 150); err != nil {
			panic(err)
		}
		done, _ := r.Get(rescueJob)
		lines = append(lines, "  t=140 新 worker 上报进度 seq=1；t=150 任务完成")
		lines = append(lines, fmt.Sprintf("  结果：state=%s attempt=%d reassigns=%d —— 僵尸被自动重派并救活，全程误杀 0、漏判 0",
			done.State, done.Attempt, done.Reassigns))
	} else {
		lines = append(lines, fmt.Sprintf(
			"  结果：到 t=130 state=%s attempt=%d reassigns=%d —— 心跳仍新鲜，调度器一直以为它活着，任务永不重派（漏判）",
			tk.State, tk.Attempt, tk.Reassigns))
	}
	return lines
}

// RescueTranscript 返回双信号救援与单心跳对照的完整演示文本。
func RescueTranscript() string {
	var b strings.Builder
	b.WriteString(strings.Join(runRescueScript(ModeDualSignal, "双信号版"), "\n"))
	b.WriteString("\n")
	b.WriteString(strings.Join(runRescueScript(ModeSingleHeartbeat, "单心跳版"), "\n"))
	return b.String()
}
