# scfproxy

Go 的腾讯云 SCF WebSocket 出口隧道，包含核心库、云函数服务端及第 2 阶段部署管理 CLI。模块为 `github.com/zcw199604/scfproxy`，要求 Go 1.23 或更新版本。隧道运行时第三方依赖只有 `github.com/coder/websocket`，部署 CLI 另使用腾讯云 common/scf SDK；`gorilla/websocket` 仅用于兼容性测试。

部署管理 CLI 支持腾讯云 SCF 和阿里云函数计算 FC 3.0，默认使用腾讯云。

## 架构

```text
Go 业务程序 → scfproxy.DialContext → ws/wss 函数 URL → scf-server → 目标 TCP
```

一条 WS 承载一条 TCP 连接，不多路复用，也不做 HTTP 请求打包。TLS 在业务客户端与目标之间协商，隧道传输原始字节，因此支持 HTTPS、TLS ALPN HTTP/2、SSE 和 WebSocket。函数进程监听 `0.0.0.0:9000`，endpoint 的路径和查询参数原样用于建连；认证完全在 WS 内进行，不依赖平台转发认证头。目标地址、DNS 和 TCP 拨号发生在服务端。

## 快速接入其他 Go 项目

下面片段放在返回 `error` 的业务函数中；普通模式和固定 IP 模式二选一，再接入共用的 HTTP/WebSocket 客户端。完整可编译示例见 [example_test.go](pkg/scfproxy/example_test.go)，Example 只检查编译，不在测试中执行网络或云调用。普通隧道库不需要腾讯云凭证，自动补位才需要。

普通模式（导入 `context`、`os` 和 `github.com/zcw199604/scfproxy/pkg/scfproxy`）：

```go
ctx := context.Background() // 实际应用可改用自己的生命周期ctx
p, err := scfproxy.New(scfproxy.Config{
    EndpointsFile: "endpoints.txt",
    Token: os.Getenv("SCFPROXY_TOKEN"),
})
if err != nil { return err }
defer p.Close()
```

固定 IP 模式及可选自动补位（另导入 `log` 和 `github.com/zcw199604/scfproxy/pkg/scfpool`）：

```go
ctx, cancel := context.WithCancel(context.Background())
defer cancel()
packageData, err := os.ReadFile("dist/scf-server.zip")
if err != nil { return err }
mgr, err := scfpool.NewManagerFromEnv(scfpool.Options{
    PoolFile: "pool.json",
    Regions: []string{"ap-shanghai", "ap-beijing", "ap-chengdu"},
    Size: 2,
    Token: os.Getenv("SCFPROXY_TOKEN"),
    Package: packageData, // 默认64MB、单实例并发10
})
if err != nil { return err }
if err := mgr.Init(ctx); err != nil { return err } // 空池才创建；已有池保留主用
p, err := scfproxy.New(scfproxy.Config{
    PoolFile: "pool.json",
    Token: os.Getenv("SCFPROXY_TOKEN"),
    OnSwitch: func(old, next scfproxy.EndpointInfo, reason string) {
        log.Printf("出口切换 %s -> %s: %s", old.EgressIP, next.EgressIP, reason)
        // 库已异步调用OnSwitch，补位器内部串行，无需再创建协程。
        if _, err := mgr.Replenish(ctx); err != nil { log.Printf("自动补位失败: %v", err) }
    },
})
if err != nil { return err }
defer p.Close()
// 业务确认IP被封时才调用p.Switch(reason)，临时故障不会自动切到备用。
```

只使用已存在的固定池、不自动补位时，仅需 `scfproxy.New(scfproxy.Config{PoolFile: "pool.json", Token: os.Getenv("SCFPROXY_TOKEN")})`，无需 Manager、代码包或云凭证。自动补位的创建/删除会产生云资源操作，凭证从腾讯云环境变量读取。

两种模式共用以下客户端代码，导入 `net/http`、`coder "github.com/coder/websocket"`、`gorilla "github.com/gorilla/websocket"`：

```go
transport := p.Transport()
defer transport.CloseIdleConnections()
httpClient := &http.Client{Transport: transport} // HTTP/HTTPS、HTTP/2、SSE
req, err := http.NewRequestWithContext(ctx, http.MethodGet, "https://example.com/", nil)
if err != nil { return err }
resp, err := httpClient.Do(req)
if err != nil { return err }
// SSE可在此逐段读取resp.Body，无需等待完整响应。
resp.Body.Close()

gorillaDialer := gorilla.Dialer{NetDialContext: p.DialContext}
g, _, err := gorillaDialer.DialContext(ctx, "wss://example.com/ws", nil)
if err != nil { return err }
defer g.Close()
c, _, err := coder.Dial(ctx, "wss://example.com/ws", &coder.DialOptions{HTTPClient: httpClient})
if err != nil { return err }
defer c.Close(coder.StatusNormalClosure, "")
```

请把示例请求地址替换为业务自己的 HTTP/WS 地址。

`endpoints.txt` 每行一个 `wss://` 或 `ws://` 地址；忽略空行和去掉首尾空白后以 `#` 开头的行。与 `Endpoints` 合并，顺序保留。线上应使用 `wss://`，本地测试使用 `ws://`。

`DialContext(ctx, network, addr)` 接受 `tcp`、`tcp4`、`tcp6` 和 `host:port`。代理模式的协议仅包含目标地址，最终 IP 地址族由服务端 DNS 结果决定；需要限定地址族时请传入相应 IP。Bypass 使用普通 `net.Dialer`，遵从传入的网络类型。返回的连接支持并发 Read/Write/Close、读写 deadline；拨号 ctx 仅控制建连与握手，不控制已交付连接的寿命。`Transport()` 克隆 `http.DefaultTransport`，关闭环境 HTTP 代理，启用 `ForceAttemptHTTP2`，无需额外设置 TLS 跳过验证。

## 客户端配置

| 字段 | 默认 / 说明 |
| --- | --- |
| `Endpoints`、`EndpointsFile` | 合并后必须至少一个有效 ws/wss URL |
| `Token` | 必填，与服务端一致 |
| `Strategy` | `Random`；`StickyByHost` 使用小写目标 host 的 FNV-1a 哈希定位，冷却时向后顺延 |
| `Bypass` | 精确主机名（忽略大小写与末尾点）、`*.suffix`（仅子域名）、CIDR、IP；不为域名的 CIDR 匹配额外解析 DNS |
| `DialTimeout` | 15s，WS 建连和握手整体预算，重试共享预算 |
| `MaxRetries` | 2，最多换两个 endpoint；失效预热连接额外在同一出口重建一次，不计入此次数 |
| `EndpointCooldown` | 30s；出口建连/握手传输失败及内部 `DialTimeout` 到期进入冷却；调用方取消/截止或 Proxy 关闭不冷却。优先健康出口，再按冷却到期时间从早到晚尝试其余出口，仍受 `MaxRetries` 约束；拨号成功后清除冷却 |
| `MaxMessageSize` | 64 KiB，上行单条二进制消息上限，最大 256 KiB |
| `MaxMessagesPerSecond` | 10，上行消息速率，容量为 1 的令牌桶 |
| `MaxBytesPerSecond` | 128 KiB/s，上行字节速率；与消息速率共同限制，允许首条消息的有限突发 |
| `DisableRateLimit` | false；true 同时关闭上行消息和字节限速 |
| `CoalesceDelay` | 2ms，从首个小包起计时；缓冲满立即发送 |
| `PingInterval` | 30s；负值关闭 Ping |
| `Prewarm` | 0，关闭预热；大于 0 时后台维持指定总数的未握手连接，轮流分配到健康 endpoint |
| `PrewarmMaxIdle` | 4 分钟，从 WS 建立开始计时；过期关闭重建 |
| `Logger` | nil，静默；可传入 `*slog.Logger` |

**零值约定：**上述有非零默认值的字段，0 表示使用默认值。原需求同时要求 `MaxMessagesPerSecond=0` 不限、`PingInterval=0` 关闭和非零默认值，普通 Go 配置字段无法区分“未填写”和“显式赋 0”；因此使用 `DisableRateLimit=true` 和 `PingInterval<0` 显式关闭。`Token` 与 endpoint 无法省略。负数重试次数、负数延时、无效消息大小等会返回配置错误。

Write 先把数据送入有界缓冲，上行泵按合并延时、分片大小、消息速率和字节速率发送；等待限速令牌期间继续合并小包，缓冲满后才阻塞形成背压；写入受到背压和 WriteDeadline 约束。Write 成功表示数据已被隧道接受，不表示对端已确认。空闲的小包也会自动发出。Close 尝试 flush 已接受的数据，最多等待 `DialTimeout`，然后关闭双方；网络错误或平台强制断开时无法保证送达。不实现 TCP 半关闭。

WS 连接及首条握手响应各由单个常驻读取器消费，预热时也持续处理 Ping/Pong。取出预热连接先停止其保活任务、等待正在进行的 Ping 完成，再发送目标握手；取出后异步补池。Random 优先复用池中任意健康 endpoint 的预热连接；Sticky 仅取其当前选择 endpoint 的连接，无对应预热连接时直接新建。Proxy.Close 关闭池和活动隧道并等待后台任务结束。重复 Close 安全。

仅 WS 建连和握手传输/格式错误换 endpoint 重试。服务端明确返回失败时立即返回 `*scfproxy.HandshakeError{Code, Message}`，可用 `errors.As` 判断；不会重放已开始的业务 TCP 流量。

## 服务端及协议

本地启动（`-allow-private` 仅用于访问本机测试目标）：

```bash
export SCFPROXY_TOKEN='请自行设置足够随机的共享令牌'
go run ./cmd/scf-server -addr 127.0.0.1:9000 -allow-private
```

Token 为空时拒绝启动。普通 HTTP 请求（包括 `/healthz`）返回 `200 ok`。使用 `log/slog` 记录连接、目标、结束原因及双向字节数，不记录 token 或签名。SIGTERM/SIGINT 会停止隧道并执行 HTTP Shutdown。

| 参数 | 默认 |
| --- | --- |
| `-addr` | `0.0.0.0:$PORT`，PORT 默认 9000 |
| `-allow-private` | false |
| `-handshake-timeout` | 10s，首消息开始后的完整读取超时，以及握手回复写入超时 |
| `-prewarm-timeout` | 5m，等待首条消息的最长时间 |
| `-dial-timeout` | 10s，DNS 查询和目标拨号共用预算 |
| `-max-message-size` | 65536，下行分片，最大 262144 |
| `-max-messages-per-second` | 0，下行不限消息数 |
| `-max-bytes-per-second` | 0，下行不限字节数 |

严格的“建连后 10 秒内必须收到握手”与“目标尚未确定的 4 分钟预热池”互相冲突。本实现用 `PrewarmTimeout` 控制首消息等待，首消息头到达后再施加 `HandshakeTimeout`，并限制握手消息为 4096 字节。需要严格 10 秒认证窗口时设置 `-prewarm-timeout=10s`，同时禁用预热或缩短客户端 `PrewarmMaxIdle`。客户端 `PrewarmMaxIdle` 必须小于服务端 `prewarm-timeout`，默认分别为 4 分钟和 5 分钟。取出的预热连接发生握手传输错误时，立即在同一 endpoint 新建连接重试一次，不计入 `MaxRetries`，也不冷却该 endpoint；只有新建连接仍失败才进入冷却和换出口重试。

客户端第一条文本消息为：

```json
{"v":1,"target":"example.com:443","ts":1700000000,"nonce":"随机16字节的小写hex","sign":"HMAC-SHA256的小写hex"}
```

拨号先检查所有解析结果，再按 IPv4 优先、IPv6 其后的顺序直接拨 IP。每个 IP 分配 `min(剩余预算, max(剩余预算/剩余IP数, 2s))` 的超时，避免单个黑洞地址耗尽全部预算。失败回复与 slog 日志包含脱敏的 DNS 原因、已尝试 IP 及错误；禁止地址会说明解析 IP 和禁止类别，不包含 token 或签名。

签名原文为 UTF-8 `v|target|ts|nonce`，版本与 Unix 秒为十进制，无末尾换行。服务端校验版本、±300 秒时差、16 字节 nonce 和 HMAC（常量时间比较），使用有到期时间、最多 65536 项的进程内缓存防重放。成功回复文本形如 `{"ok":true,"instance":"0123456789abcdef","active":1}`，兼容旧版只含 `ok` 的握手；失败返回 `ok:false` 及 `auth_failed`、`bad_request`、`forbidden_target` 或 `dial_failed`。然后只允许二进制消息作为 TCP 字节流，正常关闭使用 WS 1000。

服务端先解析目标，**检查所有解析结果后直接拨号已检查的 IP**，拒绝混有禁用地址的 DNS 结果，避免二次解析造成 DNS rebinding。默认拒绝 unspecified、loopback、RFC1918、link-local（包括元数据地址）、100.64.0.0/10、组播、IPv6 ULA 以及相应 IPv4-mapped 地址。`AllowPrivate` 会放开这些限制，只用于本地可信测试。

## 构建与验证

```bash
make test           # go test -race -count=1 ./...
make lint           # go vet 与 gofmt 检查
make build-server   # linux/amd64、CGO_ENABLED=0、trimpath、-s -w
make package-server # dist/scf-server.zip
```

zip 根目录仅包含 `scf-server` 与可执行的 `scf_bootstrap`；启动脚本执行 `exec ./scf-server`。需要本机 `zip` 命令。云服务部署管理请使用下文的独立 CLI。

所有测试仅使用动态本地端口：HTTP/HTTPS+HTTP2、SSE 分段读取、coder/gorilla WS、大于 2 MiB 的双向随机数据及实际 WS 消息长度、认证拒绝不重试、私网过滤、Bypass、失败出口冷却、预热复用/Ping/关闭、deadline、合并及 Close flush、签名与地址规则。

## 已知限制

- 每个新 TCP 流仍需独立 WS，预热会占用连接和费用。已在广州64MB实测确认请求多并发可让多条 WS 共享实例；实例异常会同时中断其承载的连接，参见“单实例多并发”。
- 平台单消息 256 KiB、约 128 KiB/s、10 QPS 限制应结合实际套餐确认；Ping 等控制帧也可能计入平台限制，建议留出余量。下行限制可独立设置。
- 平台空闲超时及函数最长执行时间仍可能断开连接。Ping 不能延长函数执行上限；业务方负责重连和流恢复，库不会自动重放已发送业务数据。
- nonce 缓存仅在一个服务端进程有效，无法提供跨 SCF 实例防重放保证。保持时钟同步、使用高熵 token。
- 已有用户提供的广州地域实测，详见“实测结果”；其他地域、限额边界及长时间运行行为仍需验证。
- 没有本地 HTTP/SOCKS5 监听端口或 HTTP 打包转发。

## 第 2 阶段：部署和管理 CLI

```bash
make package-server
make build-cli
./dist/scfproxy -h
./dist/scfproxy deploy -h
```

`make deploy` 只提示打包及手动运行步骤，不自动调用腾讯云。CLI 的部署管理代码使用按地域创建的 `SCFAPI` 接口，测试全部使用假接口；SDK 客户端构造不会发送网络请求。仅当用户手动执行对应命令时才访问云或检测目标。

凭证只能通过环境变量提供，CLI 不保存凭证，也不输出 SDK 可能回显请求内容的错误消息：

```bash
export TENCENTCLOUD_SECRET_ID='你的SecretId'
export TENCENTCLOUD_SECRET_KEY='你的SecretKey'
# 使用临时凭证时再设置 TENCENTCLOUD_SESSION_TOKEN
# token 只保存在当前环境，客户端和云函数必须使用同一个值
export SCFPROXY_TOKEN="$(./dist/scfproxy gen-token)"
```

`gen-token` 输出 32 字节随机值的 64 字符 hex，不写文件。请自行通过安全渠道保存共享 token；不要把环境变量文件或 shell 历史中的真实密钥提交到仓库。腾讯云凭证只供部署管理使用，业务客户端仅需 `SCFPROXY_TOKEN` 与 endpoints 文件。

部署例子（**执行会创建计费云资源**）：

```bash
./dist/scfproxy deploy -r ap-guangzhou,ap-shanghai -n 1 -o endpoints.txt
./dist/scfproxy deploy -a foreign -n 1 --runtime CustomRuntime --yes
# 更新已有且属于本工具的函数代码
./dist/scfproxy deploy -r ap-guangzhou --update-code --yes
```

`-r` 显式指定地域，或 `-a domestic|foreign|all` 选择预设地域组，两者互斥。domestic 包括北京、成都、广州、上海、南京和香港；foreign 包括新加坡、曼谷、首尔、东京、法兰克福、弗吉尼亚及硅谷，all 合并二者。显式地域允许未来新增地域名，不限制为预设列表。

函数名为 `<prefix>-<region>-<i>`，索引从 1 开始。默认参数为：

| 参数 | 默认 / 说明 |
| --- | --- |
| `--prefix` | scfproxy；字母开头、字母数字或 `-`/`_`、结尾为字母数字；完整函数名 2–60 字符 |
| `-n` | 每地域 1 个函数 |
| `--package` | dist/scf-server.zip；检查根目录仅有两个非空可执行文件 |
| `--runtime` | Go1；创建时可改 CustomRuntime；代码更新沿用现有 Runtime |
| `--update-code` | false；更新已有且名称前缀、Description 均匹配的函数代码 |
| `--update-config` | false；更新归属匹配函数的内存及单实例并发配置，可与 update-code 同用 |
| `--max-concurrency` | 10；范围 0–100，创建时显式 0 不设置，update-config 时显式 0 取消多并发 |
| `--timeout` | 900 秒；必须不小于 idle-timeout |
| `--idle-timeout` | 600 秒；必须为正数，实际平台范围待确认 |
| `--memory` | 64 MB；已在广州验证 WS Web 函数创建及运行成功 |
| `--concurrency` | 8；最多同时进行的函数创建流程 |
| `--wait-timeout` | 3 分钟；每个函数等待 Active 的总超时 |
| `-o` | endpoints.txt；成功地址合并去重，附加地域/函数名注释，权限 0644 |
| `--yes` | 跳过交互确认；非交互环境必须显式提供 |

`deploy --memory`、pool 创建类子命令的 `--memory` 及 `scfpool.Options.Memory` 的零值默认均为 64MB。本地实测经隧道不限速下载 100MB + 上传 20MB，scf-server 最大常驻内存为 17.4MB；这是单实例单连接基线，函数端不做 TLS，每条隧道缓冲区固定，内存不随传输量增长。多并发时总内存会随连接数增加。64MB 资源费约为 128MB 的一半；64MB 的 WS Web 函数已在广州验证创建及运行成功。

`scf_bootstrap` 启动前默认设置 `GOMEMLIMIT=40MiB`，为 Go 运行时设置软内存上限，给进程其他内存及平台开销留出余量；可通过同名环境变量覆盖。它不等同于进程常驻内存的硬限制。打包保留启动脚本的可执行权限。

创建请求采用 `Namespace=default`、`Type=HTTP`、`ProtocolType=WS`、Description 为 `scfproxy` 和 `managed-by=scfproxy` 标签，关闭自动创建 CLS 主题和索引。等待状态 Active 后获取或创建 `func_url` HTTP 触发器，关闭平台 URL 认证、打开公网访问；隧道内仍必须通过 HMAC 认证。创建触发器遇到 FailedOperation 每隔 5 秒重试，最多 10 次。识别函数 URL 时不依赖 TriggerName（平台可能改写为 URL ID），选择带有效外网地址的 HTTP 触发器，多个时优先 `$LATEST`。优先读取 `WssExtranetUrl`，为空才将 `ExtranetUrl` 的 https/http 转为 wss/ws，保留路径和查询参数。

默认同名函数存在时不覆盖代码、运行时、规格或 token，只读取/补建函数 URL。加 `--update-code` 时，先校验名称以 `<prefix>-` 开头且 Description 精确为 `scfproxy`，再调用 UpdateFunctionCode 更新 zip，等待 Active 后读取现有函数 URL。SDK 的 UpdateFunctionCode 没有 Runtime 字段，因此沿用现有 Runtime 和 Handler；此参数不更新环境变量、token、内存或超时。`--update-config` 使用相同归属校验，仅更新内存与请求多并发配置；其他配置需单独管理或先 delete 再 deploy。多函数部分失败会输出逐项结果并返回非零退出码，已创建的函数不会自动回滚；请用 list 核查，按需删除。endpoints 文件只保存地址及注释，不含 token。文件合并采用同目录临时文件原子替换；不支持多个 CLI 进程同时编辑同一文件。

列表和删除：

```bash
./dist/scfproxy list -a all
./dist/scfproxy delete -r ap-guangzhou --prefix scfproxy -o endpoints.txt
# 自动化环境必须显式确认
./dist/scfproxy delete -a foreign --yes -o endpoints.txt
```

list 分页查询并且只展示名称以 `<prefix>-` 开头、Description **精确等于** `scfproxy` 的函数，尽量读取 URL；URL 查询失败会单独提示。delete 先展示同样的清单，确认后再次核对描述，仅删除匹配资源；平台要求时先解绑触发器。成功删除后清理 endpoints 文件中的相应地址及紧邻的自动生成注释；无法获取 URL 时会提示手工核查文件。

出口检测：

```bash
./dist/scfproxy check -f endpoints.txt --target https://api.ipify.org -c 4
```

每个 endpoint 使用独立单出口 Proxy，输出建连+带内握手耗时、从请求开始计的首字节耗时（含隧道/TLS）、HTTP 状态和响应正文前 100 字节。单项预算为 30 秒，失败逐项显示并最终返回非零退出码；不跟随重定向。建连时间包含冷启动影响，但也包含网络和目标 TCP 拨号，不能视为纯平台冷启动时间。

下载、上传和空闲测试：

```bash
./dist/scfproxy bench -f endpoints.txt --bytes 10MB
./dist/scfproxy bench -f endpoints.txt --bytes 10MiB --no-rate-limit
./dist/scfproxy bench -f endpoints.txt --hold 12m --bytes 1MB
# 本地或自有测试目标可覆盖默认URL
./dist/scfproxy bench --download https://example.com/download --upload https://example.com/upload
```

默认下载 `https://mirrors.aliyun.com/ubuntu/ls-lR.gz`（实测约 39MB），所有下载（含 hold 后请求）最多读取 `--bytes` 指定字节数便停止并关闭响应体；目标提前结束时按实际读取量统计。没有可靠的公共上传默认目标，必须显式指定 `--upload URL`，否则跳过上传并提示。`MB` 为十进制，`MiB` 为二进制。每项单独输出实际字节数、总耗时及 B/s，包含建连及响应等待。非 2xx 状态作为警告显示，不清零已读取字节；I/O 错误仍报错并保留已读取量。上传计数为 HTTP Transport 从请求体实际读取的字节数，不代表目标应用已消费或确认的字节数。不跳过证书验证。默认每项总预算为 5 分钟加 hold 时长。

`--no-rate-limit` 关闭客户端上行 QPS/字节限速，以便探测真实平台限制；服务端下行限制仍取决于打包程序配置。`--hold` 额外建立一条到 **download URL 目标**的 TCP 隧道，空闲等待指定时间后在同一隧道发 GET；HTTPS 在等待结束后才握手。空闲期间没有 TCP 业务数据，仅库的默认 30 秒 WS Ping。hold 耗时和速率包含空闲等待，不用于衡量传输峰值。如果目标自身提前关闭空闲 TCP，也会失败；此时需结合函数日志区分目标行为与平台空闲超时。keepalive 无法绕过函数最长执行时间。

费用与安全：随用随删，部署及预热连接会产生实例、执行时间和流量费用；关闭自动 CLS 创建不代表关闭所有费用。函数 URL 不要公开，使用高熵 token、最小权限凭证和临时凭证；`AuthType=NONE` 表示公网可以发起 WS，HMAC 认证失败前仍可能占用实例。服务端 `-prewarm-timeout` 是**未认证连接等待首消息**的上限，默认 5 分钟；客户端池寿命默认 4 分钟且必须更短。如需调整服务端启动参数，请修改打包使用的 `deploy/scf_bootstrap` 后重新打包。

### 实测结果

以下为用户在真实腾讯云 `ap-guangzhou`、单个函数上的实测反馈；本轮代码修改和自动化测试未连接云服务。

- `Runtime=Go1`、`Type=HTTP`、`ProtocolType=WS`、`IdleTimeOut=60`、`Timeout=900` 的 CreateFunction 一次成功；CreateTrigger（http/func_url）返回 https 地址，转换为 wss 后可直接连接。
- 冷启动加带内握手约 200–650ms，出口 IP 为腾讯云广州地址。
- 下行约 650KB/s–1MB/s，约 39MB 文件持续下载约 650KB/s。此结果说明所观察到的 128KB/s 限制不作用于下行，不能据此确定其他地域或套餐上限。
- 不发送 Ping 的连接在约 60.8 秒被平台关闭，状态 1011，reason 为 `Connection idle Timeout:60`；每 30 秒发送 WS Ping 的连接存活超过 150 秒，确认 **WS Ping 会重置平台空闲计时**。
- `mirrors.cloud.tencent.com` 等腾讯云自家域名在函数中解析为内网地址，被目标过滤正确拦截，返回 forbidden_target；请勿为访问这些镜像而放开私网过滤。
- 国内目标及 ifconfig.me 正常；api.ipify.org / api4.ipify.org（Cloudflare）快速返回 dial_failed；httpbin.org、1.1.1.1:443 约 10 秒后 dial_failed；github.com 客户端超时。原服务端仅回复“目标连接失败”，尚不能确定具体原因。新版会返回并记录脱敏后的 DNS、逐 IP 拨号错误，便于后续判断。
- 上行上限尚未测出：旧版 bench 遇到上传目标提前返回非 2xx 时显示 0 字节；新版保留实际请求体读取量并附加状态警告，需要重新测试。

### 仍待实测

- 其他地域、CustomRuntime 兼容性，IdleTimeOut 的完整范围（SDK 注释 1–1800 秒，部分资料 10–7200 秒）；当前只确认 60 秒有效。
- Timeout 的完整范围及与 IdleTimeOut 的关系；当前只确认执行超时 900 秒、空闲超时 60 秒组合有效。
- 上行实际速率限制、10 QPS 是否只限制上行，以及控制帧是否计入消息配额。
- 函数最长执行时间断开、其他地域的冷启动与连接表现，以及海外目标失败的具体 DNS/网络原因。

本次固定 SDK 模块为 common `v1.3.210`、scf `v1.3.101`（实现时模块代理返回的最新稳定版本）。`CreateTrigger.Response.TriggerInfo` 的 SDK 类型为 `Trigger`，`ListTriggers.Response.Triggers` 为 `TriggerInfo` 列表，分别读取其 `TriggerDesc`；其余要求的创建字段均可直接设置。

## 阿里云函数计算（FC 3.0）

`deploy`、`list`、`delete` 使用 `--provider aliyun` 选择阿里云。部署包沿用 `make package-server` 生成的 `dist/scf-server.zip`。函数通过 `/code/scf-server` 启动并监听端口 9000，部署成功后将公网 WebSocket 地址合并到 endpoints 文件。

阿里云平台省略 ZIP 部署的自定义运行时函数的状态字段，`list` 的状态列显示 `-` 属于正常。

在当前环境中设置 `ALIBABA_CLOUD_ACCESS_KEY_ID`、`ALIBABA_CLOUD_ACCESS_KEY_SECRET` 和 `SCFPROXY_TOKEN`。使用 STS 临时凭证时还需设置 `ALIBABA_CLOUD_SECURITY_TOKEN`。为用于部署管理的 RAM 身份授予函数计算权限，可使用系统策略 `AliyunFCFullAccess`。该策略覆盖 FC 管理操作，若使用自定义最小权限策略，需覆盖目标函数和触发器的创建、查询、更新、列表与删除操作。运行时请勿启用茶 SDK 调试日志，包括 `DEBUG=tea`、`DEBUG=dara` 或匹配二者的设置。

```bash
make package-server build-cli
dist/scfproxy deploy --provider aliyun -r cn-hangzhou --yes
dist/scfproxy list --provider aliyun -a domestic
dist/scfproxy deploy --provider aliyun -r cn-hangzhou --update-code --yes
dist/scfproxy deploy --provider aliyun -r cn-hangzhou --update-config --memory 256 --max-concurrency 20 --yes
dist/scfproxy delete --provider aliyun -r cn-hangzhou --yes
```

| 参数 | 阿里云默认值 | 约束 |
|---|---|---|
| `--runtime` | `custom.debian12` | 使用自定义运行时直接启动部署包中的二进制 |
| `--memory` | 128 MB | 128–32768 MB，须为 64 的倍数 |
| `--cpu` | 0（自动，128 MB 时为 0.1 vCPU） | 0.05–16 vCPU，须为 0.05 的倍数，vCPU 与内存 GB 比例为 1:4 到 1:1 |
| `--max-concurrency` | 10 | 每实例 1–200 |
| `--timeout` | 3600 秒 | 1–86400 秒 |
| `--concurrency` | 8 | 大于 0，限制并发部署数 |
| `--wait-timeout` | 3 分钟 | 大于 0，每个函数等待就绪的总超时 |

自动 CPU 取不小于内存 GB 数一半的最小 0.05 vCPU 倍数。上传的 zip 经 base64 编码后须不超过 100 MB。`--update-config` 更新内存、CPU、单实例并发和按内存计算的 `GOMEMLIMIT`，省略 `--memory` 时使用 128 MB。更新保留已有 `SCFPROXY_TOKEN`、其他环境变量和层；函数详情缺少 token 时拒绝更新。

- `domestic` 包含 `cn-hangzhou`、`cn-shanghai`、`cn-beijing`、`cn-shenzhen`、`cn-chengdu`、`cn-hongkong`。
- `foreign` 包含 `ap-southeast-1`、`ap-northeast-1`、`ap-northeast-2`、`eu-central-1`、`us-east-1`、`us-west-1`。
- `all` 合并两个地域组。显式指定地域时要求 FC 3.0 服务地址为 `fcv3.<region>.aliyuncs.com`。`me-central-1` 和金融云地域采用其他地址格式，本方案未覆盖。

阿里云使用动态公网出口，`--fixed-ip`、`--eip-timeout`、`--idle-timeout` 不适用。`pool` 仍使用腾讯云。平台默认的 `fcapp.run` 域名仅用于测试，生产环境可考虑在阿里云侧绑定自定义域名。新建触发器后若 `check` 暂时失败，可稍等再试。

匿名公网触发器只允许 GET，隧道使用带内 HMAC 认证。请使用高熵 token 并避免公开 URL，未通过认证的连接也可能占用实例。创建和调用 FC 资源可能产生费用，测试结束后请删除资源并用 `list` 核实。

### 2026-12-15 杭州隧道实测

当时用一次性工具部署现有 zip，配置为 `custom.debian12`、端口 9000、128 MB、0.1 vCPU、单实例并发 10、执行超时 3600 秒和匿名 HTTP 触发器。下表来自这次手动部署，CLI 的验收结果见下一节。

| 指标 | 阿里云杭州 | 腾讯云广州 |
|---|---|---|
| 创建函数并拿到 URL | 2.4s | 约 27s（含 EIP） |
| 冷启动 + 握手 | 865ms，热实例 150–270ms | 200–650ms |
| 下行（关闭客户端限速） | 6–14 MB/s | 650KB–1MB/s |
| 上行（关闭客户端限速） | 0.9–1.5 MB/s | 未测出 |
| 单实例多并发 | 10 条隧道落在同一实例 | 相同 |
| 不发 Ping 时的空闲断开 | 5 分钟内平台未断开 | 60s 断开 |
| 10 分钟长连接（每 10s 一次 HEAD） | 正常 | 未测 |

### 2026-12-15 CLI 上云验收（杭州）

用 `--provider aliyun` 在 `cn-hangzhou` 完整执行一遍，各步均成功，结束后函数已删除。其他预设地域只验证过 `list` 可访问，未验证部署。

| 步骤 | 耗时 | 结果 |
|---|---|---|
| 部署 | 约 2s | `check` 返回 200，建连+握手约 500ms |
| 重复部署 | 约 2s | 识别为已存在，未改动函数 |
| `--update-code` | 约 4s | token 保留，`check` 返回 200 |
| `--update-config --memory 256 --max-concurrency 20` | 约 2s | 内存、0.15 vCPU、并发和 `GOMEMLIMIT=160MiB` 均生效，token 保留，`check` 返回 200 |
| `delete` | 约 1s | 触发器与函数均删除，endpoints 已清理 |

平台的函数列表有短暂延迟：实测新函数最多约 1 秒后才出现在 `list` 中。部署后立即 `list` 或 `delete` 若提示没有匹配函数，请稍后重试。

## 固定出口 IP 池

默认非固定 IP 模式下，用户实测连续 6 次连接得到 6 个不同出口 IP。固定 IP 模式通过 SCF 的公网 EIP 配置创建出口：同一账号、同一地域的所有固定 IP 函数共享同一 EIP，因此主备必须分布在不同地域。地域所有固定 IP 函数均关闭或删除后再次创建，才可能重新分配 EIP；平台释放需要时间，无法保证立即得到新地址。平台信息为每地域每账号最多 5 个固定 IP，固定 IP 网关带宽上限 100Mbps，具体费用及配额请以上云结果为准。

独立函数也可开启固定出口：

```bash
./dist/scfproxy deploy -r ap-singapore --fixed-ip --eip-timeout 3m --yes
./dist/scfproxy list -r ap-singapore
```

`--fixed-ip` 创建时设置 `PublicNetStatus=ENABLE`、`EipStatus=ENABLE`，等待函数 Active 和 URL 后轮询 EIP，`--eip-timeout` 默认 3 分钟。优先读 `PublicNetConfig.EipConfig.EipAddress`，兼容旧字段 `EipConfig.Eips`；list 增加出口 IP 列。同地域 `-n > 1` 会警告共享 EIP。既有函数的 `--update-code` 仍只更新代码，不会开启固定 IP 或更改网络配置。

池文件 `pool.json` 是主备顺序、退役记录和临时封禁 IP 的唯一事实来源，不含凭证或 token。`active[0]` 为主用，其余为备用；`retired` 是待删除函数；`banned_ips` 仅在有效期内阻止 IP 再入池；`region_last_used` 记录地域使用时间。不要手工复制一个函数到多个地域记录或复用同一 IP。

`banned_ips` 现在使用对象数组（时间为 RFC3339），例如：

```json
[
  {"ip":"1.2.3.4","banned_at":"2026-11-07T10:00:00Z","expires_at":"2026-11-08T10:00:00Z","reason":"目标拒绝此IP"}
]
```

封禁默认有效期为 24h。`scfproxy.Config.BanTTL` 控制 PoolFile 模式下 `p.Switch` 的有效期；`scfpool.Options.BanTTL` 控制 `mgr.Switch`，本地 `scfpool.Switch(path, reason, ttl)` 也可指定有效期。零值使用默认 24h，负数表示切换时不记录封禁。同一 IP 再次被封时更新时间和原因，过期时间取更晚者，不重复追加。补位只检查未过期记录，每次成功的池文件事务写入都会清理过期记录；status 显示未过期封禁的剩余时间。解除封禁仅允许该 IP 再次参与补位，不恢复已退役函数或切换当前主用。

读取兼容旧的字符串数组：旧条目的 `banned_at` 视为本次读取时刻，`expires_at` 为其后 24h，下次成功写入时转换为对象格式；读取不修改文件，因此转换落盘前再次读取会重新计算旧条目的有效期。

```bash
# 需先设置腾讯云凭证、SCFPROXY_TOKEN，并 make package-server build-cli
./dist/scfproxy pool init --regions ap-singapore,ap-tokyo,ap-seoul --size 2 --yes
./dist/scfproxy pool status

# 只切主备并将旧主退役/加入banned_ips，不调用云接口
./dist/scfproxy pool switch --reason '目标拒绝此IP' --ban-ttl 6h

# 删除退役函数并补充备用
./dist/scfproxy pool replenish --regions ap-singapore,ap-tokyo,ap-seoul --size 2 --yes
# 或一次执行switch + replenish
./dist/scfproxy pool rotate --regions ap-singapore,ap-tokyo,ap-seoul --reason '目标拒绝此IP' --ban-ttl 30m --yes

# 手动解除本地封禁，无需云凭证或--yes
./dist/scfproxy pool unban --ip 1.2.3.4
./dist/scfproxy pool unban --all

# 删除池中active和retired，保留已封IP
./dist/scfproxy pool destroy --yes
```

所有命令支持 `--pool`（默认 `pool.json`）；创建/删除命令需要交互输入 yes 或 `--yes`。status、switch 和 unban 不需要云凭证。创建类命令另支持 `--prefix`、`--package`、`--runtime`、`--timeout`、`--idle-timeout`、`--memory`、`--eip-timeout` 和 `--max-attempts`。主备必须使用同一个 token。补充以文件中的 active 数量为准，不会缩减超出 `--size` 的池。

补充会先删除 retired（删除前校验名称前缀及 Description=scfproxy，函数已不存在视为删除成功），再从未被 active 或未删除 retired 占用的候选地域补位。优先较久未使用的地域，刚删除的地域放到后面；候选地域多于池大小有助于避开 EIP 释放延迟。新 EIP 若已封禁或与在用 IP 重复，则删除该新函数并重试，单个补位默认最多 3 次。失败保留可恢复的文件状态；新建和删除报告包含地域、函数、IP 及耗时。云接口或进程异常后，请先 status 检查，再 replenish 恢复，不要直接删除池文件以免遗失云资源记录。

### 在业务中固定主用

```go
p, err := scfproxy.New(scfproxy.Config{
    PoolFile: "pool.json", // 与Endpoints及EndpointsFile互斥，自动采用Pinned
    Token: os.Getenv("SCFPROXY_TOKEN"),
    ReloadInterval: 2 * time.Second,
    BanTTL: 24 * time.Hour, // 默认24h；负数表示Switch不记录封禁
    OnSwitch: func(old, next scfproxy.EndpointInfo, reason string) {
        log.Printf("出口由 %s 切换至 %s，原因 %s", old.EgressIP, next.EgressIP, reason)
    },
})
if err != nil { return err }
defer p.Close()
// 使用p.DialContext或p.Transport，接入方式与普通模式相同。
current := p.Active()
_ = current
// 仅在业务明确判断出口应退役时主动调用；临时网络故障不应触发切换。
old, next, err := p.Switch("业务确认IP已封")
_, _, _ = old, next, err
```

Pinned **绝不因失败自动转移到备用**。所有拨号和预热只走主用；`MaxRetries` 仅在相同 endpoint 重试，不受冷却影响，Bypass 仍可直连。显式 Switch 无备用时返回 `ErrNoStandby`，文件和内存保持不变。Switch 成功后旧主加入 retired 和 banned_ips，关闭旧主上已建立的隧道、预热和在途连接，使 HTTP 长连接及 WS 客户端重连后使用新出口。调用方仍需处理连接断开并重建请求，库不会重放业务流量。

热加载默认每 2 秒检查池文件；主用未变时不打断连接，外部 `pool switch`/`rotate` 改变主用时走同样的关闭与切换流程，回调 reason 为 `external`。`OnSwitch` 异步调用，不阻塞 Switch；回调可能与其他切换回调并发，业务需自行管理回调生命周期。空池不允许新建固定模式 Proxy；运行中外部清空池后将关闭旧主，停止新拨号。

若拨号期间显式 Switch 或热加载已经更换主用，库会关闭旧连接，并使用最新主用额外重试一次；仍失败则返回错误。主用未变时，拨号失败不会触发备用切换。

### 固定 IP 池实测结果（2026-11-07）

以下为用户在真实腾讯云上的实测反馈：

- 未开启固定 IP 时，连续 6 次连接得到 6 个不同出口 IP；开启后，主用 5 次请求出口均为同一 EIP，且与 GetFunction 返回的 EIP 一致。上海、北京、成都三个地域的 EIP 各不相同。
- `pool init` 创建 2 个固定 IP 函数总耗时 54.7s，单个约 27s。
- `pool rotate` 删除旧函数耗时 1.2s，在新地域补位耗时 51s；旧 IP 进入 `banned_ips`，新备用实际出口与池文件记录一致。该次实测使用旧版封禁格式；当前版本已改为默认 24h 的临时封禁，过期后允许该 IP 再入池。
- 运行中的客户端使用 PoolFile 模式、2s 热加载间隔，在外部 rotate 后约 0.4s 感知切换并触发 OnSwitch，下一次请求即使用新 IP，全程无失败请求。感知时间取决于热加载轮询时机。

建议将切换与补位分开看待：切换即时生效，补位约 50s 在后台完成；若担心补位窗口期内新主用也被封，可将 `Size` 设为 3。

### 可选自动补充

自动补充与代理分离，默认不启用；普通代理不需要腾讯云凭证。以下代码展示应用初始化时创建补充器，再由切换回调触发补充：

```go
packageData, err := os.ReadFile("dist/scf-server.zip")
if err != nil { return err }
mgr, err := scfpool.NewManagerFromEnv(scfpool.Options{
    PoolFile: "pool.json",
    Regions: []string{"ap-singapore", "ap-tokyo", "ap-seoul"},
    Size: 2,
    Token: os.Getenv("SCFPROXY_TOKEN"),
    Package: packageData,
})
if err != nil { return err }
if err := mgr.Init(ctx); err != nil { return err }
p, err := scfproxy.New(scfproxy.Config{
    PoolFile: "pool.json",
    Token: os.Getenv("SCFPROXY_TOKEN"),
    OnSwitch: func(old, next scfproxy.EndpointInfo, reason string) {
        go func() {
            report, err := mgr.Replenish(ctx)
            if err != nil { log.Printf("补充失败: %v", err) }
            _ = report
        }()
    },
})
if err != nil { return err }
defer p.Close()
```

应用需 import `github.com/zcw199604/scfproxy/pkg/scfpool` 并管理 ctx 的生命周期。也可通过 `NewManager` 传入自建 Factory，以应用持有的临时凭证创建 SDK 客户端。凭证与 token 只驻留内存及云函数所需环境变量，池文件不保存。Replenish 多次并发触发会串行执行。

### 文件锁与并发边界

池文件事务位于 `internal/poolfile`，由 `pkg/scfpool` 与 `pkg/scfproxy` 共用，避免部署探测模块与客户端形成循环依赖。读写都对独立的 `<pool>.lock` 加排他锁，在锁内读最新状态、修改并通过同目录临时文件 rename 原子替换。云资源管理使用独立管理锁串行化；云调用期间不占池数据锁，Switch 可同时进行，补充落盘时重新读取最新状态，不用旧快照覆盖切换结果。

Unix 使用 `syscall.Flock`，请使用支持本地文件锁与原子 rename 的文件系统；不要删除运行中的 `.lock` 文件。Windows 退化为无跨进程文件锁，不支持多个进程并发管理同一个池。进程内补充操作仍由互斥锁串行化。`pool.json` 已加入 `.gitignore`，自定义池路径也应自行忽略。

真实上云请重点验证：不同地域是否得到不同 EIP；EIP 出现和全部删除后释放/重分配的时延；重建撞到 banned IP 时的清理和重试；显式切换后旧 HTTP/WS 长连接是否按预期断开并使用新 IP；并发自动/手动补充的恢复行为；固定 IP 网关费用、配额与 100Mbps 限制。所有新增自动化测试只使用本地服务和假 SCFAPI，本轮未进行云验证。

## 单实例多并发

服务端可同时处理多条 WS 隧道。每个 scf-server 启动时生成随机的 8 字节 hex 实例 ID，成功握手增加 `instance`、`active` 字段；active 是握手时含本条的活跃隧道数快照，不包含预热或未完成握手的连接。关闭隧道后计数递减，日志记录相同实例 ID 和活跃数。旧客户端可忽略新字段。

客户端返回的隧道连接实现可选接口 `scfproxy.TunnelInfo`：

```go
conn, err := p.DialContext(ctx, "tcp", "www.baidu.com:80")
if err != nil { return err }
defer conn.Close()
if info, ok := conn.(scfproxy.TunnelInfo); ok {
    log.Printf("instance=%s active=%d", info.InstanceID(), info.InstanceActive())
}
```

`InstanceActive()` 是握手时的快照，不实时更新；旧服务端返回空 ID 和 0。Bypass 的直连不提供该接口。

`deploy` 和 `pool init/replenish/rotate` 支持 `--max-concurrency N`，库补充器对应 `scfpool.Options.MaxConcurrency`。默认并发数为 10，合法范围 0–100；CLI 显式传 `--max-concurrency 0` 时，创建函数不发送多并发配置，保持平台默认每实例一条连接；正数发送静态请求并发：`DynamicEnabled=FALSE`、`Type=Request-Based`、`MaxConcurrency=N`。pool 参数只作用于之后新建的函数，已有池函数需用 deploy 更新配置。库配置 `Options.MaxConcurrency=0`（含省略字段）使用默认 10；显式不设置须传 `Options.DisableConcurrency=true`，该开关优先于 MaxConcurrency（数值仍须合法）。例如 `scfpool.Options{PoolFile: "pool.json", DisableConcurrency: true}` 保留平台默认；普通 `Options{PoolFile: "pool.json"}` 则默认 10。

```bash
make package-server build-cli
# 创建时设置；也可在pool init/replenish/rotate上使用同名参数
./dist/scfproxy deploy -r ap-shanghai --max-concurrency 10 --memory 64 --yes
# 已有函数：更新内存和并发；同时更新代码以获得实例信息
./dist/scfproxy deploy -r ap-shanghai --max-concurrency 10 --memory 64 --update-config --update-code --yes
# 取消多并发配置，仍将内存更新为--memory指定值（默认64MB）
./dist/scfproxy deploy -r ap-shanghai --max-concurrency 0 --update-config --yes
./dist/scfproxy list -r ap-shanghai
```

`--update-config` 只更新名字前缀与 Description 均属于本工具的已有函数，发送 UpdateFunctionConfiguration 后等待 Active。未传 `--max-concurrency` 时同样使用默认 10；显式 N=0 发送 `DynamicEnabled=""` 取消配置；与 `--update-code` 同用时先更新代码、等待 Active，再更新配置、等待 Active。list 从 GetFunction 读取单实例并发数，读不到时显示 `-`。命令仍沿用 deploy 的 token、代码包和确认检查；更新配置不会修改 token、超时或运行时。

```bash
# 只连接endpoints.txt的第一个地址，不创建或删除云资源
./dist/scfproxy concurrency -f endpoints.txt -n 10 --hold 30s --target www.baidu.com:80
# 降低同时冷启动的影响，错开每条隧道的建连时刻
./dist/scfproxy concurrency -f endpoints.txt -n 10 --hold 60s --stagger 200ms --target www.baidu.com:80
```

concurrency 只需 `SCFPROXY_TOKEN`，不需要腾讯云凭证。默认同时建立 10 条隧道，全部拨号完成后保持 30s；`--stagger` 默认 0。保持 WS 默认每 30s ping，并从每条连接建立起每 10s 在同一 TCP 隧道发送一次明文 HTTP HEAD、读取响应头，以防目标关闭空闲连接。target 必须是支持 HTTP keep-alive 的明文 HTTP `host:port`，不要填 HTTPS 的 443 端口；目标要求关闭连接或保活读写失败会计入失败原因。HEAD 的状态码不影响实例统计，不跟随重定向。

输出每条隧道的建连加握手耗时、实例 ID、握手 active 及错误，汇总不同实例数、各实例建立过的隧道数、最大 active、成功建连耗时 P50/最大值、失败数。P50 使用排序后的较低中位数；旧服务端无实例 ID 的连接单独统计，不合并成一个虚构实例。汇总基于本次握手记录，不代表整个保持阶段的实时连接数。Ctrl-C 取消并关闭连接。

### 实测结果（2026-11-07，ap-guangzhou，64MB）

以下为用户在真实腾讯云上的实测反馈，本轮代码修改和自动化测试未连接云服务：

- 64MB 的 WS Web 函数创建成功，运行正常。
- 未开多并发：10 条并发隧道使用 10 个实例，每个实例 1 条；建连 P50 772ms、最大 821ms，0 失败。
- MaxConcurrency=10：10 条同时建连由 1 个实例承载，active 从 1 递增至 10，建连 P50 213ms；每 300ms 错峰建连同样只用 1 个实例，P50 184ms；15 条隧道使用 2 个实例，分布为 10+5，0 失败。
- 同一实例 4 路并行各下载 10MB，每路约 1.3MB/s，合计约 5MB/s，0 失败。

按实例时长计费时，10 条连接共享一个实例的资源费理论上约降为原来的 1/10，账单尚未核实；冷启动减少，建连更快。单连接限额（128KB/s、10 QPS）仍按连接计算，不受多并发影响。代价是一个实例异常时，其承载的连接会同时断开。

仍需核对实际账单，并验证更长运行时间、更高连接数下的稳定容量及内存表现；本次结果只覆盖上述地域与规格。
