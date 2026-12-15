# 技术设计: 部署 CLI 支持阿里云函数计算 FC 3.0

## 技术方案

### 核心技术

- Go 1.23（沿用 `go.mod`）。
- 阿里云 FC 3.0 Go SDK，API 版本 2023-03-30：
  - `github.com/alibabacloud-go/fc-20230330/v4` v4.8.4（2026-10-28 发布，`go.mod` 要求 go 1.14）；
  - `github.com/alibabacloud-go/darabonba-openapi/v2` v2.2.6；
  - `github.com/alibabacloud-go/tea` v1.5.4（使用 `dara` 和 `tea` 两个包）。
- 服务地址固定为 `fcv3.<region>.aliyuncs.com`；本方案预设的 12 个地域在 SDK 内置 EndpointMap 中都是这个格式；`me-central-1` 和金融云地域的格式不同，不在支持范围内，README 需说明。

### SDK 事实（已核对 v4.8.4 源码）

- **带 context 的方法**，最后两个参数都是 `headers map[string]*string, runtime *dara.RuntimeOptions`：
  - `CreateFunctionWithContext(ctx, *CreateFunctionRequest, ...)`
  - `GetFunctionWithContext(ctx, name, *GetFunctionRequest, ...)`
  - `UpdateFunctionWithContext(ctx, name, *UpdateFunctionRequest, ...)`
  - `DeleteFunctionWithContext(ctx, name, ...)`
  - `ListFunctionsWithContext(ctx, *ListFunctionsRequest, ...)`（参数 `Prefix`、`Limit`、`NextToken`）
  - `CreateTriggerWithContext(ctx, name, *CreateTriggerRequest, ...)`
  - `ListTriggersWithContext(ctx, name, *ListTriggersRequest, ...)`
  - `DeleteTriggerWithContext(ctx, name, triggerName, ...)`
- **`CreateFunctionInput` 用到的字段：**
  - `FunctionName`、`Description`、`Runtime`、`Handler`；
  - `Code.ZipFile`（base64）、`CustomRuntimeConfig{Command, Port}`；
  - `MemorySize`、`Cpu`、`DiskSize`、`InstanceConcurrency`、`Timeout`、`InternetAccess`；
  - `EnvironmentVariables`、`Tags`。
- **函数状态：**
  - `Function.State`：Pending / Active / Failed，附带 `StateReason`；
  - 更新进度看 `LastUpdateStatus`：InProgress / Successful / Failed，附带 `LastUpdateStatusReason`。
- **触发器：**
  - `Trigger.HttpTrigger.UrlInternet` 是公网 https 地址；
  - `TriggerConfig` 是 JSON 字符串：`{"authType":"anonymous","methods":["GET"],"disableURLInternet":false}`。
- **错误类型：** 默认配置下真实返回的是 `*tea.SDKError`（`github.com/alibabacloud-go/tea/tea`），**不是** `*dara.SDKError`，两者互不匹配（2026-12-15 用真实只读调用验证）。字段有 `Code`、`StatusCode`、`Message`、`Data`；RequestId 在 `Data` 的 JSON 中，键名兼容 `RequestId` 和 `requestId`。
- **错误码：** 设计时只观察到 `FunctionNotFound`（404），其余为推断（验收后已实测，见下文），因此采用以下判断规则：
  - 不存在：`StatusCode==404` 且 Code 精确等于 `FunctionNotFound` 或 `TriggerNotFound`。不能用后缀判断：无效凭证真实返回 404 `InvalidAccessKeyId.NotFound`（复验时实测），会让删除误报成功。`TriggerNotFound` 若与真实错误码不符，结果是报错而不是误报成功；
  - 已存在：`StatusCode==409` 或 Code 以 `AlreadyExists` 结尾。409 也可能是并发修改冲突，所以之后必须用 GetFunction 或 ListTriggers 复核资源确实存在，复核不到就返回原错误。
- **`UpdateFunctionInput` 的序列化：** `environmentVariables` 和 `layers` 没有 `omitempty`，不设置时会发送 `null`（已验证）。服务端如何处理 `null` 没有文档说明，所以不能依赖它"保持不变"。
- **`ListFunctions` 只返回部分字段**，不含 `state` 和 `lastUpdateStatus`，需要用 GetFunction 补齐。默认会混入 FC 2.0 函数，要设置 `FcVersion="v3"`。
- **`ListTriggers` 也是分页接口**（`Limit`、`NextToken`）。
- **ZIP 包部署的自定义运行时函数不返回 `state` 和 `lastUpdateStatus`**（2026-12-15 验收实测：创建、更新配置、更新代码后都是 nil，变更同步生效）。这些字段主要用于自定义镜像函数，空值必须视为就绪，否则部署会一直等到超时。
- **验收实测的错误码：**
  - 重复创建函数：409 `FunctionAlreadyExists`；
  - 重复创建同名触发器：409 `TriggerAlreadyExists`；
  - 已有其他名称的 HTTP 触发器时再创建：400 `LimitExceededError`；
  - 删除不存在的触发器：404 `TriggerNotFound`；
  - 函数仍有触发器时直接删除：409 `FunctionNotEmpty`，所以必须先删触发器。
- **列表延迟：** 新建函数最多约 1 秒后才出现在 `ListFunctions` 中，删除后立即消失。
- **`Inactive` 状态：** 文档只在自定义镜像函数中说明，长期闲置后出现，重新部署会经 Pending 回到 Active。
- **平台约束**（官方文档《配额与使用限制》《实例规格》）：
  - 内存 128–32768MB，必须是 64 的倍数；
  - vCPU 0.05–16，必须是 0.05 的倍数，vCPU 与内存（GB）比例在 1:1 到 1:4 之间；
  - 单实例并发 1–200；
  - 执行超时 1–86400s；
  - 通过 API 上传的 zip 经 base64 编码后不超过 100MB。

### 实现要点

1. **新增包 `internal/deploy/aliyun`：**
   - `sdk.go`：
     - 定义接口 `API`，只包含上面 8 个 WithContext 方法，签名与 `*fc.Client` 完全一致，并加 `var _ API = (*fc.Client)(nil)` 做编译期断言；
     - `type Factory func(region string) (API, error)`；
     - `NewSDKFactoryFromEnv()` 从 `ALIBABA_CLOUD_ACCESS_KEY_ID`、`ALIBABA_CLOUD_ACCESS_KEY_SECRET` 和可选的 `ALIBABA_CLOUD_SECURITY_TOKEN` 读取凭证，缺失时返回中文错误；
     - 构造客户端时不发网络请求，ConnectTimeout 10s、ReadTimeout 120s（上传 zip 需要较长时间）。
   - `errors.go`：
     - 用 `errorInfo(err)` 统一提取 Code、StatusCode 和 RequestId，用 `errors.As` 依次识别 `*tea.SDKError`、`dara.ResponseError`、`*dara.SDKError`，供流程判断；
     - 用 `isNotFound(err)` 和 `isConflict(err)` 封装上面的判断规则；
     - 用 `sanitize(err) error` 把 SDK 错误转成 `fmt.Errorf("阿里云 API 错误 %s (RequestId: %s)", code, requestID)`，Message、Detail、Data 原文不向外传；
     - 非 SDK 错误（context 取消、网络错误）保留错误链原样返回，由 CLI 的 `SafeError` 再做一次替换；
     - 所有出口都要经过 `sanitize`：`Result.Err`、`Result.URLWarning`、`Deploy` 和 `List` 返回的 error，以及 `Factory` 的错误；
     - `StateReason` 和 `LastUpdateStatusReason` 是普通文本，拼进错误前先经过 `deploy.Redact`。
   - `manager.go`：
     - `type Manager struct { Factory; CPU float64; PollInterval, WaitTimeout time.Duration }`；
     - 实现 `Deploy(ctx, deploy.Options) ([]deploy.Result, error)`、`List(ctx, regions, prefix) ([]deploy.Result, error)`、`Delete(ctx, items, prefix) []deploy.Result`，签名与 `deploy.Manager` 一致；
     - 有 `Plan(o deploy.Options, cpu float64) ([]deploy.Endpoint, error)`，做阿里云专属校验；
     - `Deploy` 的并发 worker 模型与 `deploy.Manager.Deploy` 一致，上限为 `o.Concurrency`。
   - `regions.go`：阿里云地域组。
     - domestic：`cn-hangzhou`、`cn-shanghai`、`cn-beijing`、`cn-shenzhen`、`cn-chengdu`、`cn-hongkong`；
     - foreign：`ap-southeast-1`、`ap-northeast-1`、`ap-northeast-2`、`eu-central-1`、`us-east-1`、`us-west-1`；
     - all 为两者合并。
2. **deployOne（阿里云）的流程：**
   1. 调用 CreateFunction，参数：
      - `Runtime=o.Runtime`（默认 `custom.debian12`），`Handler="index.handler"`（自定义运行时会忽略，但字段必填）；
      - `CustomRuntimeConfig{Command:["/code/scf-server"], Port:9000}`；
      - `MemorySize=o.Memory`，`Cpu=m.CPU`，`DiskSize=512`，`Timeout=o.Timeout`，`InternetAccess=true`；
      - `InstanceConcurrency=o.MaxConcurrency`。阿里云要求 1–200，`0` 在 `Plan` 阶段就报错，不沿用腾讯云"0 表示不设置/取消"的含义；
      - 环境变量 `SCFPROXY_TOKEN=o.Token`，`GOMEMLIMIT=<floor(Memory*5/8)>MiB`；
      - `Description="scfproxy"`，`Tags=[managed-by=scfproxy]`。
   2. `isConflict(err)` 为真时，用 GetFunction 复核归属（规则是前缀加 `Description=scfproxy`，通过导出的 `deploy.Managed` 复用）。匹配则标记 `Existed=true`；不匹配就返回错误，不做任何后续写操作。
   3. `Existed` 且指定了 `UpdateCode` 或 `UpdateConfig` 时，合并成一次 UpdateFunction 调用：
      - `UpdateCode` 设置 `Code.ZipFile`，结果标记 `Updated=true`；
      - `UpdateConfig` 设置 `MemorySize`、`Cpu` 和 `InstanceConcurrency`，结果标记 `ConfigUpdated=true`；
      - 两种情况都要**显式带回** GetFunction 读到的 `EnvironmentVariables` 和 `Layers`（取每个 `FunctionLayer.Arn`），避免 `null` 清空它们；
      - 读到的环境变量里没有 `SCFPROXY_TOKEN` 时拒绝更新并报错，防止把不完整的环境变量写回去；
      - `UpdateConfig` 时只按新内存重算 `GOMEMLIMIT`，其他变量（包括已有 token）保持不变；
      - 环境变量含 token，不得写入日志、结果或错误。
   4. 与腾讯云一致，`--update-config` 未显式传 `--memory` 时使用默认值（阿里云 128MB），部署计划会在确认前显示该值。
   5. 等待就绪，超时由 `WaitTimeout` 控制（默认 3 分钟），轮询间隔由 `PollInterval` 控制（默认 2s）：
      - State 为空或 Active 即就绪；本次执行过更新时，还要求 `LastUpdateStatus` 为空或 Successful。非空的 Pending、InProgress 继续轮询；
      - 本次没有更新时忽略 `LastUpdateStatus`，因为历史更新失败不影响旧版本继续服务；
      - State 含 `fail`（忽略大小写），或本次更新后 `LastUpdateStatus=Failed`，立即返回带原因的错误；
      - State 为 Inactive：本次执行过更新就继续轮询；没有更新则立即报错，提示用 `--update-code` 重新部署。
   6. 获取 URL：
      - 用 `listAllTriggers` 按 `NextToken` 取完所有分页（`NextToken` 重复时报错，避免死循环），找 `triggerType=http` 且 `UrlInternet` 非空的触发器，优先 qualifier 为 `LATEST` 的；
      - 没找到且允许创建时（与腾讯云一致，`Updated` 为 true 时不补建），创建 `TriggerName="scfproxy-ws"`、`TriggerType="http"`、`Qualifier="LATEST"` 的匿名 GET 触发器；
      - 创建时 `isConflict(err)` 为真，或错误码为 `LimitExceededError`（并发部署时对方已先建好），就重新 List 一次，找不到 URL 则返回原错误；
      - URL 转换复用 `deploy` 的规则：https→wss、http→ws，**已经是 wss 或 ws 的原样通过**（腾讯云优先读取 `WssExtranetUrl`），保留路径和查询参数，拒绝空主机名、userinfo 和 fragment。在 `deploy` 中导出 `WSURL(raw string) (string, error)` 供两边复用，腾讯云的 `endpointURL` 也改为调用它。
3. **List：**
   - 入口先调用 `deploy.ValidatePrefix`；
   - 用 ListFunctions 加 `Prefix=<prefix>-`、`FcVersion="v3"` 分页（`NextToken`，重复时同样报错退出），只保留 `deploy.Managed` 为真的函数；
   - 对每个匹配的函数再调一次 GetFunction，`Status` 取 `State`，`MaxConcurrency` 取 `InstanceConcurrency`，`EgressIP` 留空；读取失败时 `Status` 填 `-`，错误并入 `URLWarning`；
   - 每个函数的 URL 用不创建模式获取，失败时也并入 `URLWarning`。
4. **Delete：**
   - 先做前缀和描述的静态校验，再 GetFunction 复核归属；`isNotFound` 视为成功；
   - `listAllTriggers` 后逐个 DeleteTrigger，`isNotFound` 视为成功；
   - 最后 DeleteFunction，`isNotFound` 视为成功。
5. **`internal/deploy` 的最小改动：**
   - `files.go`：把 `ResolveRegions` 的主体抽成 `ResolveRegionsWith(regions, area string, domestic, foreign []string)`。原 `ResolveRegions` 改为传入腾讯云地域组，签名和行为都不变。
   - `sdk.go`：把 `SafeError` 中替换环境变量值的部分抽成导出的 `Redact(string) string`，名单加上 3 个 `ALIBABA_CLOUD_*`；`SafeError` 的其他行为不变。
   - `manager.go`：`endpointURL` 内部改用导出的 `WSURL`；新增导出的 `Managed`，供两边复用归属规则。
6. **`cmd/scfproxy/main.go`：**
   - `deploy`、`list`、`delete` 新增 `--provider`，默认 `tencent`，其他值报错。
   - 解析参数后用 `fs.Visit` 收集显式设置的参数。`aliyun` 下未显式设置的参数取阿里云默认值：
     - `--runtime=custom.debian12`
     - `--memory=128`
     - `--timeout=3600`
     - `--max-concurrency=10`
   - 新增 `--cpu`（float，默认 0 表示自动），只对 aliyun 生效；tencent 下显式设置就报错。
     - 自动取值：不小于 `内存GB/2` 的最小 0.05 倍数，且不小于 0.05。128MB 得到 0.1，与实测一致。
     - 计算和校验都换算成整数 milliCPU（必须是 50 的倍数），比例判断用整数比较：`milli*1024 <= memMB*1000` 且 `milli*4096 >= memMB*1000`。不用浮点取模，因为 0.15、0.3 这类合法值会被误判。只在写入 SDK 的 `*float32` 字段时才转换。
   - aliyun 下显式设置 `--fixed-ip`、`--eip-timeout` 或 `--idle-timeout` 时报错，说明阿里云不支持或该参数不适用。
   - 地域组按 provider 选择：tencent 用 `deploy.ResolveRegions`，aliyun 用 `aliyun.ResolveRegions`。
   - 定义 CLI 内部接口：

     ```go
     type cloudManager interface {
         Deploy(context.Context, deploy.Options) ([]deploy.Result, error)
         List(context.Context, []string, string) ([]deploy.Result, error)
         Delete(context.Context, []deploy.Result, string) []deploy.Result
     }
     ```

     `*deploy.Manager` 和 `*aliyun.Manager` 都满足它。`manage()` 的输出和 endpoints 合并/清理逻辑共用，不复制。
   - 部署计划行：tencent 保持现有格式，一个字符都不改；aliyun 单独打印一行，包含 `provider=aliyun` 和 `cpu=`，不打印不适用的 `idle-timeout`。
   - `deploy.Plan` 中腾讯云专属的校验（并发 0–100、`timeout>=idle-timeout`）只在 tencent 下执行；aliyun 走 `aliyun.Plan`。
   - 为了方便测试，`run` 支持注入 manager 工厂（包级变量），测试中替换为假实现，不访问网络。

## 设计边界

- **范围内：** 上述 `internal/deploy/aliyun` 新包、`internal/deploy` 的三处最小改动、`cmd/scfproxy` 的 provider 选择，以及 README。
- **范围外：**
  - `pkg/scfproxy`、`pkg/scfpool`、`internal/server`、`internal/protocol`、`internal/poolfile`、`cmd/scf-server`、`deploy/scf_bootstrap`、`Makefile`；
  - `pool` 子命令；
  - 阿里云固定 IP、自定义域名、日志（SLS）配置。
- **模块职责：**
  - `internal/deploy`：腾讯云实现，以及与云无关的工具（endpoints 文件、地域解析骨架、URL 转换、探测、脱敏）；
  - `internal/deploy/aliyun`：只负责阿里云 FC 3.0 API 的编排，依赖 `internal/deploy` 的通用类型；
  - `cmd/scfproxy`：参数解析、provider 选择和输出。
- **接口契约：**
  - 新增：`aliyun.API`、`aliyun.Factory`、`aliyun.NewSDKFactoryFromEnv`、`aliyun.Manager`（Deploy / List / Delete）、`aliyun.Plan`、`aliyun.ResolveRegions`、`aliyun.AutoCPU`、`deploy.ResolveRegionsWith`、`deploy.WSURL`、`deploy.Managed`、`deploy.Redact`。
  - 保持不变：`deploy.Manager`、`deploy.SCFAPI`、`deploy.Options` 的已有字段、`deploy.ResolveRegions`、`scfpool.*` 的全部导出签名。
  - CLI 新增 `--provider` 和 `--cpu`，不加 `--provider` 时的行为与当前一致。
- **数据边界：** 无数据迁移。endpoints 文件格式不变；`pool.json` 不涉及。
- **依赖边界：**
  - 新增三个阿里云 SDK 直接依赖，只被 `internal/deploy/aliyun` 导入；
  - 禁止 `pkg/scfproxy` 和 `cmd/scf-server` 的依赖图引入它们；
  - 不升级现有依赖。如果 `go mod tidy` 被迫升级已有依赖，必须在 task 备注中说明原因。
- **最小改动：** 不重构腾讯云实现，不移动目录，不改公共 API 命名。回滚方式：revert 本分支的提交即可。

## 架构设计

```mermaid
flowchart TD
    CLI["cmd/scfproxy manage()"] -->|--provider tencent| TM["deploy.Manager (腾讯云 SCFAPI)"]
    CLI -->|--provider aliyun| AM["aliyun.Manager (FC 3.0 API)"]
    TM --> Shared["deploy: Result / Endpoint / MergeEndpoints / WSURL / Managed / SafeError"]
    AM --> Shared
    CLI --> Shared
    Probe["check / bench / concurrency"] --> Endpoints["endpoints.txt (wss://)"]
    Shared --> Endpoints
```

## 架构决策 ADR

### ADR-1: 新增并列的阿里云 Manager，不重构腾讯云实现
**上下文：** `deploy.SCFAPI` 直接使用腾讯云 SDK 的请求和响应类型，`deploy.Manager` 的约 600 行逻辑都基于这些类型；`scfpool` 还把 `SCFAPI` 和 `Factory` 作为公开类型导出。
**决策：** 新建 `internal/deploy/aliyun`，在其中实现与 `deploy.Manager` 签名一致的 Deploy / List / Delete。CLI 通过一个只有三个方法的内部接口分派到两边。
**理由：** 腾讯云代码零改动，已有测试和 v0.1.0 公开 API 不受影响；两朵云在 API 形态、状态模型、触发器模型和固定 IP 模型上差异很大，强行抽象出通用的底层 API 接口收益很低。
**替代方案：** 把 `SCFAPI` 抽象成与云无关的 provider 接口（Create / Get / EnsureURL / List / Delete），腾讯云和阿里云各实现一份 → 拒绝原因：需要重写腾讯云 Manager 和它的测试，并牵动 `scfpool` 的公开类型，回归面大；而 pool 本期不支持阿里云，这个抽象暂时用不上。
**影响：** 两个 Manager 中"并发 worker、归属复核"等编排逻辑会有少量重复（大约几十行）。后续如果 pool 也要支持阿里云，再评估统一抽象。
**状态：** 候选（待审查后采纳）

### ADR-2: 本期不支持阿里云固定出口 IP 和 pool
**上下文：** 阿里云的固定 IP 需要函数绑定 VPC，再配公网 NAT 网关、EIP 和 SNAT 条目，并关闭默认网卡公网访问；NAT 网关会持续计费。这和腾讯云"函数级开关、平台分配 EIP"的模型完全不同。
**决策：** aliyun 下拒绝 `--fixed-ip` 和 `--eip-timeout`，`pool` 子命令不加 `--provider`。
**理由：** 控制范围和费用风险。固定 IP 的设计（例如"同一个 NAT 上换 EIP"还是"跨地域重建函数"）需要单独实测和决策。
**替代方案：** 本期顺带实现 VPC / NAT / EIP 编排 → 拒绝原因：需要额外的 VPC SDK 和权限，涉及常驻计费资源，用户也尚未决定是否接受 NAT 费用。
**影响：** 阿里云只能使用动态出口。
**状态：** 候选

### ADR-3: 直接启动二进制，复用现有 zip
**上下文：** `scf_bootstrap` 用的是相对路径 `exec ./scf-server`，而阿里云自定义运行时的工作目录没有文档保证。
**决策：** 设置 `CustomRuntimeConfig.Command=["/code/scf-server"]`（代码解压到 `/code`），通过环境变量设置 `GOMEMLIMIT`。zip 包内容和 `loadPackage` 的校验都保持不变。
**理由：** 实测这样可行，一个包同时服务两朵云，不需要新的打包目标。
**替代方案：** 新增一个阿里云专用启动脚本或打包目标 → 拒绝原因：增加构建产物和维护成本，却没有功能收益。
**影响：** 阿里云函数的 `GOMEMLIMIT` 由 CLI 按内存计算（128MB 对应 80MiB），与腾讯云启动脚本中固定的 40MiB 不同。
**状态：** 候选

## 安全与性能

- **安全：**
  - 凭证只从环境变量读取，不落盘，不出现在输出中；
  - SDK 错误在 aliyun 包边界统一转换为只含 Code 和 RequestId 的错误；
  - `SafeError` 再做一次环境变量值的替换；
  - 不开启 SDK 调试输出，README 提示不要设置会让 tea 输出调试日志的环境变量；
  - 所有写操作（更新、删除、补建触发器）都先复核名称前缀和 `Description=scfproxy`；
  - 匿名触发器只放行 GET；
  - 本地默认不访问云，只有显式执行子命令才会访问。
- **性能：**
  - 创建并发沿用 `--concurrency`（默认 8）；
  - 上传 zip 约 3MB，base64 后约 4MB，远低于 100MB 限制；
  - ReadTimeout 设为 120s，避免上传超时。

## 测试与部署

- **测试：**
  - `internal/deploy/aliyun` 使用假 API 做表驱动单元测试，覆盖所有核心场景和错误码分支；
  - `cmd/scfproxy` 通过注入的假 manager 测 provider 选择、默认值、参数冲突和地域组；
  - 现有测试全部保持通过；
  - `make test`（race）和 `make lint`；
  - `! go list -deps ./pkg/scfproxy ./cmd/scf-server | grep -q alibabacloud` 退出码为 0。
- **部署 / 验收（HITL）：** 用户确认后，在 cn-hangzhou 依次执行：
  1. `deploy --provider aliyun`
  2. `check`
  3. `list`
  4. `deploy --update-code`，再跑一次 `check`，确认 token 没有被更新清空
  5. `deploy --update-config --memory 256 --max-concurrency 20`，再跑一次 `check`
  6. `delete`
  7. `list`，确认结果为 0

  记录耗时和结果，并写入 README 的实测章节。
