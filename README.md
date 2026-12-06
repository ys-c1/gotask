# gotask

服务端任务编排骨架：DAG 拓扑执行与补偿、调度补跑、退避与预算、审批闸门。

- `internal/dag/` 拓扑排序、环检测、续跑与逆序补偿
- `internal/schedule/` 错过轮次与补跑上限
- `internal/retry/` 指数退避、可重试判定、预算
- `internal/gate/` 待决/通过/拒绝/过期的状态流转
- `cmd/gotask/` 命令行演示
- `internal/quota/` 分组配额、借调分录与**带租约的回收时机条件集合**（`lease.go`）
- `bench/quotareclaim/` 借调回收“立即归还 vs 条件集合”确定性核对实验（含 14% 打回锚点断言与报告）

```
make test
go run ./cmd/gotask demo
go run ./bench/quotareclaim   # 并排对比 + 卡死租约强收核对，输出到 artifacts/quota-reclaim/
```

## 配额借调的回收时机

借调必须登记为带 TTL 的 `Loan`（`Manager.Borrow`），回收时机由条件集合决定：

```
R = R0 台账有效(Active/幂等)
  ∧ R1 ( C_idle = 借入方在本笔借调上 InFlight==0
        ∨ C_lease = now >= GrantedAt + TTL )   // 到期强制回收，不等空闲
  ∧ R2 按 Borrow 钉死的 (From,To,Amount) 原方向冲正
  ∧ R3 到期强收置 ExpiredForce，终态拒绝新占用
```

调度循环逐 tick 调 `Manager.Sweep(now)`：借入方 worker 用 `Acquire/Release` 上报在途占用，
作业完成回调不等于额度空闲；借入方卡死时由租约到期强制回收，额度不会永久外流。
事故核对（100 次实时尝试的确定性轨迹）：条件缺失的立即归还路径打回 **14 次 = 14.0%**，
条件集合路径 **0 次**；卡死场景 t=TTL 强收、外流 0。详见 `bench/quotareclaim/REPORT.md`。
