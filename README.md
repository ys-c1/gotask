# gotask

服务端任务编排骨架：DAG 拓扑执行与补偿、调度补跑、退避与预算、审批闸门。

- `internal/dag/` 拓扑排序、环检测、续跑与逆序补偿
- `internal/schedule/` 错过轮次与补跑上限
- `internal/retry/` 指数退避、可重试判定、预算
- `internal/gate/` 待决/通过/拒绝/过期的状态流转
- `cmd/gotask/` 命令行演示

```
make test
go run ./cmd/gotask demo
```

## 夏令时与调度

- 计划按固定时区（IANA 名称）存储，落库用 UTC 键；本地读数只展示。
- 春季不存在的墙钟时间显式处置：默认顺延（02:30→03:30），也可跳过。
- 秋季重复的墙钟时间显式处置：默认两遍都跑，也可只跑第一遍。
- 跳变日补跑必须人工确认；补跑前查队列，避免自动补齐重复扣款。
- 间隔用单调时钟算，墙上时钟只用于展示。
- 跳变档逐轮写入任务队列，日志带 `DST` 标记，事后可查哪几轮被跳过/重跑。

```
go run ./cmd/dstaudit -zone Europe/Berlin -hour 2 -min 30
go run ./cmd/dstaudit -zone Europe/Berlin -hour 2 -min 30 -approve   # 模拟人工确认
```
