// Package shard 解决分片任务重启后重复处理的问题。
//
// 核心契约：分片键只由「批次号 + 分片计划版本 + 业务分片坐标」派生，
// 与执行者编号/主机/进程/时间/随机量无关。执行者只是队列消费者，
// 其身份只出现在租约与结果观测里。分片结果按分片键幂等登记，
// 并维护批次索引，支持按批次号反查与跨版本对齐。
package shard

import (
	"errors"
	"fmt"
	"hash/fnv"
	"strings"
)

// ErrInvalidKey 表示分片键组件不合法。
var ErrInvalidKey = errors.New("非法分片键：批次、版本、业务分片坐标均不能为空，且不能含分隔符/空白")

const (
	// KeyPrefix 是规范键的固定前缀，便于日志与队列消息识别。
	KeyPrefix = "gotask-shard"
	// KeySep 是规范键的字段分隔符；组件字符集禁止该字符，保证编码无歧义。
	KeySep = ":"
)

// Key 是一个分片在「一个批次 + 一个分片计划版本」下的稳定身份。
//
// 三个组件全部来自批次治理与业务数据：
//   - Batch：批次号，隔离不同批次的检查点与结果命名空间；
//   - Version：分片计划版本（桶数/哈希/区间规则的版本），规则变更时递增；
//   - Partition：业务分片坐标，是业务键的确定性投影或稳定区间编号。
//
// Key 不含任何执行者相关字段。
type Key struct {
	Batch     string
	Version   string
	Partition string
}

// String 返回规范编码：gotask-shard:<batch>:<version>:<partition>。
// 编码是纯函数：相同三元组在任意进程、任意重启、任意执行者下得到同一字符串。
func (k Key) String() string {
	return KeyPrefix + KeySep + k.Batch + KeySep + k.Version + KeySep + k.Partition
}

// Valid 报告三个组件是否满足字符集与非空约束。
func (k Key) Valid() bool {
	return validComponent(k.Batch) && validComponent(k.Version) && validComponent(k.Partition)
}

func validComponent(s string) bool {
	if s == "" {
		return false
	}
	if strings.ContainsAny(s, KeySep+"/ \t\r\n") {
		return false
	}
	for _, r := range s {
		if r < 0x20 || r == 0x7f {
			return false
		}
	}
	return true
}

// NewKey 构造稳定分片键并校验。
func NewKey(batch, version, partition string) (Key, error) {
	k := Key{Batch: batch, Version: version, Partition: partition}
	if !k.Valid() {
		return Key{}, fmt.Errorf("%w: %q", ErrInvalidKey, k.String())
	}
	return k, nil
}

// MustKey 构造键，非法时 panic；仅用于常量/测试等已知合法的场景。
func MustKey(batch, version, partition string) Key {
	k, err := NewKey(batch, version, partition)
	if err != nil {
		panic(err)
	}
	return k
}

// PartitionOf 把业务键确定性投影到 [0, n) 的分片坐标（FNV-1a 32 取模）。
// 哈希函数与 n 属于分片计划，随 Version 冻结；同一业务键永远得到同一坐标。
func PartitionOf(bizKey string, n int) (int, error) {
	if n <= 0 || bizKey == "" {
		return 0, ErrInvalidKey
	}
	h := fnv.New32a()
	_, _ = h.Write([]byte(bizKey))
	return int(h.Sum32() % uint32(n)), nil
}

// PartitionID 生成定宽分片坐标，如 p-0007。定宽保证字典序与数值序一致。
func PartitionID(i int) string {
	return fmt.Sprintf("p-%04d", i)
}

// KeyForBiz 是哈希分片路径的便捷构造：业务键 -> 坐标 -> 稳定键，
// 同时返回坐标，便于调用方记录业务键与分片的归属关系。
func KeyForBiz(batch, version, bizKey string, partitions int) (Key, int, error) {
	i, err := PartitionOf(bizKey, partitions)
	if err != nil {
		return Key{}, 0, err
	}
	k, err := NewKey(batch, version, PartitionID(i))
	if err != nil {
		return Key{}, 0, err
	}
	return k, i, nil
}

// Condition 是分片键稳定性条件集合中的一条。
type Condition struct {
	// ID 条件编号。
	ID string
	// Rule 条件陈述。
	Rule string
	// EnforcedBy 说明由什么机制强制（代码/流程/存储约束）。
	EnforcedBy string
}

// StabilityConditions 是分片键必须满足的稳定性条件集合（设计契约）。
// 其中 C1-C3 直接由 Key 的构造与校验强制，其余由队列/登记/流程强制。
var StabilityConditions = []Condition{
	{
		ID:         "C1",
		Rule:       "业务派生：分片坐标必须是业务键的确定性投影（哈希/区间）或预先分配的稳定分区号，不得取自执行者侧的临时状态。",
		EnforcedBy: "NewKey/KeyForBiz 只接受 batch/version/partition；PartitionOf 为纯函数。",
	},
	{
		ID:         "C2",
		Rule:       "执行者无关：键中禁止出现执行者编号、实例 ID、主机名、Pod 名、进程 PID、注册序号、消费者标签等任何执行者身份字段。",
		EnforcedBy: "Key 结构无执行者字段；LegacyKey 仅存在于 sim 对照实验中。",
	},
	{
		ID:         "C3",
		Rule:       "重启不变：键函数必须是纯函数，输入只能是批次/版本/业务坐标；禁止时间戳、随机数、map 遍历顺序、注册顺序等易变输入。",
		EnforcedBy: "Key.String 为确定性编码；测试覆盖任意重启排列下键不变。",
	},
	{
		ID:         "C4",
		Rule:       "批次隔离：批次号是必填组件，不同批次的检查点、租约与结果命名空间互不相交，避免跨批次串键。",
		EnforcedBy: "NewKey 校验 Batch 非空；Registry 以 Batch 建索引。",
	},
	{
		ID:         "C5",
		Rule:       "版本代际：分片计划版本（桶数/哈希函数/区间边界）是必填组件；同一批次处理期间冻结版本，重启时恢复已持久化的计划版本而不是临时重算。",
		EnforcedBy: "Version 必填；跨版本键字符串不同，检查点按 (batch,version,partition) 隔离。",
	},
	{
		ID:         "C6",
		Rule:       "规范编码无歧义：字段顺序固定、分隔符字符集受校验、组件定宽或转义，保证键字符串相等当且仅当三元组相等，杜绝拼接碰撞。",
		EnforcedBy: "Key.String + validComponent；测试含分隔符注入拒绝。",
	},
	{
		ID:         "C7",
		Rule:       "身份与放置解耦：键标识分片本身；分片到执行者的映射是可随时重算的纯放置函数/队列租约，成员变化只改放置不改键。",
		EnforcedBy: "AssignByBusinessKey 与 Queue.Claim 只消费 Key；Lease 单独记录 Executor。",
	},
	{
		ID:         "C8",
		Rule:       "至少一次 + 幂等收敛：队列允许重投/租约过期重领；消费者以稳定键（及批次内业务键唯一约束）做幂等闸门，重复投递不产生重复副作用。",
		EnforcedBy: "Queue 租约/回收 + Execute 检查点闸门 + Registry 按键 upsert 与历史。",
	},
	{
		ID:         "C9",
		Rule:       "批次可反查对齐：每条结果记录批次号、版本、分片键与业务键，支持按批次号反查全部分片结果与跨版本业务键覆盖，重复处理后仍可对齐。",
		EnforcedBy: "Registry.ByBatch / BatchReport / AlignByBiz。",
	},
}
