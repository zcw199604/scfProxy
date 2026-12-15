# 变更提案: 部署 CLI 支持阿里云函数计算 FC 3.0

## 需求背景

scfproxy 目前只能在腾讯云 SCF 上部署函数端。2026-12-15 在阿里云 cn-hangzhou 做了实测：用一次性工具部署现有的 `dist/scf-server.zip`，**函数端代码和客户端库都不用改**，WS 隧道就能正常工作，部分指标还明显优于腾讯云：

| 指标 | 阿里云杭州 | 腾讯云广州 |
|---|---|---|
| 创建函数并拿到 URL | 2.4s | 约 27s（含 EIP） |
| 冷启动 + 握手 | 865ms，热实例 150–270ms | 200–650ms |
| 下行（关闭客户端限速） | 6–14 MB/s | 650KB–1MB/s |
| 上行（关闭客户端限速） | 0.9–1.5 MB/s | 未测出 |
| 单实例多并发 | 10 条隧道落在同一实例 | 相同 |
| 不发 Ping 时的空闲断开 | 5 分钟内平台未断开 | 60s 断开 |
| 10 分钟长连接（每 10s 一次 HEAD） | 正常 | 未测 |

实测配置：`custom.debian12`，启动命令 `/code/scf-server`，监听端口 9000，128MB / 0.1 vCPU，`instanceConcurrency=10`，`timeout=3600`，匿名 HTTP 触发器。

现在缺的是部署管理：`deploy`、`list`、`delete` 只能调用腾讯云 SDK，阿里云函数只能手动创建。

## 变更内容

1. `deploy`、`list`、`delete` 新增 `--provider tencent|aliyun`，默认 `tencent`，现有行为完全不变。
2. 新增阿里云 FC 3.0 部署实现：创建、更新、列出、删除函数，创建匿名 HTTP 触发器，读取 wss 地址。
3. 阿里云使用独立的地域组、默认参数和参数校验。
4. 错误输出脱敏范围扩展到阿里云凭证。
5. 补充 README 的阿里云章节和实测结果。

## 范围边界

- **范围内：**
  - CLI 子命令 `deploy`、`list`、`delete` 的阿里云实现；
  - 阿里云凭证读取和错误脱敏；
  - 地域组；
  - 单元测试（使用假接口）；
  - 一次人工上云验收；
  - README 更新。
- **范围外：**
  - 阿里云固定出口 IP：需要 VPC、NAT 网关和 EIP，模型和计费都不同，另立方案包；
  - `pool` 子命令和 `pkg/scfpool` 的阿里云支持；
  - 自定义域名绑定；
  - `pkg/scfproxy` 客户端库与 `cmd/scf-server` 函数端的任何改动；
  - 腾讯云实现的重构。

## 影响范围

- **模块：**
  - `internal/deploy`：地域解析小幅扩展、`SafeError` 脱敏扩展；
  - 新增 `internal/deploy/aliyun`；
  - `cmd/scfproxy`：增加 provider 选择。
- **文件：**
  - `internal/deploy/files.go`
  - `internal/deploy/sdk.go`
  - `internal/deploy/aliyun/*.go`（新增）
  - `cmd/scfproxy/main.go`
  - `cmd/scfproxy/main_test.go`
  - `README.md`
  - `go.mod`、`go.sum`
- **API：** 不修改 `pkg/` 下的任何导出 API。CLI 新增 `--provider`，默认值保持兼容。
- **数据：** endpoints 文件格式不变，阿里云地址同样以 `wss://` 写入，注释带地域和函数名。
- **依赖：** 新增 `github.com/alibabacloud-go/fc-20230330/v4`、`github.com/alibabacloud-go/darabonba-openapi/v2`、`github.com/alibabacloud-go/tea` 三个直接依赖，只被部署 CLI 引入。

## 核心场景

### 需求: 阿里云部署
**模块：** internal/deploy/aliyun、cmd/scfproxy

#### 场景: 新建函数
用户设置了 `ALIBABA_CLOUD_ACCESS_KEY_ID`、`ALIBABA_CLOUD_ACCESS_KEY_SECRET` 和 `SCFPROXY_TOKEN`，执行 `scfproxy deploy --provider aliyun -r cn-hangzhou --yes`：
- 创建 `scfproxy-cn-hangzhou-1`：
  - `custom.debian12`，命令 `/code/scf-server`，端口 9000；
  - 128MB、0.1 vCPU、并发 10、超时 3600s；
  - 环境变量包含 `SCFPROXY_TOKEN` 和 `GOMEMLIMIT`；
  - `Description=scfproxy`，标签 `managed-by=scfproxy`。
- 创建匿名、仅允许 GET 的 HTTP 触发器，并开启公网访问。
- 把 `urlInternet` 从 https 转成 wss，合并写入 endpoints 文件，输出"成功"行。

#### 场景: 函数已存在
同名函数已存在，且没有指定 `--update-code` 或 `--update-config`：
- 先复核归属：名称前缀匹配，且 `Description=scfproxy`。归属不匹配就报错，不创建触发器。
- 归属匹配时，读取已有的 HTTP 触发器 URL；没有就补建。代码、配置和 token 都不改动。

#### 场景: 更新代码或配置
指定 `--update-code` 和/或 `--update-config`：
- 先复核归属，再调用 UpdateFunction：
  - `--update-code` 只更新代码；
  - `--update-config` 只更新内存、vCPU、并发，以及随内存变化的 `GOMEMLIMIT`；
  - 已有的 `SCFPROXY_TOKEN`、其他环境变量和层都保持不变。
- 等待 `lastUpdateStatus=Successful` 后再读取 URL。

#### 场景: 参数不适用于阿里云
- `--provider aliyun` 同时传了 `--fixed-ip`，或显式传了 `--idle-timeout`：在任何云调用之前报错。
- 内存、vCPU、超时、并发不满足阿里云约束：在任何云调用之前报错。

### 需求: 阿里云列出与删除
**模块：** internal/deploy/aliyun、cmd/scfproxy

#### 场景: 列出
`scfproxy list --provider aliyun -a domestic`：
- 分页列出名称以 `<prefix>-` 开头且 `Description=scfproxy` 的函数；
- 每行输出地域、函数、状态、wss URL 和单实例并发。

#### 场景: 删除
`scfproxy delete --provider aliyun -r cn-hangzhou --yes`：
- 删除前重新执行 GetFunction 复核归属；
- 先删除该函数的全部触发器，再删除函数；
- 函数或触发器已经不存在时视为成功；
- 清理 endpoints 文件中对应的地址。

### 需求: 兼容与安全
**模块：** cmd/scfproxy、internal/deploy

#### 场景: 默认 provider
不传 `--provider` 时，所有现有命令、默认值和输出都与当前版本一致，现有测试全部通过。

#### 场景: 错误脱敏
阿里云 SDK 返回错误时，CLI 只输出"阿里云 API 错误 <Code> (RequestId: <id>)"，并把以下环境变量的值替换为 `[已隐藏]`：
- `ALIBABA_CLOUD_ACCESS_KEY_ID`
- `ALIBABA_CLOUD_ACCESS_KEY_SECRET`
- `ALIBABA_CLOUD_SECURITY_TOKEN`
- `SCFPROXY_TOKEN`

## 风险评估

- **风险：** 默认域名 `fcapp.run` 官方定位为"仅用于测试"，长期稳定性没有保证。
  **缓解：** README 写明这一点，并提示生产环境可以绑定自定义域名（本方案不实现）。
- **风险：** 匿名触发器意味着任何人都可以发起 WS，认证失败前仍可能占用实例。
  **缓解：** 与腾讯云一致，依赖带内 HMAC 认证和高熵 token，README 提示不要公开 URL。
- **风险：** 新增三个 SDK 依赖，扩大了供应链面。
  **缓解：** 固定版本（fc v4.8.4、openapi v2.2.6、tea v1.5.4），只在部署 CLI 中引入；`pkg/scfproxy` 的依赖图不变，用 `go list -deps` 验证。
- **风险：** 上云验收会创建计费资源。
  **缓解：** 验收任务标为 HITL，由用户确认后执行，结束时删除，并用 `list` 核实数量为 0。
- **风险：** 新建触发器后，平台约有 10s 缓存更新期，立即连接可能失败。
  **缓解：** README 说明 `check` 失败时稍后重试。实测中立即可用。
- **风险：** `UpdateFunction` 会把没设置的环境变量和层发送为 `null`，可能清空线上 token。
  **缓解：** 更新时显式带回已有值，读不到 token 就拒绝更新；上云验收时更新后再跑 `check` 确认。
