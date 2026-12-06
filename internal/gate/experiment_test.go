package gate

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// 对照实验参数：固定种子保证可复现。
const (
	expGates   = 1000 // 闸门（任务组）数量
	expTasks   = 5    // 每个闸门挂的任务数
	expTimeout = 30
	expCrashP  = 18 // 两步之间崩溃概率（百分比），复现观测到的一成八悬挂占比
	expSeed    = 20261207
)

// rng 是确定性 LCG，实验不依赖全局随机源。
type rng struct{ state uint64 }

func newRNG(seed uint64) *rng { return &rng{state: seed} }

func (r *rng) intn(n int) int {
	r.state = r.state*6364136223846793005 + 1442695040888963407
	return int((r.state >> 33) % uint64(n))
}

type expResult struct {
	name       string
	crashes    int
	dangling   int
	swept      int
	totalTasks int
	walEntries int
}

func (r expResult) ratio() float64 {
	if r.totalTasks == 0 {
		return 0
	}
	return float64(r.dangling) / float64(r.totalTasks)
}

// seedWorld 建出统一初始世界：n 个闸门，每个挂 expTasks 个任务并持有配额。
func seedWorld(t *testing.T, n int) (*Store, *Service) {
	t.Helper()
	st := openTempStore(t)
	svc := NewService(st)
	now := 0
	for i := 0; i < n; i++ {
		gateName := fmt.Sprintf("gate-%04d", i)
		if err := svc.AddGate(gateName, expTimeout, now); err != nil {
			t.Fatal(err)
		}
		for j := 0; j < expTasks; j++ {
			id := fmt.Sprintf("%s-task-%d", gateName, j)
			if err := svc.Enqueue(id, gateName, 1, now); err != nil {
				t.Fatal(err)
			}
		}
	}
	return st, svc
}

// runTwoPhaseNoSweep：两步迁移 + 崩溃 + 重启重放，不做兜底。
func runTwoPhaseNoSweep(t *testing.T) expResult {
	st, svc := seedWorld(t, expGates)
	r := newRNG(expSeed)
	crashes := 0
	for i := 0; i < expGates; i++ {
		gateName := fmt.Sprintf("gate-%04d", i)
		err := svc.TimeoutTwoPhase(gateName, expTimeout, func() bool {
			return r.intn(100) < expCrashP
		})
		if errors.Is(err, ErrCrashed) {
			crashes++
			// 进程重启：关闭后从 WAL 重放，第二步不会被补做。
			path := st.Path()
			_ = st.Close()
			reopened, err := Open(path)
			if err != nil {
				t.Fatal(err)
			}
			st = reopened
			svc = NewService(st)
		} else if err != nil {
			t.Fatal(err)
		}
	}
	dangling := len(svc.Dangling(expTimeout))
	return expResult{
		name:       "两步迁移·无兜底（评审缺陷版）",
		crashes:    crashes,
		dangling:   dangling,
		totalTasks: expGates * expTasks,
		walEntries: st.LogEntries(),
	}
}

// runTwoPhaseWithSweep：同样的崩溃序列，收尾跑一次兜底扫描。
func runTwoPhaseWithSweep(t *testing.T) expResult {
	st, svc := seedWorld(t, expGates)
	r := newRNG(expSeed)
	crashes := 0
	for i := 0; i < expGates; i++ {
		gateName := fmt.Sprintf("gate-%04d", i)
		err := svc.TimeoutTwoPhase(gateName, expTimeout, func() bool {
			if r.intn(100) < expCrashP {
				return true
			}
			return false
		})
		if errors.Is(err, ErrCrashed) {
			crashes++
			path := st.Path()
			_ = st.Close()
			reopened, err := Open(path)
			if err != nil {
				t.Fatal(err)
			}
			st = reopened
			svc = NewService(st)
		} else if err != nil {
			t.Fatal(err)
		}
	}
	swept, err := svc.Sweep(expTimeout)
	if err != nil {
		t.Fatal(err)
	}
	return expResult{
		name:       "两步迁移·兜底扫描（修复版 B）",
		crashes:    crashes,
		dangling:   len(svc.Dangling(expTimeout)),
		swept:      len(swept),
		totalTasks: expGates * expTasks,
		walEntries: st.LogEntries(),
	}
}

// runAtomic：单事务原子迁移，同样位置注入崩溃，但崩溃只发生在提交前。
func runAtomic(t *testing.T) expResult {
	st, svc := seedWorld(t, expGates)
	r := newRNG(expSeed)
	crashes := 0
	for i := 0; i < expGates; i++ {
		gateName := fmt.Sprintf("gate-%04d", i)
		if r.intn(100) < expCrashP {
			// 提交前崩溃：WAL 无痕迹，重启后原样重试到成功。
			if _, err := svc.TimeoutWithCrash(gateName, expTimeout); !errors.Is(err, ErrCrashed) {
				t.Fatalf("期望注入崩溃: %v", err)
			}
			crashes++
			path := st.Path()
			_ = st.Close()
			reopened, err := Open(path)
			if err != nil {
				t.Fatal(err)
			}
			st = reopened
			svc = NewService(st)
		}
		if _, err := svc.Timeout(gateName, expTimeout); err != nil {
			t.Fatal(err)
		}
	}
	return expResult{
		name:       "单事务原子迁移（修复版 A）",
		crashes:    crashes,
		dangling:   len(svc.Dangling(expTimeout)),
		totalTasks: expGates * expTasks,
		walEntries: st.LogEntries(),
	}
}

// TestDanglingExperiment 三版对照：无兜底悬挂占比≈18%，另两版为零。
func TestDanglingExperiment(t *testing.T) {
	noSweep := runTwoPhaseNoSweep(t)
	withSweep := runTwoPhaseWithSweep(t)
	atomic := runAtomic(t)

	// 断言：缺陷版必须复现一成八量级的悬挂，且崩溃组数与悬挂任务数严格对应。
	if noSweep.crashes == 0 {
		t.Fatal("实验未注入任何崩溃，参数失效")
	}
	if noSweep.dangling != noSweep.crashes*expTasks {
		t.Fatalf("每个崩溃组应整组悬挂: 崩溃 %d 组 × %d 任务 ≠ 悬挂 %d",
			noSweep.crashes, expTasks, noSweep.dangling)
	}
	ratio := noSweep.ratio()
	if ratio < 0.15 || ratio > 0.21 {
		t.Fatalf("悬挂占比应在一成八附近，实为 %.4f", ratio)
	}
	if withSweep.dangling != 0 || withSweep.swept != noSweep.dangling {
		t.Fatalf("兜底应回收全部悬挂: 回收 %d，剩余 %d", withSweep.swept, withSweep.dangling)
	}
	if atomic.dangling != 0 {
		t.Fatalf("原子迁移不应产生悬挂，实为 %d", atomic.dangling)
	}
	// 原子版每个闸门恰好：建闸门 1 + 入队 expTasks + 超时 1 条 WAL；
	// 崩溃的事务不留痕，重试后仍是同一条超时 WAL。
	wantWAL := expGates * (1 + expTasks + 1)
	if atomic.walEntries != wantWAL {
		t.Fatalf("原子版 WAL 条数异常: got %d want %d", atomic.walEntries, wantWAL)
	}

	report := buildExperimentReport(noSweep, withSweep, atomic)
	if err := os.WriteFile(experimentReportPath(), []byte(report), 0o644); err != nil {
		t.Logf("写实验报告失败（不影响断言）: %v", err)
	}
	t.Log("\n" + report)
}

func experimentReportPath() string {
	// internal/gate -> 项目根 artifacts。
	root := filepath.Join("..", "..", "artifacts")
	return filepath.Join(root, "dangling_experiment.txt")
}

func buildExperimentReport(results ...expResult) string {
	var b strings.Builder
	b.WriteString("闸门超时迁移对照实验（确定性种子，可复现）\n")
	b.WriteString(fmt.Sprintf("参数: 闸门 %d 组 × 任务 %d 个 = %d 任务；两步间崩溃概率 %d%%；种子 %d\n\n",
		expGates, expTasks, expGates*expTasks, expCrashP, expSeed))
	header := fmt.Sprintf("%-28s %8s %10s %10s %10s %10s\n", "版本", "崩溃组数", "悬挂任务", "悬挂占比", "兜底回收", "WAL条数")
	b.WriteString(header)
	b.WriteString(strings.Repeat("-", len(header)-1) + "\n")
	for _, r := range results {
		b.WriteString(fmt.Sprintf("%-28s %8d %10d %9.2f%% %10d %10d\n",
			r.name, r.crashes, r.dangling, r.ratio()*100, r.swept, r.walEntries))
	}
	b.WriteString(`
结论:
1. 两步迁移在中间崩溃时，事务一(M1)已落盘、事务二(M2/M3)整体丢失，
   重启重放不会补做——悬挂任务占比等于崩溃概率，实测一成八量级，且永久不可自愈。
2. 单事务把 M1+M2+M3 打成一条 WAL：提交前崩溃整体未发生，提交后整体生效，悬挂为零。
3. 兜底扫描按创建时间回收历史悬挂，回收后悬挂归零；它是第二道防线，不替代原子迁移。
`)
	return b.String()
}
