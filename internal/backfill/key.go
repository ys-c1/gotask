package backfill

import (
	"fmt"
	"hash/fnv"
	"strings"

	"gotask/internal/model"
)

// KeySep 是业务键规范编码的组件分隔符。业务字段取值禁止包含分隔符、
// 空白与控制符，保证「键串相等 ⇔ 字段元组相等」，杜绝拼接碰撞。
const KeySep = "|"

// 分片键字段名（报告 / JSON / 消融用的稳定词汇）。
const (
	FieldTenant = "tenant_id" // 租户 / 业务线：命名空间隔离
	FieldDate   = "biz_date"  // 业务日期分区：稳定的业务坐标（不是回填执行日）
	FieldBizID  = "biz_id"    // 业务主键：在 tenant+biz_date 内唯一（如订单号）
)

// Record 是一条待回填的业务事实行（如某租户、某业务日的一笔订单汇总）。
//
// 它有两类身份，不可混为一谈：
//   - 完整业务坐标 (TenantID, BizDate, BizID)：记录的稳定身份，
//     是分片路由键与结果表幂等唯一约束的来源；
//   - 快照行号 Position：记录在某次导出/查询结果中的位置，
//     只在同一份快照、同一排序下稳定，不能当业务身份。
type Record struct {
	TenantID string // tenant_id
	BizDate  string // biz_date，规范形式 YYYY-MM-DD
	BizID    string // biz_id，业务主键
	Metric   int64  // 加性指标；标准样本每条取 1，使条数与汇总偏差同值
}

// BizKey 是一条业务记录的完整身份三元组。
type BizKey struct {
	Tenant string
	Date   string
	BizID  string
}

// NewBizKey 构造并校验业务键。空字段或含分隔/空白字符一律报错——
// SQL 唯一索引里多个 NULL 互不相等，键列可空等价于该字段缺失，
// 重复会直接穿透约束，所以入键前必须显式校验非空。
func NewBizKey(tenant, date, bizID string) (BizKey, error) {
	k := BizKey{Tenant: tenant, Date: date, BizID: bizID}
	if err := k.Valid(); err != nil {
		return BizKey{}, err
	}
	return k, nil
}

// Valid 报告三元组是否满足入键要求。
func (k BizKey) Valid() error {
	if k.Tenant == "" || k.Date == "" || k.BizID == "" {
		return fmt.Errorf("%w: 分片键字段 %s/%s/%s 不得为空",
			model.ErrBadOption, FieldTenant, FieldDate, FieldBizID)
	}
	for _, f := range []string{k.Tenant, k.Date, k.BizID} {
		if strings.ContainsAny(f, KeySep+" \t\r\n") || strings.ContainsRune(f, 0) {
			return fmt.Errorf("%w: 分片键字段 %q 含分隔符或空白/控制字符", model.ErrBadOption, f)
		}
	}
	return nil
}

// String 返回规范编码。前缀固定键空间，三元组按固定顺序用 KeySep 连接；
// 它是纯函数：同一三元组在任意进程、任意批次、任意重跑下得到同一字符串
// （可复算性的落点）。
func (k BizKey) String() string {
	return "gotask-bf:" + k.Tenant + KeySep + k.Date + KeySep + k.BizID
}

// KeyOf 返回记录的完整业务键。
func KeyOf(r Record) BizKey {
	return BizKey{Tenant: r.TenantID, Date: r.BizDate, BizID: r.BizID}
}

// KeyString 是 KeyOf(r).String() 的简写。
func KeyString(r Record) string { return KeyOf(r).String() }

// KeySpec 描述分片路由 / 去重键由哪些业务字段投影而成。
//
// 权威集合是 FullKeySpec（三个业务坐标全部入键）。剔除任一字段都会让
// 键的区分度下降：不同业务身份投影到同一键，唯一约束要么拒绝写入，
// 要么把不同记录撞成一行互相覆盖（消融表逐格实算）。
type KeySpec struct {
	Tenant bool
	Date   bool
	BizID  bool
}

// FullKeySpec 是经验证的权威分片键字段集合：tenant_id + biz_date + biz_id。
var FullKeySpec = KeySpec{Tenant: true, Date: true, BizID: true}

// EmptyKeySpec 不投影任何业务字段，代表「只按行号」的现状切法。
var EmptyKeySpec = KeySpec{}

// LeaveOneOut 返回剔除指定字段后的规格。field 取 FieldTenant/FieldDate/FieldBizID。
func LeaveOneOut(field string) (KeySpec, error) {
	s := FullKeySpec
	switch field {
	case FieldTenant:
		s.Tenant = false
	case FieldDate:
		s.Date = false
	case FieldBizID:
		s.BizID = false
	default:
		return KeySpec{}, fmt.Errorf("%w: 未知分片键字段 %q", model.ErrBadOption, field)
	}
	return s, nil
}

// Fields 按固定顺序返回参与投影的字段名。
func (s KeySpec) Fields() []string {
	var out []string
	if s.Tenant {
		out = append(out, FieldTenant)
	}
	if s.Date {
		out = append(out, FieldDate)
	}
	if s.BizID {
		out = append(out, FieldBizID)
	}
	return out
}

// Code 返回规格的紧凑指纹（用于分片键串），如 FullKeySpec -> "T_D_B"。
func (s KeySpec) Code() string {
	var b strings.Builder
	if s.Tenant {
		b.WriteString("T")
	}
	if s.Date {
		b.WriteString("_D")
	}
	if s.BizID {
		b.WriteString("_B")
	}
	if b.Len() == 0 {
		return "ROW"
	}
	return strings.TrimPrefix(b.String(), "_")
}

// Name 返回报告用的规格名。
func (s KeySpec) Name() string {
	switch s {
	case FullKeySpec:
		return "完整业务键(tenant_id,biz_date,biz_id)"
	case KeySpec{Date: true, BizID: true}:
		return "缺 tenant_id(biz_date,biz_id)"
	case KeySpec{Tenant: true, BizID: true}:
		return "缺 biz_date(tenant_id,biz_id)"
	case KeySpec{Tenant: true, Date: true}:
		return "缺 biz_id(tenant_id,biz_date)"
	case EmptyKeySpec:
		return "只按行号(快照位置)"
	default:
		return "自定义规格(" + strings.Join(s.Fields(), ",") + ")"
	}
}

// Project 把记录投影为候选键串。相同 (规格, 记录字段) 必得相同串；
// 投影键的取值基数等于入选字段维度基数的乘积——这是缺失字段消融计数的来源。
func (s KeySpec) Project(r Record) string {
	parts := make([]string, 0, 3)
	if s.Tenant {
		parts = append(parts, r.TenantID)
	}
	if s.Date {
		parts = append(parts, r.BizDate)
	}
	if s.BizID {
		parts = append(parts, r.BizID)
	}
	return "gotask-bfk:" + s.Code() + ":" + strings.Join(parts, KeySep)
}

// Bucket 用确定性 FNV-1a 把投影键映射到 [0,buckets) 桶。
//
// 可复算性的元条件：纯函数、无随机盐、无时间分量、无节点本地配置；
// 入队方与消费方共用同一份实现（即本函数），所以任意重算结果一致。
// 哈希取模只保证「同输入同桶」；业务键本身的唯一性由三元组保证，
// 桶只是把键空间均匀摊到多个队列分片以支持水平扩展。
func (s KeySpec) Bucket(r Record, buckets int) (int, error) {
	if buckets <= 0 {
		return 0, fmt.Errorf("%w: 分片桶数必须为正", model.ErrBadOption)
	}
	h := fnv.New32a()
	_, _ = h.Write([]byte(s.Project(r)))
	return int(h.Sum32() % uint32(buckets)), nil
}

// RowPositionKey 把快照行号变成行号版分片键。行号是位置量：
// 只在同一份快照、同一排序内稳定；增量追加 / 迟到插入 / 重排之后，
// 同一行号会指向不同业务记录，因此它不能充当可复算的业务分片键。
func RowPositionKey(pos int) string {
	return fmt.Sprintf("gotask-rowpos:%08d", pos)
}

// RowRangeKey 是行号区间分片的键（对应旧 API 的 Range）。
func RowRangeKey(r Range) string {
	return fmt.Sprintf("gotask-rowrange:%d-%d", r.From, r.To)
}
