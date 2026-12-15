# 任务清单: 部署 CLI 支持阿里云函数计算 FC 3.0

目录: `helloagents/main/history/2026-12/202612151033_aliyun-provider/`

实施分支: 从 `main` 新建 `feat/aliyun-provider`。

实施分工（沿用项目约定）: 编码交给 Codex（`gpt-6.2-sol`，medium，workspace-write）；Claude 负责审查和独立复验，复验包括 gofmt、vet、race 测试，以及关键代码的阅读。

---

## 0. 方案边界确认

- [√] 0.1 确认实施只覆盖 why.md 的范围内切片：aliyun 的 deploy、list、delete，不涉及 pool、固定 IP 和 `pkg/`
  - 执行模式: AFK
  - 涉及文件: `why.md`, `how.md`, `task.md`
  - 完成标准: 三份文件的范围内/范围外描述一致；`pkg/`、`internal/server`、`internal/poolfile`、`cmd/scf-server`、`deploy/`、`Makefile` 不在任何任务的涉及文件中
  - 验证方式: 只读核对；实施完成后执行 `git diff --stat main -- pkg internal/server internal/poolfile internal/protocol cmd/scf-server deploy Makefile`，输出应为空
- [√] 0.2 确认依赖边界
  - 执行模式: AFK
  - 涉及文件: `go.mod`, `go.sum`
  - 完成标准:
    - 只新增 fc-20230330/v4 v4.8.4、darabonba-openapi/v2 v2.2.6、tea v1.5.4 这三个直接依赖及其必要的间接依赖；
    - 已有的直接依赖版本不变；如果必须变化，在本任务备注中写明原因
  - 验证方式: `git diff main -- go.mod`；`! go list -deps ./pkg/scfproxy ./cmd/scf-server | grep -q alibabacloud` 退出码为 0

---

## 1. internal/deploy 的通用工具（最小改动）

- [√] 1.1 RED: 在 `internal/deploy` 的测试中补充以下用例：
  - `ResolveRegionsWith` 使用自定义地域组时的结果；
  - `WSURL` 的转换：https→wss、http→ws，wss 和 ws 原样通过，保留路径和查询参数，拒绝空主机名、userinfo、fragment 和非法 scheme；
  - `Managed` 的归属规则；
  - `SafeError` 隐藏 `ALIBABA_CLOUD_ACCESS_KEY_ID`、`ALIBABA_CLOUD_ACCESS_KEY_SECRET`、`ALIBABA_CLOUD_SECURITY_TOKEN` 的值
  - 执行模式: AFK
  - 涉及文件: `internal/deploy/files_test.go`, `internal/deploy/sdk_test.go`, `internal/deploy/manager_test.go`
  - 完成标准: 新测试因为符号不存在或行为缺失而失败
  - 验证方式: `go test ./internal/deploy/ -run 'ResolveRegionsWith|WSURL|Managed|SafeError'`，预期失败
- [√] 1.2 GREEN: 实现 `ResolveRegionsWith`、`WSURL`、`Managed`、`Redact`，并扩展 `SafeError`，依赖任务 1.1
  - 执行模式: AFK
  - 涉及文件: `internal/deploy/files.go`, `internal/deploy/manager.go`, `internal/deploy/sdk.go`
  - 完成标准:
    - 1.1 的测试通过；
    - `ResolveRegions` 的签名不变，内部改为调用 `ResolveRegionsWith`；
    - `endpointURL` 内部改用 `WSURL`；
    - 已有测试全部通过
  - 验证方式: `go test -race ./internal/deploy/`

## 2. 阿里云 SDK 适配层

- [√] 2.1 新增 `internal/deploy/aliyun/sdk.go`：
  - `API` 接口包含 8 个 WithContext 方法，签名与 `*fc.Client` 一致，并加 `var _ API = (*fc.Client)(nil)`；
  - `Factory` 类型；
  - `NewSDKFactoryFromEnv()`：从 `ALIBABA_CLOUD_ACCESS_KEY_ID`、`ALIBABA_CLOUD_ACCESS_KEY_SECRET` 读取凭证，可选 `ALIBABA_CLOUD_SECURITY_TOKEN`；地址为 `fcv3.<region>.aliyuncs.com`；ConnectTimeout 10s，ReadTimeout 120s
  - 执行模式: AFK
  - 涉及文件: `internal/deploy/aliyun/sdk.go`, `go.mod`, `go.sum`
  - 完成标准:
    - 编译通过；
    - 凭证缺失时返回中文错误，且不发网络请求；
    - 构造客户端不发网络请求
  - 验证方式: `go build ./...`；单元测试覆盖凭证缺失的情况
- [√] 2.2 RED → GREEN: `internal/deploy/aliyun/errors.go`
  - `errorInfo(err)` 能识别 `*tea.SDKError`（真实返回类型）、`dara.ResponseError` 和 `*dara.SDKError`，以及它们被 `%w` 包装后的情况；
  - `isNotFound(err)` 和 `isConflict(err)` 按 how.md 的状态码加后缀规则判断；
  - `sanitize(err)` 输出"阿里云 API 错误 <Code> (RequestId: <id>)"，RequestId 从 Data 的 JSON 中解析，兼容 `RequestId` 和 `requestId`；
  - 非 SDK 错误保留错误链原样返回；
  - 测试和假 API 的错误以 `*tea.SDKError` 为主，不能只用 `*dara.SDKError`；
  - 测试用例中 Message 和 Data 包含伪造的密钥字符串时，输出不应包含它
  - 执行模式: AFK
  - 涉及文件: `internal/deploy/aliyun/errors.go`, `internal/deploy/aliyun/errors_test.go`
  - 完成标准: 测试先失败后通过；脱敏后的错误不包含 Message 或 Data 原文
  - 验证方式: `go test -race ./internal/deploy/aliyun/ -run Error`
- [√] 2.3 新增 `internal/deploy/aliyun/regions.go`：
  - 阿里云 domestic、foreign、all 地域组（列表见 how.md）；
  - `ResolveRegions(regions, area)` 调用 `deploy.ResolveRegionsWith`；
  - `AutoCPU(memoryMB)` 和 CPU 校验函数
  - 执行模式: AFK
  - 涉及文件: `internal/deploy/aliyun/regions.go`, `internal/deploy/aliyun/regions_test.go`
  - 完成标准:
    - `-a domestic` 返回 6 个 cn 地域；
    - `AutoCPU(128)` 等于 0.1，`AutoCPU(64*k)` 始终满足"0.05 的倍数且在比例 1:1 到 1:4 之间"；
    - 遍历 128–32768MB 的所有 64 倍数验证 `AutoCPU`；0.15、0.3、0.6、0.7 等合法值不被浮点误差误拒；
    - 非法 CPU 被拒绝
  - 验证方式: `go test -race ./internal/deploy/aliyun/ -run 'Region|CPU'`

## 3. 阿里云 Manager

- [√] 3.1 RED: 编写 `internal/deploy/aliyun/manager_test.go`，使用假 API 覆盖以下场景（对应 why.md 的核心场景）：
  - **新建：** 断言 CreateFunction 请求的字段：
    - `Runtime`、`CustomRuntimeConfig.Command=["/code/scf-server"]`、`Port=9000`；
    - `MemorySize`、`Cpu`、`InstanceConcurrency`、`Timeout`；
    - 环境变量中的 `SCFPROXY_TOKEN` 和 `GOMEMLIMIT`（128MB 对应 80MiB）；
    - `Description` 和标签；
    - 触发器为匿名 GET，`TriggerConfig` 是合法 JSON；
    - URL 被转换成 wss。
  - **已存在且归属匹配、不更新：** 不调用 UpdateFunction；已有 URL 时不新建触发器，没有时补建。
  - **已存在但归属不匹配：** 报错，且没有任何写调用。
  - **`--update-code`：** UpdateFunction 带 Code，以及原有的环境变量和层；不补建触发器；等待 LastUpdateStatus 变为 Successful。
  - **`--update-config`：** 带 MemorySize、Cpu、InstanceConcurrency，以及原有的环境变量和层；只有 `GOMEMLIMIT` 按新内存变化，已有 token 不变。两个参数同时指定时只调用一次 UpdateFunction。
  - **更新保护：** 读到的环境变量缺少 `SCFPROXY_TOKEN` 时拒绝更新，且没有任何写调用；对 UpdateFunction 请求做 JSON 序列化断言，`environmentVariables` 不为 `null`。
  - **状态异常：** State=Failed、本次更新后 LastUpdateStatus=Failed、等待超时都返回错误；没有更新时忽略历史 LastUpdateStatus=Failed；Inactive 在更新后继续轮询，没有更新时报错。
  - **空状态（验收后新增）：** State 和 LastUpdateStatus 都为 nil 时，新建、更新代码、更新配置都立即就绪；Pending 和 InProgress 仍会继续等待。
  - **冲突处理：** CreateTrigger 返回 400 LimitExceededError 时同样重新 List；CreateTrigger 冲突后重新 List，取到 URL；CreateFunction 返回 409 但 GetFunction 查不到函数时，返回原错误。
  - **触发器分页：** ListTriggers 跨页时能找到 URL，删除时不漏删；NextToken 重复时报错退出。
  - **List：** 请求带 `FcVersion=v3`；NextToken 重复时报错退出；跨分页过滤出前缀和描述都匹配的函数；Status 和 MaxConcurrency 来自 GetFunction；GetFunction 或 URL 读取失败时写进 URLWarning，不中断列表。
  - **Delete：**
    - 删除前复核归属，不匹配时拒绝；
    - 先删全部触发器，再删函数；
    - 函数或触发器不存在（`isNotFound`）视为成功；
    - 无效凭证的 404 `InvalidAccessKeyId.NotFound` 在任何一步都必须报错（复验时新增）；
    - 静态校验失败时不发任何 API 调用。
  - **`Plan` 校验：** 拒绝内存小于 128 或不是 64 的倍数、并发不在 1–200（0 也拒绝）、超时不在 1–86400、CPU 非法的情况。
  - **错误脱敏：** 在 `Result.Err`、`URLWarning`、List 的 error、Factory 错误和 `StateReason` 中注入伪造密钥，输出都不包含它。
  - 执行模式: AFK
  - 涉及文件: `internal/deploy/aliyun/manager_test.go`
  - 完成标准: 测试编译失败或断言失败，原因是 Manager 尚未实现
  - 验证方式: `go test ./internal/deploy/aliyun/`，预期失败
- [√] 3.2 GREEN: 实现 `internal/deploy/aliyun/manager.go`（`Manager`、`Plan`、`Deploy`、`List`、`Delete`），依赖任务 2.1–2.3 和 3.1
  - 执行模式: AFK
  - 涉及文件: `internal/deploy/aliyun/manager.go`
  - 完成标准:
    - 3.1 的全部测试通过；
    - `Deploy`、`List`、`Delete` 的签名与 `deploy.Manager` 一致；
    - 对外返回的 SDK 错误都已脱敏
  - 验证方式: `go test -race ./internal/deploy/aliyun/`
- [√] 3.3 REFACTOR: 整理阿里云 Manager 内部的重复代码，例如 GetFunction 复核、URL 查找、等待循环，不改变行为，依赖任务 3.2
  - 执行模式: AFK
  - 涉及文件: `internal/deploy/aliyun/*.go`
  - 完成标准: 测试仍然通过；没有修改 `internal/deploy/manager.go` 中的腾讯云逻辑
  - 验证方式: `go test -race ./internal/...`

## 4. CLI 的 provider 选择

- [√] 4.1 RED: 在 `cmd/scfproxy/main_test.go` 中通过注入的假 manager 工厂补充以下测试：
  - 不传 `--provider` 时走 tencent，部署计划输出与当前逐字一致；
  - aliyun 的部署计划包含 `provider=aliyun` 和 `cpu=`，不包含 `idle-timeout`；
  - `--provider aliyun --memory 256` 时 CPU 自动变为 0.15；`--max-concurrency 0` 报错；
  - `--provider aliyun` 时，默认值为 runtime `custom.debian12`、内存 128、超时 3600、并发 10、CPU 0.1；
  - aliyun 下显式传 `--fixed-ip`、`--eip-timeout` 或 `--idle-timeout` 时，在调用工厂之前报错；
  - tencent 下显式传 `--cpu` 时报错；
  - `--provider foo` 报错；
  - aliyun 的 `-a domestic` 解析为阿里云地域组；
  - aliyun 下 list 和 delete 的输出格式与 tencent 一致；delete 会清理 endpoints 文件
  - 替换包级工厂变量的测试用 `t.Cleanup` 恢复原值，且不使用 `t.Parallel()`
  - 执行模式: AFK
  - 涉及文件: `cmd/scfproxy/main_test.go`
  - 完成标准: 新测试失败，且失败原因是功能缺失
  - 验证方式: `go test ./cmd/scfproxy/`，预期失败
- [√] 4.2 GREEN: 修改 `cmd/scfproxy/main.go`，依赖任务 3.2 和 4.1，需要实现：
  - `--provider`、`--cpu`，以及 `fs.Visit` 显式参数检测；
  - 按 provider 选择地域组和默认值；
  - `cloudManager` 内部接口，以及可替换的 manager 工厂变量；
  - aliyun 单独的部署计划行，tencent 的保持不变；
  - 帮助文本说明 provider
  - 执行模式: AFK
  - 涉及文件: `cmd/scfproxy/main.go`
  - 完成标准:
    - 4.1 测试通过；
    - 已有的 CLI 测试全部通过，未修改已有断言；
    - `pool.go` 没有改动
  - 验证方式: `go test -race ./cmd/scfproxy/`；`git diff main -- cmd/scfproxy/pool.go` 输出为空

## 5. 安全检查

- [√] 5.1 对本次改动做安全核对
  - 执行模式: AFK
  - 涉及文件: `internal/deploy/aliyun/*.go`, `internal/deploy/sdk.go`, `cmd/scfproxy/main.go`
  - 完成标准:
    - 没有硬编码凭证；
    - 凭证只从环境变量读取；
    - 所有对外的错误路径都经过 `sanitize` 或 `SafeError`；
    - 更新、删除和补建触发器之前都复核了归属；
    - 匿名触发器只允许 GET；
    - 没有启用 SDK 调试输出；
    - 测试不访问网络
  - 验证方式:
    - `rg -n 'LTAI|AccessKeySecret\s*[:=]\s*"' internal cmd` 没有结果；
    - 人工审查 `errors.go` 和各个 return 路径；
    - 运行 `go test` 时断开网络（或检查测试中没有真实 Factory）

## 6. 文档更新

- [√] 6.1 在 README 中新增"阿里云函数计算（FC 3.0）"章节，依赖任务 4.2，内容包括：
  - 凭证所需的环境变量，以及 RAM 最小权限 `AliyunFCFullAccess`；
  - `--provider aliyun` 的示例；
  - 默认参数表和约束；
  - 地域组；
  - 不支持的参数（固定 IP、空闲超时）；
  - `fcapp.run` 默认域名的提示；
  - 2026-12-15 杭州实测结果表；
  - 费用和安全提示
  - 执行模式: AFK
  - 涉及文件: `README.md`
  - 完成标准:
    - README 中的参数名、默认值和地域与代码一致；
    - 腾讯云章节的内容不变，只在开头补一句"支持多云"
  - 验证方式: 只读比对 README 与 `main.go` 的参数定义和 `regions.go`

## 7. 验证

- [√] 7.1 VERIFY: 运行全量本地验证，依赖任务 1–6
  - 执行模式: AFK
  - 涉及文件: 全部改动文件
  - 完成标准:
    - `make test`（race）全部通过；
    - `make lint` 无输出；
    - `! go list -deps ./pkg/scfproxy ./cmd/scf-server | grep -q alibabacloud` 退出码为 0；
    - `make package-server build-cli` 成功
  - 验证方式: 上述命令，Claude 独立复跑
- [√] 7.2 上云验收（cn-hangzhou），依赖任务 7.1
  - 备注: 用户授权后由 Claude 执行。首次失败（平台不返回 state，部署等待超时），修复后第二次全部通过；函数已删除，GetFunction 返回 404
  - 执行模式: HITL（会创建计费资源，需要用户确认；创建和删除命令按用户决定由用户执行，或授权 Claude 执行）
  - 涉及文件: 无代码改动；结果写入 README 实测章节
  - 完成标准:
    - deploy 成功，并输出 wss 地址；
    - `check` 返回 HTTP 200，出口为阿里云 IP；
    - `list` 显示该函数，单实例并发为 10；
    - 重复执行 deploy 能识别函数已存在，并记录真实的冲突错误码和状态码；
    - `--update-code` 成功，之后 `check` 仍返回 200，证明 token 没有被清空；
    - `--update-config --memory 256 --max-concurrency 20` 成功，list 显示并发 20，之后 `check` 仍返回 200；
    - delete 成功，endpoints 文件已清理；
    - 最后 `list -a all --provider aliyun` 结果为 0
  - 验证方式: 记录命令输出摘要

---

## 任务状态符号

`[ ]` 待执行，`[√]` 已完成，`[X]` 执行失败，`[-]` 已跳过，`[?]` 待确认。
