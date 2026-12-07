# gotask

服务端任务编排骨架：DAG 拓扑执行与补偿、调度补跑、退避与预算、审批闸门、
**租户业务日切归属与按日分批补跑**。

- `internal/dag/` 拓扑排序、环检测、续跑与逆序补偿
- `internal/schedule/` 错过轮次与补跑上限
- `internal/retry/` 指数退避、可重试判定、预算
- `internal/gate/` 待决/通过/拒绝/过期的状态流转
- `internal/bizday/` 租户业务日切口径、DST 安全边界、配置中心快照与热重载
- `internal/backfill/` 回填分片、续跑、重叠检测，以及带业务日标签的补跑任务与按日队列
- `cmd/gotask/` 命令行演示（`demo` 原有流程；`bizday` 业务日切与热加载演示）
- `cmd/bizaudit/` 用 Go 口径复算 `artifacts/` 逐轮标签并与 `result.json` 对账
- `configs/bizday.json` 业务日切配置中心当前快照（按租户配置时区与 cutoff）

```
make test
go run ./cmd/gotask demo
make bizday-demo     # 业务日边界 + 队列按日分批 + v1→v2 配置热切换
make audit           # Go 侧 1856 轮归属对账，导出 artifacts/results/mismatch.csv
python3 artifacts/tools/oracle_check.py   # 独立 Python 预言机对账
```

## 业务日切口径

业务日 `D` = 租户本地墙钟区间 `[D 日 cutoff, D+1 日 cutoff)`，半开；
**恰好等于 cutoff 的时刻归新业务日**。自然日是租户本地日历日 `[00:00, 24:00)`，
边界随租户 IANA 时区，不以服务器 UTC 为准。cutoff 与时区按租户配置、由配置中心
下发（`internal/bizday.Center` 原子快照 + `Reload/Watch/Subscribe`），
改口径只换快照、不用发版；DST 跳变缺口里的不存在墙钟按“钳到缺口后第一个真实
墙钟”处理（见 `internal/bizday/bizday.go`）。

事故对账结论（停机 8 天 1856 个补跑轮次，配置快照 v1）：按自然日归属相对
业务日口径有 **408 条错配，占 21.98%（两成二）**，全部是“轮次在 cutoff 之前、
本地自然日已翻篇”被错算进当天批次；按服务器 UTC 日期分日另有 328 条错配。
配置 v1→v2 将 cn-cloud cutoff 从 06:00 改为 04:00，仅 16 轮标签变化，热加载即可生效。
详见 `docs/business-day-cutoff.md` 与 `artifacts/result.json`。
