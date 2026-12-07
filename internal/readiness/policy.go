// Package readiness 做上游数据就绪判定：条件集合、就绪表、幂等信号、超时告警与两版调度对比。
package readiness

import "gotask/internal/model"

// Source 描述一个上游数据源及其落地特征。
type Source struct {
	Name        string // 上游名称，同一批次内唯一
	Jitter      bool   // 实际落地时刻是否存在漂移（相对调度时刻无固定上界）
	EmptyValid  bool   // 空结果是否是合法业务输出
	HasReadyAPI bool   // 上游是否提供就绪表或就绪信号
}

// TaskSpec 是判定就绪检查是否强制开启的输入。
type TaskSpec struct {
	Name        string   // 任务名
	ReadsInput  bool     // 是否读取上游数据集
	AllUpstream []Source // 全部上游
}

// 判定结论。
const (
	CheckRequired = "required" // 必须做就绪检查
	CheckOptional = "optional" // 可豁免，允许只看时间
)

// MustCheck 定出必须做就绪检查的条件集合。
//
// 命中下列任一条件即必须做就绪检查，条件之间是「或」：
//
//	C1 输入依赖：任务读取上游数据集，且上游落地时刻存在漂移。
//	   时间只给出名义时刻，漂移使「到点」与「落库」之间没有固定关系，
//	   空表在这个任务里不可与合法零值区分（C2 也未声明豁免）。
//	C2 语义歧义：任务对空输入会算出零，而零又是有意义的业务结果。
//	   一次空读会被下游当成真实结果消费并继续传播，错误无法被结果本身暴露。
//	C3 多源汇合：任务依赖两个及以上上游，必须全部就绪才能保证快照一致。
//	   只看时间无法表达「全部到齐」，部分到齐同样产出错误结果。
//
// 豁免（三者同时成立才允许只看时间）：不读上游、或上游落地有严格 SLA 上界且
// 调度时刻已覆盖该上界、且空读会被任务自身显式识别为缺失而非零输出。
func MustCheck(t TaskSpec) (string, []string) {
	if !t.ReadsInput {
		return CheckOptional, []string{"无输入依赖，时间触发即可"}
	}
	var hit []string
	jitter, emptyZero, multi := false, false, len(t.AllUpstream) >= 2
	for _, s := range t.AllUpstream {
		if s.Jitter {
			jitter = true
		}
		if !s.EmptyValid {
			emptyZero = true
		}
	}
	if jitter {
		hit = append(hit, "C1 上游落地时刻漂移，到点不等于落库")
	}
	if emptyZero {
		hit = append(hit, "C2 空输入会算出零且零是合法结果，错误不可自证")
	}
	if multi {
		hit = append(hit, "C3 多上游需全部到齐，时间无法表达汇合条件")
	}
	if len(hit) == 0 {
		return CheckOptional, []string{"落地有 SLA 上界且空读可被任务识别，可只看时间"}
	}
	return CheckRequired, hit
}

// EnsureSignalReady 处理「必须检查却没有就绪信号源」的缺口：
// 此时禁止靠重试碰运气，应先补齐就绪表/信号，再放行调度。
func EnsureSignalReady(t TaskSpec) error {
	verdict, _ := MustCheck(t)
	if verdict != CheckRequired {
		return nil
	}
	for _, s := range t.AllUpstream {
		if !s.HasReadyAPI {
			return model.ErrNotReady
		}
	}
	return nil
}
