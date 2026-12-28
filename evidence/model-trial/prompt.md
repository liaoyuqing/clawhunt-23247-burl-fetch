# Trial prompt (clean room)

The solver subagent received the prompt below. Its working directory path was
replaced with `<CLEAN_ROOM>` in this record; that is the only redaction.

```text
你是一位被邀请参加一次盲测的独立求解者（本次试做模型：DeepSeek deepseek-v4.1-flash）。这是一次严格隔离的题包试做，你只能看到题面和起始代码。

工作目录：`<CLEAN_ROOM>`
- 题面：`<CLEAN_ROOM>\instruction.md`（先完整读它）
- 起始代码（Go 模块 burl）：`<CLEAN_ROOM>\workspace\`，已初始化 git 并有 starter 提交。
- 你的补丁写到：`<CLEAN_ROOM>\output\final.patch`（用 `git -C workspace diff` 生成，包含 src 代码改动与你自己新增的公开接口测试）。
- 你的试做说明写到：`<CLEAN_ROOM>\output\answer.md`（简述改动、假设、测试结果）。

严格隔离规则（必须遵守）：
1. 只允许读取/写入上述 clean 目录内的文件。不得读取 clean 目录以外的任何文件或目录，尤其不要访问上级目录、交付仓库、隐藏测试或参考解。不要在磁盘上搜索题包。
2. 不得查询互联网。
3. 只用 Go 1.24 标准库；不得改 go.mod。只能改/新增 workspace 根目录下的 *.go 文件（含 *_test.go）。保持 instruction.md 规定的导出 API 不变。
4. 本机没有直接安装 Go，但 Docker 可用；用如下方式构建/测试：
   docker run --rm -v "<CLEAN_ROOM>\workspace:/w" -w /w golang:1.24-bookworm sh -c "gofmt -l . && go vet ./... && go test -race -count=1 ./..."
5. 时间限制 120 分钟。请在保证正确性的前提下追求题面中的性能门槛（>=3.00x 吞吐、断点续取额外字节 <=0.20x、RSS <=192MiB、并发 <= workers），并补充能证明你的实现、且在起始实现上也能通过的公开接口测试（测试须能让三类错解失败：提前记录完成、无并发上限/整件缓存、短读处理错误）。
6. 完成后把补丁和说明写到 output 目录，并在最终回复里给出：改动摘要、自测命令与真实结果、耗时感受、未解决的问题。不要在最终回复里粘贴整份代码。

注意：这是真实交付的模型试做证据，请独立完成，不要尝试绕过限制。
```

Model label: DeepSeek deepseek-v4.1-flash (agent runtime model), clean-room session,
120-minute budget stated in the prompt. Wall-clock duration is recorded in model.json.
