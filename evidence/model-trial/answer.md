# Burl 试做说明

## 改动摘要

- 保留 `spec.go` 的校验逻辑与全部导出签名，未改 `go.mod`，仅改动/新增模块根目录 `*.go`。
- `fetch.go`：按 manifest 调度分块下载，最多 `workers` 个并发源流；验证通过的块写入隐藏状态文件；单 assembler 按序计算整包 SHA-256，整包校验通过后再原子 rename 数据与回执。已发布且仍完全有效的 bundle 直接复用，零额外源请求。
- `chunks.go`：`Open`/读取/校验失败最多尝试 4 次（首次 + 3 次重试，含坏块响应），用 `io.ReadFull` 兼容任意短读；取消时主动 `Close` 阻塞中的源流，使调用及时返回上下文错误。
- `state.go`：隐藏状态目录 `.burl-state/<name-hash>/`，manifest 指纹不匹配即丢弃旧状态；恢复时逐块重新计算 SHA-256，损坏/短块重新下载；成功后清理状态。
- `publish.go`：隐藏临时文件 + fsync + 原子替换；失败/取消不产生可见 .burl 或 .receipt.json，也不覆盖既有成功产物。
- 取消与失败时已验证块保留在隐藏状态中供下次复用；整包摘要不匹配同样不发布。
- `public_api_test.go`：新增 11 个公开 API 测试，覆盖短读、截断源、并发上限、取消与重试、损坏续传状态、瞬态坏块/打开失败、旧产物保护、非法参数不触碰目录、成功清理、幂等重取、整包摘要校验等；这些测试按 starter 契约编写，可在 starter 上通过。

## 关键假设

- 同一目录下同一 bundle 名的并发 `Fetch` 不属于契约范围；不同名称并发安全。
- 幂等重取时允许重写回执（`ResumedChunks` 反映复用块），不额外请求源。
- 发布保留 fsync 语义；以“所有块与整包摘要先验证、后 rename”满足发布顺序与原子性。

## 自测结果

最终（临时文件移除后）在 Docker `golang:1.24-bookworm` 中执行：

```
gofmt -l . && go vet ./... && go test -race -count=1 ./...
ok  	burl	2.008s
```

- `gofmt -l .` 无输出；`go vet ./...` 无输出；竞态测试通过。
- 额外临时验证：阻塞 `Read` 的源在上下文取消后，`Fetch` 能立即关闭流并返回 `context.Canceled`（已随临时文件一起移除）。
- 中断前原求解者留下的 4 轮交替性能日志：starter 中位 22.13s，候选中位 6.50s，吞吐比 3.40x，候选并发流峰值 8。
- 本次收尾前单独运行候选性能测试：512 MiB 用时 9.51s（53.8 MiB/s），并发流峰值 8，进程峰值 RSS 121.4 MiB。
- 说明：最终两处加固（有界乱序缓冲、取消关闭阻塞流）后未再完整重跑 7 轮交替基准；逻辑变更不减少并发度，但性能余量需以完整复测为准。

## 交付物

- `output/final.patch`：基于 starter `git diff`，包含 5 个新增/修改的 *.go 文件，无临时测试或日志。
- 临时文件 `trial_micro_tmp_test.go`、`trial_perf_tmp_test.go`、`trial_cancel_tmp_test.go`、`perf_out_tmp.log` 已从 workspace 移除（公开测试独立为 `public_api_test.go`）。

## 未解决问题

- 无已知正确性失败。唯一待确认项：最终版本尚未完整复测多轮吞吐中位数（见上）。
