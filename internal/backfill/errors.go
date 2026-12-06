package backfill

import "errors"

var (
	// ErrBadRecord 表示补跑账目自相矛盾、重复或缺少必要字段。
	ErrBadRecord = errors.New("补跑记录不合法")
	// ErrEmptyRange 表示两项目标约束推出的补跑上限区间为空。
	ErrEmptyRange = errors.New("补跑上限可行区间为空")
)
