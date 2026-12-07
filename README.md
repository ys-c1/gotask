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

## 并行解析版本窗口（internal/versionwindow）

两个并行任务读同一份数据、分别按 v2/v3 解析，共享字段 `state` 的码义在 v2→v3
间对调；版本窗口无约束时确定性语料上解析错位为 160/1000 = 16.0%。

- `internal/versionwindow/format.go`：GTDW 文件格式，版本号写在**文件头**
  `Header.SchemaVersion`（权威），带 HeaderCRC32/PayloadCRC32 与逐条 RecordCRC
- `internal/versionwindow/semantics.go`：v2/v3 两套字段语义表、双解码器与逐条错位比对
- `internal/versionwindow/window.go`：按文件头 + 语义断点图推导安全窗口跨度区间，
  跨度两端（锁窗 w=0 / 不锁 w=1）的并行度 P 与错位条数 M 差值核对、真并行调度
- `internal/versionwindow/tx.go`：读到一半失败可回滚的读事务/不可变快照仓与原子文件写入
- `cmd/versionlab/`：实验台入口；`cmd/gotask version-window` 为同一入口的子命令

```
go run ./cmd/versionlab                 # 生成语料并写出 artifacts/version-window/
go run ./cmd/gotask version-window      # 等价入口
go test ./internal/versionwindow -count=1
```

实验结论（数字由程序实算并被测试锁定）：文件头为 v3、v2↔v3 存在 `state` 码义
断点，安全版本窗口为 `[v3,v3]`、跨度 0；候选跨度带两端 w=0 → P=1/M=0，
w=1 → P=2/M=160（16.0%），差值 ΔP=+1 路、ΔM=+160 条、Δ错位率 +16.0pp。
窗口裁决只认数据文件头与解析器实际版本，任务声明不作为依据；半读事务失败即回滚，
并发读端只能看到完整旧快照或完整新快照。详见 `artifacts/version-window/REPORT.md`。
