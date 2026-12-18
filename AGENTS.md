# AGENTS.md

本文件供 AI 编码代理（OpenCode 等）在本仓库工作时遵循。

## 构建与交叉编译原则

本工程是 CLIProxyAPI 的原生动态库插件（`import "C"` + `-buildmode=c-shared`），**任何平台产物都必须 CGO 编译**，且交叉编译目标必须与宿主运行环境的 libc 匹配。

### 基本规则

1. **CGO 必须显式开启**：`CGO_ENABLED=1`（Windows 环境 `go env` 默认为 0，cgo 源文件会被静默排除，导致 `undefined` 等诡异编译错误，连 `go test ./...` 也需要）。
2. **产物格式由目标平台决定**：Windows→`.dll`，Linux→`.so`，macOS→`.dylib`。
3. **构建命令**（本机构建）：
   ```powershell
   $env:CGO_ENABLED = "1"
   go build -buildvcs=false -trimpath -buildmode=c-shared -ldflags "-s -w" -o "dist\opencode-cliproxyapi.dll" .
   ```
   生成后删除 `-buildmode=c-shared` 附带的 `.h` 文件。

### Windows 上交叉编译 Linux/macOS 产物：必须用 zig cc

MinGW-w64 只能产出 Windows PE 格式（`.dll`），无法产出 Linux ELF / macOS Mach-O。本机以 zig 作为交叉 C 工具链（`D:\Work\zig\zig.exe`，无需加入 PATH，编译时显式引用）：

```powershell
# Linux x64（glibc 基线 2.17，兼容绝大多数发行版）
$env:CGO_ENABLED = "1"; $env:GOOS = "linux"; $env:GOARCH = "amd64"
$env:CC = "D:\Work\zig\zig.exe cc -target x86_64-linux-gnu.2.17"
go build -buildvcs=false -trimpath -buildmode=c-shared -ldflags "-s -w" -o "dist\opencode-cliproxyapi.so" .

# macOS（如需）
$env:CC = "D:\Work\zig\zig.exe cc -target x86_64-macos"    # Intel
$env:CC = "D:\Work\zig\zig.exe cc -target aarch64-macos"   # Apple Silicon
```

### ⚠️ 关键教训：glibc vs musl 必须与宿主镜像匹配

- **默认用 glibc 目标（`x86_64-linux-gnu.2.17`）**：Debian/Ubuntu/CentOS 等主流镜像都是 glibc，运行时只认带版本号的 `libc.so.6`。
- **禁止默认用 musl 目标**：musl 产物依赖无版本号的 `libc.so`，该文件在 glibc 系统上只存在于 `libc6-dev` 开发包，运行时 dlopen 直接报错：
  ```
  dlopen .../opencode-cliproxyapi.so: libc.so: cannot open shared object file: No such file or directory
  ```
  这是本项目实际踩过的坑（CPA 官方 Docker 镜像为 glibc）。
- 只有确认宿主是 Alpine（musl 系统）时才用 `-target x86_64-linux-musl`。拿不准时请用户先在容器内执行 `cat /etc/os-release` 确认。

### 产物验证（zig 0.17 的 objdump 是占位实现，不可用）

用字节级检查代替：

```powershell
$bytes = [System.IO.File]::ReadAllBytes("dist\opencode-cliproxyapi.so")
$text = [System.Text.Encoding]::ASCII.GetString($bytes)
# ELF 头：$bytes[4]=2 → ELF64；offset 16 (u16)=0x03 → ET_DYN 共享库；offset 18 (u16)=0x3E → x86-64
# libc 依赖：$text.Contains("libc.so.6`0") → glibc 产物正确
# musl 产物特征：精确匹配 "libc.so`0"（无版本号）
# 导出符号：检索 cliproxy_plugin_init / cliproxyPluginCall / cliproxyPluginFree / cliproxyPluginShutdown
```

### 代理环境注意

当前机器的 `HTTP_PROXY`/`HTTPS_PROXY` 环境变量已设置为网关代理（`https://…@ai-gateway.shieh.xin:57890`）。**环境变量已设置代理时，优先使用环境变量的代理，不要清除或覆盖它**：直连 github.com 会被阻断，旧的本地代理 `http://127.0.0.1:7890` 已不再运行。

历史教训仅作参考：早期曾因 Git Credential Manager 报 `ServicePointManager 不支持具有 https 方案的代理` 而需要临时覆盖代理；当前环境下直接沿用现有环境变量推送即可成功（凭证已缓存，GCM 不再触发该问题）。若未来推送再次报该错误，再考虑临时覆盖方案。

## 双计划模型（Go + Zen）

插件（自 v1.0.0 起名为 `opencode-cliproxyapi`）在一个 provider 下同时服务两个 OpenCode 计划。**provider ID 恒为 `opencode-go`**，改名只影响插件名与产物文件名，不涉及凭证、配额与路由的键。

- **共用钥匙**：官方明确 "The same API key works for both OpenCode Go and OpenCode Zen"。实测同一把 `oc_sk_` key 可同时访问 `/console/api/v1/models`（返回 `opencode` 45 个 + `opencode-go` 19 个）、`/inference/go/v1/models`、`/inference/v1/models`。因此**不要**为 Zen 单独配置 key。
- **两个基址**：Go 是 `https://opencode.ai/inference/go`，Zen 是 `https://opencode.ai/inference`（无 `/go` 段）。`config.Plan` + `Config.EndpointsFor(plan)` / `BaseFor(plan)` 是唯一取址入口；新增端点时必须同时补两种 plan。
- **模型命名**：Go 用 `opencode-go/<id>`，Zen 用 `opencode-zen/<id>`。交集模型（实测 10 个：`glm-5.3-flash`、`deepseek-v4.1-flash` 等）注册**两条记录**，靠 `ModelRecord.Plan` 区分。裸 ID 只在 Go plan 下占索引槽；Zen 记录不占用裸 ID，这是「裸 ID 默认走 Go」的实现方式，也是避免交集模型丢弃 Zen 路由的关键（见 `swapWith` 的碰撞分支注释）。
- **配额单卡片双分组**：一个凭证只对应一张卡片，`FetchQuota` 同时请求 Go `/usage` 与 Zen `/console/api/billing/status`，返回两个 `QuotaGroup`（`OpenCode Go` + `OpenCode Zen`）。两条腿**失败隔离**：Zen 失败保留 Go 分组，反之亦然，仅在两者都失败时才报错。Zen 余额是 micro-cents 金额，`QuotaBucket` 无货币字段，因此以文本形式放进 `Description`，`RemainingFraction` 固定 1（预付余额没有固定上限，编造百分比会让宿主画出误导性进度条）。
- **Zen 无 `/usage`**：`/inference/v1/usage` 实测 404，Zen 只有余额接口，不存在百分比窗口。不要为 Zen 伪造窗口数据。
- **目录刷新隔离**：两条腿**互不短路**——Go 失败不再在 Zen 之前 `return`，Zen 失败也不清空 Go。Go 目录失败按 `catalog.stale-while-unavailable` 处理（true 保留上一份，false 撤下）；Zen 目录失败**真正**重放上一份 Zen 快照（`Manager.zenRaw` 缓存，v1.0.2 起生效，此前只有注释没有实现）。`SeedFrom` 同时播种两个平面，否则 outages 期间的重配置会让 Zen 模型消失一个刷新周期。
- **退订（Go 订阅失效）不是故障**：Go 目录返回 **403** 视为权威撤下而非 outage——Go 模型从可路由集合移除，**不受 stale 策略保护**（否则会把永远 403 的模型无限期挂在列表里），Zen 目录照常刷新并继续服务。403 判定走 `errNoActiveSubscription`（`errors.Is` 可判定），只有 Go 目录的 403 走这条路；Zen 目录或推理端点的 403 不是。
- **两份目录的 403 语义不同**：Go 目录 403 = 订阅缺失（撤下 + 一条 warn 诊断）；推理端点 403 = 撤销访问（`auth_failure`，客户端看到上游原文，宿主按 403 冷却 30m）；usage 端点 403 = 订阅缺失（额度卡显示说明分组，凭证**不禁用**——同一把 key 仍在服务 Zen）。
- **协议自适应对两个 plan 等价**：`ResolveRoute` / `firstUsableFor` / `EndpointURLFor` 都以记录的 plan 取端点，Zen 模型同样遵守 `routing.mode` 与 `route-overrides`。改动路由逻辑时必须两条腿都验证（`TestExecutorZenModelUsesZenEndpoint`）。
- **向后兼容**：未配置 `zen:` 段时 `config.Zen` 的 `Enabled` 为 false，只拉 Go 目录，行为与 v0.2.x 一致。

## 插件列表展示（注册元数据）

管理面板（CPAMC）的插件列表直接渲染 `plugin.register` 响应里的 `metadata`：标题取 `metadata.Name`（为空才回落到插件 ID），图标取 `metadata.Logo`，由**浏览器**当作 `<img src>` 直接加载，加载失败则回退为通用插头图标。这些字段只影响展示，插件 ID、provider、凭证与配置键都不受影响。

- **`pluginName` 不是显示名**：它同时是上游 User-Agent 的回退产品标识（`opencode-cliproxyapi/<version>`，见「协议路由约定」），必须保持为裸插件 ID。显示名与作者是 `pluginDisplayName` / `pluginAuthor`，图标来自 `internal/logo` 包的 `logo.URL`，三者都只在 `registrationEnvelope()` 组装。
- **显示名不要含 `&` `'` `"` `<` `>`**：宿主用 `html.EscapeString` 转义整个 metadata（`internal/api/handlers/management/plugins.go`），CPAMC 只对 OAuth 入口字段做实体解码，`metadata.name` / `logo` 原样显示——写成 `Go & Zen` 会显示成 `Go &amp; Zen`。用 `+` 代替。
- **`Logo` 是编译进插件的 data URL，不是网址**：`internal/logo` 用 `//go:embed logo.svg` 读入图标并以 base64 编码成 `logo.URL`，面板把它原样当 `<img src>`，所以图标不依赖浏览器访问 GitHub，部署新产物即生效。**必须 base64，不能内联 SVG 原文**：同上的 `html.EscapeString` 会把原文里的 `<` `>` `&` `"` `'` 转义成实体而损坏图片。改图标只需替换 `internal/logo/logo.svg` 并发新版；`TestRegisterDisplayMetadata` 会解码并校验下面的图形约束。`Description` 不用填：SDK 的 `pluginapi.Metadata` 没有该字段，宿主编码注册响应时直接丢弃。
- **`internal/logo/logo.svg` 必须是带不透明底板的正方形**：CPAMC 的图标容器是 40×40（移动端 36×36）、`overflow: hidden`、`border-radius: 10px`，且 `img` 为 `object-fit: cover`——竖图会被裁切；OpenCode 标志原生是 4:5、边框近黑（`#211E1E`），透明底在深色主题下不可见。文件内用 `prefers-color-scheme` 媒体查询切换配色（与 Model Quota 面板对同一标志的处理一致）；CPAMC 默认 `auto` 主题按同一媒体查询解析，手动选了相反主题时靠不透明底板保证可见。
- **宿主对 `Metadata.Name` 的其他用法**：注册日志字段 `plugin_name`（`pluginhost: plugin registered plugin_id=… plugin_name=… version=…`，部署验证请按 `plugin_id` 过滤），以及认证入口的默认名（`auth_provider.go` 仅在插件声明了 `auth entries` 时才套用，本插件未声明）。

## 凭证生命周期约定

OpenCode Go 的 Key 是**静态 Key，没有刷新/续期接口**。因此凭证策略固定为「校验 + 隔离 + 平滑轮换」，**不要伪造 OAuth 续期或向上游发刷新请求**。

- **健康探测**：`GET {usage-url}`，不消耗 token。只有 **401 判定失效**；5xx、网络错误、超时一律视为「不确定」，不得禁用凭证。**403 需要看报文**：`403` + `EntitlementError`/`Account.Disabled`/`OpenCode Go subscription required` → `credentialUnentitled`（订阅失效，**不禁用**——同一把 key 仍在服务 Zen，只记一次 warn）；其他 403（WAF/代理注入）仍是「不确定」。这两类在 v1.0.2 起可区分，此前一律归为「不确定」导致退订完全静默。
- **失效隔离**：`auth.parse` / 重配置 / `auth.refresh` 探测到 401 → 对应凭证 `Disabled: true`，日志只输出 `key_fingerprint`（`keyHash` 前几位），**绝不打印 Key 明文**。
- **最后凭证保护**：全部 Key 都探测失败时不禁用最后一个，否则 CPA 会因空池返回 503。
- **凭证身份 = Key 哈希**（`authIDFor` = `opencode-key-<sha256>`）。Host 对 `Disabled` 是单向保留的（`preserveAuthDisabledState`），因此「换 Key」必须表现为「新凭证 ID」，不能靠复用旧 ID 复位禁用状态。
- **provider 键是 `opencode`**（不是 `opencode-go`）：它同时是凭证卡片的标题。改它会让所有现有凭证变成孤立记录，因此**不要轻易改 provider 键**；如确需更改，必须先把服务器上的凭证文件手工改好再发布。
- **`isCredentialID` 只认 `opencode-key-` 前缀**：宿主在 auth manager 就绪前会把文件名填进 id 字段（实测 `id="Personal.json"`），把文件名当 ID 会导致凭证识别失败并被误判为「已从配置移除」而禁用。任何时候判断「这是不是我们的凭证 ID」都必须走这个函数。
- **旧凭证回收**：`materializeAuthRecords` 会把配置中已移除 Key 对应的凭证置为 `disabled`（文件保留，供人工删除），避免过期 Key 继续参与调度。
- **账号身份（卡片显示邮箱）**：凭证文件里的 `email` 字段经 `ParseAuth` 放进 `Metadata["email"]`，宿主 `authEmail()` 读它、CPAMC 卡片以 email 为主标题（否则回落到文件名）。取数端点是 Console `GET /console/api/v2/me`（`access: any_key`，Models-only 的 key 也能答），**email 缺失时才调用**（每把 Key 一生一次，成功后写入文件不再请求）；`account-url: ""` 可整体关闭。**绝不能存或显示账号 ID**（`credential.user.id` / `key_id`）：解码结构体只声明 email/kind/workspace，ID 自然丢弃；宿主侧 API-key 类凭证的 `account` 字段也被 `auth_files.go` 刻意隐藏。取数失败纯属展示问题：不写日志刷屏、不碰凭证、下一轮重试。
- **周期体检**：**由插件自驱动**（`startHealthCheckLoop`，每 15 分钟复用 `materializeAuthRecords` 的探测+对账）。CPA 的 auto-refresh 循环**不会调度 API-key 类凭证**（`nextRefreshCheckAt` 在 `refresh_interval_seconds` 分支之前就把 `AuthKindAPIKey` 摘除），所以不要依赖宿主调度做周期检查；`auth.refresh` 处理器只为请求 401 触发的错误驱动刷新和手动刷新服务。`auth.refresh` 的响应必须回填 `StorageJSON` 里的 `disabled`（v8.0.61 起 Host 才有 `preserveAuthDisabledState`，旧宿主会直接采信响应中的 Disabled），只有 401 才能把 Disabled 翻成 true，任何路径都不得把它翻回 false。
- **去重/状态归属**：需要跨 `register` / `reconfigure` 存活的状态（诊断去重、凭证集合）放在插件 `Manager`，不要放进每次重建的 `catalog.Manager`。
- **密钥轮换**：`api-keys-file` 与内联 `api-keys` 合并、按值去重（内联名称优先）；文件按 `api-keys-file-poll`（默认 1m，最小 10s）重读，内容变化才应用，并重启目录刷新循环使新 Key 生效。轮换流程是「先加新 Key → 等生效 → 再删旧 Key」。

## 错误分类与超时语义

- 上游 **401 → 401 且不可重试**（交由 CPA 切换凭证）；不要重试同一个失效 Key。
- **首字节前**的网络错误 → 502，超时 → 504；已开始流式输出后的失败按流内错误处理，不再改写状态码。
- 配置项 `request-timeout` 对**流式请求不是总时长**：它是首字节上限（`min(request-timeout, 60s)`）+ 空闲超时（按 chunk 重置）。长会话不应被总时长截断，改动此逻辑前先看 `stream_timeout_test.go`。
- `executor.count_tokens` 只对 **claude 源**代理到上游 `{messages-url}/count_tokens`；其他源格式返回 `not_implemented`（501），保持凭证/模型可用性中立。

### 宿主可识别的错误码（v8.0.62+）

CPA 的 cooldown/重试流水线只认特定 `pluginabi.Error.Code`。插件在 `errclass` 里引用 `pluginabi.ErrorCode*` 别名定义这些常量，`ToEnvelopeError` 负责落到 envelope：

| Code | 插件使用点 | 宿主行为 |
|---|---|---|
| `transient_transport` | 首字节前的 EOF/reset/dial/TLS/DNS 失败（502） | 跳过凭证冷却，仍可参与请求重试 |
| `stream_truncated` | 首字节后上游流中断（`error_detail`） | 跳过冷却，且**不换凭证重放**（生成已提交） |
| `request_scoped` | 翻译失败、参数/协议不支持、上游 4xx | 跳过冷却并停止凭证轮换 |
| `connection_lifecycle` | 下游客户端断开/背压导致 emit 失败 | 跳过冷却，但保留凭证轮换 |
| `model_not_found` | 上游 404 | 只冷却该模型，不把凭证冷却 12h |
| `not_implemented` | 非 claude 源的 `count_tokens` | 凭证/模型可用性中立 |
| `credential_quota` | 429/402 且报文含 quota | 整个凭证额度耗尽，进入配额退避 |
| `transient_rate_limit` | 429 且报文为容量过载（overloaded / at capacity / service busy） | 只冷却该模型至 Retry-After，不标记额度耗尽 |

**背景**：未识别的 code 会退回按 HTTP 状态处理——502 冷却 1 分钟、400 冷却 1 分钟、404 冷却 12 小时（`transientErrorCooldown=1m`）。因此新增错误路径时必须显式给出上表 code，否则一次瞬时的上游 EOF 就会把健康凭证冷却掉。流式失败通过 `host.stream.close` 的 `error_detail` 字段携带结构化错误（旧宿主忽略该字段，退回纯 message）。

**流式失败分类的取舍**：`stream_truncated` 同时用于上游读失败、空闲超时和响应超限——这三类都已经提交了生成，重放会重复生成/计费，因此宁可跳过冷却也不换凭证重试。代价是「持续卡顿的上游不会被自动冷却」（健康体检只探测 `/usage`，不覆盖模型级卡顿）；若未来需要冷却，必须显式改用 `force_cooldown`，不要改回状态码路径。

## 冷却策略

插件**不维护冷却状态**；冷却完全由 CPA 宿主按错误码/状态决定（v8.0.74）：

| 上游 | 插件 code | 宿主冷却（模型级） |
|---|---|---|
| 401 | `auth_failure` | 30m + 凭证拒绝（插件体检另会禁用该 Key） |
| 402 | `billing` / `quota_exhaustion` | 30m（忽略 Retry-After） |
| 403 | `auth_failure` / `quota_exhaustion` | 30m |
| 404 | `model_not_found` | 12h（仅该模型） |
| 429 overload | `transient_rate_limit` | 至 Retry-After（短） |
| 429 quota | `credential_quota` | 凭证级配额退避 |
| 5xx | `upstream_server_failure` | 1m |
| 首字节前网络错误 | `transient_transport` | 无 |
| 流中断 | `stream_truncated` | 无 |
| 请求级/翻译 | `request_scoped` | 无 |

- 请求结果带 model key 时为模型级；无 model key 时才落到凭证级。
- 错误码常量已改为 **SDK 的 `pluginabi.ErrorCode*` 别名**，避免与宿主识别集合漂移；`credential_quota` 同时显式设置 `Error.CredentialScoped=true`（宿主也可仅凭 code 识别，字段用于语义清晰与未来兼容）。
- 插件无法设置宿主的 `disable-cooling`（那是 CPA provider/全局配置）；只能通过错误码影响冷却。
- **个人部署建议**：在 CPA 配置中设置 `routing.cooldown.disable-cooling: true`，关闭全部 auth/model 冷却，优先保证连通性；`request-retry` 保持 0，避免流式重放。代价是 402/429/5xx 每次都真实等待上游。
- 关闭冷却不会关闭插件的 401 凭证禁用与最后凭证保护；也不会关闭 panic 熔断（后者仅由 panic 触发，已全部 recover）。

## 协议路由约定

- **上游请求头（对齐 OpenCode 官方要求）**：Go 要求客户端用**自定义 User-Agent**（不能是 `Go-http-client/1.1`、`hertz`、`python-requests` 这类通用库/框架名）并发送稳定的 `x-opencode-session`。插件优先转发**有意义的客户端 UA**（如 `claude-cli/2.1.322`、`opencode/1.x`、`my-coding-agent/1.0`）；空值、超长（>200）、含控制字符或命中通用库/框架黑名单时回退为 `opencode-cliproxyapi/<version>`。session 优先取 CPA canonical / 客户端原生 session header（Claude Code、Codex 等），缺失时用对话首轮内容摘要，保证多轮稳定。不要恢复为默认 UA——文档明确把通用 UA 视为不合规客户端。
- **三类文本后端**：`chat-completions-url`（默认 `.../inference/go/openai/v1/chat/completions`）、`messages-url`（`.../anthropic/v1/messages`）、`responses-url`（`.../openai/v1/responses`）；`google-url` 仅作 generateContent 回退，`usage-url` 与 `catalog-url` 独立。
- **路由优先级**：`route-overrides`（模型级）> `routing.mode` > 能力校验 > 原生回退。`prefer-client-protocol` 在模型「可服务」客户端协议时直接用客户端协议并透传（`conversion=false`），否则在 `allow-translation` 下回退原生协议并由插件翻译。
- **Console 目录的能力假设**：`SpeaksProtocol` 对 Console 文本模型放行任意文本协议（`routing.go:86-89`），即假定网关跨 API 翻译；旧目录/非文本模型只认 `api` 声明与原生协议。这是已知的宽松点：模型即使只声明 `responses`，Chat Completions 客户端仍会被发到 chat-completions 端点。遇到「协议不匹配类」上游失败（404/405/EOF）时，先用 `route-overrides` 固定到原生协议验证。
- **`route-overrides` 语义**：`protocol` 必填（`chat-completions` / `messages` / `responses`）；`endpoint` 可选，为空时使用该协议的默认端点；配置时按 `base-url` 拼接且沿用旧规则（前导 `/v1` 被去掉）——Console base 下必须写完整路径（如 `/openai/v1/responses`，写成 `/v1/responses` 会得到 `.../inference/go/responses`）。

## 并发与故障隔离

- **单模型失败不应升级为插件级故障**：路由、转换、会话都是请求内状态，模型级错误用 `model_not_found` 等 code 控制冷却范围；不要引入跨模型的可变全局状态。
- **宿主 `fusePlugin` 只由 panic 触发**，作用域是整个插件（所有模型/凭证/管理接口），恢复需重载插件或重启。因此插件不得把 panic 抛回宿主：RPC 边界由 `HandleCall` recover，后台 goroutine 必须用 `recoverBackground` 包住（stream pump / 密钥文件轮询 / 周期体检 / 目录刷新）。
- Go 中任意 goroutine 的未捕获 panic 会终止整个进程（即 CPA 宿主），影响面是全部模型；**新增后台 goroutine 时必须带 recover**。

## 日志与诊断约定

- **原因必须写进 message**：CPA 默认日志格式不展示 `host.log` 的 fields，只把 fields 当结构化补充；若原因只在 fields 里，线上等同于丢失。
- 注册/重配置的诊断要**逐条分级**（info/warn/error）并做**变更抑制**：状态未变不重复输出。去重状态放 `Manager`，否则每次重配置会重复刷屏。
- 任何涉及凭证的日志只允许出现指纹，不要出现 Key、Authorization、x-api-key 原文。

## 测试注意事项

- `fakeCaller` 会自动持久化 `AuthSave` 并在 `AuthList` 返回（没有 Provider/Path）。凭证探测会给每个 Key 额外产生一次 `host.http.do`，断言调用次数时必须**按 URL 过滤**，否则计数会漂移。
- 测试插件内部逻辑时不要导入 `sdk/translator`：它会把 gin/logrus 等依赖拖进共享库；插件内同类常量请用本地定义。
- 修改流式/超时/凭证逻辑后至少跑：`go test -tags debug ./...` 与 `go test -race ./internal/plugin/`（`CGO_ENABLED=1`）。

## CPA 版本适配与升级检查清单

本插件基于 CLIProxyAPI v8 插件体系（SDK pin：`github.com/router-for-me/CLIProxyAPI/v8 v8.1.18`，`ABIVersion=1`、`SchemaVersion=12`；本插件最后完成兼容性审计的 CPA 版本为 v8.1.31）。**⚠️ 2026-12-08 已升级 SDK pin 到 v8.1.18：插件现声明 `SchemaVersion=12`，宿主必须 ≥ v8.1.18。实测验证：schema 12 产物在 v8.1.15 宿主上报 `plugin.register failed: plugin schema version 12 is not supported` 并拒绝加载；而 schema 11 产物在 v8.1.18 宿主上正常加载。因此「升级 pin」与「升级宿主」必须成对进行，且宿主先行——先升镜像并验证，再发新版插件。** 详见下方「SDK pin 升级记录」。**2026-12-05 已完成 SDK pin 从 v8.1.8 到 v8.1.15 的升级：代码零改动；ABI 1 / Schema 11 未变，故当时宿主仍只需 ≥ v8.1.8。** 此前的关键适配仍有效：v8.0.62 起宿主才通过 `rpcError.ErrorCode()` 传播插件错误码（v8.0.56 会退化为状态码冷却），**宿主必须 ≥ v8.0.62**；当前 pin（v8.1.18）要求宿主 ≥ v8.1.18。适配新版 CPA 时按本清单重跑合规审计。

**2026-12-18 已完成 v8.1.31 兼容性审计（仅审计，未升级 pin）：插件零改动，Schema 12 / ABI 1 产物可直接在 v8.1.31 宿主运行。** v8.1.29→v8.1.31 共 18 个提交，两项插件相关变化：① **新增 binary native ABI v2**（`sdk/pluginabi/v2/`：`cliproxy_plugin_init_v2` 导出、protobuf 元数据 + 独立原始段、`cpa_frame_v2` wire 协议，Go 示例用 `sdk/pluginabi/v2/native.Init` 实现）；宿主 loader（Unix `dlsym` / Windows `FindProc`）优先 `cliproxy_plugin_init_v2`，缺失才回退旧 `cliproxy_plugin_init`，失败不会重放旧入口；`pluginabi.ABIVersion` 仍为 1；官方 22 组 52 个示例默认双入口，CLIProxyAPI 与 CLIProxyAPIHome 混合升级需双入口工件。② `SchemaVersion` 15 → 16：新增可选 `Capabilities.SessionBindingRestorer` 与 `session_binding.restore.lookup/event/release`（`internal/pluginhost/session_binding_restore.go`），`sdk/pluginapi/types.go` 纯加法；`internal/pluginhost` 增加 v2 协议适配（`body_v2.go`/`callbacks_v2.go`/`client_v2.go`/`loader_v2*.go`/`genwire`）、executor attempt 取消与宿主回调抽层，凭证/配额/路由行为未见破坏。**本插件不涉及强制改造**：仍只导出 `cliproxy_plugin_init`（ABI 1），v8.1.31 宿主回退加载 v1 正常工作；未实现 Scheduler/affinity，未声明 `SessionBindingRestorer`；405 上游响应已由 `errclass` 映射为 `request_scoped`，与宿主 v8.1.30 的 405 分类一致。其余变更（Grok 1080p 映射、meta schema、video/Home KV、routing cooldown 状态码配置、Cloudflare 403 1010 分类、moego alpha.6、docs）属消费侧或宿主内部。验证：临时 `-modfile` 指向 v8.1.31（零代码改动，`go mod tidy` 仅将 indirect `moego` 升到 `v0.1.0-alpha.6`）`go build`/`go vet` 通过，`go test -count=1 -tags debug ./...` 全绿。**本次未升级 `go.mod` pin**：当前 v1 产物仍被宿主完整支持；升到 v8.1.31 会把插件 Schema 抬到 16、宿主下限抬到 v8.1.31，而新增能力（会话绑定恢复）本插件不使用，按「宿主先行」原则保持 pin = v8.1.18 / Schema 12。**后续可选**：若要在混合升级场景更稳妥或获得 ABI v2 的 protobuf / 零拷贝流式收益，可评估为本插件增加 `cliproxy_plugin_init_v2` 双入口（Go 侧用 `sdk/pluginabi/v2/native.Init`），该迁移不是当前版本的兼容性要求。

**2026-12-17 已完成 v8.1.29 兼容性审计（仅审计，未升级 pin）：插件零改动，Schema 12 产物可直接在 v8.1.29 宿主运行。** v8.1.22→v8.1.29 共 87 个提交（compare 文件列表 300 条截断，改为按目录逐文件比对）：`sdk/pluginabi/types.go` 将 `SchemaVersion` 由 13 升至 15，新增 `SchemaVersionSessionBindingAdvisor`（14）、`SchemaVersionSessionBindingOutcomeObserver`（15）与 `MethodSessionBindingOutcome="session_binding.outcome"`；`sdk/pluginapi/types.go` 纯加法（`Capabilities.SessionBindingAdvisor`/`SessionBindingOutcomeObserver`、`SessionBindingOutcome{Applied,Superseded,Unbound}`、`SessionBindingOutcomeEvent`、`SessionBindingOutcomeObserver` 接口）；`sdk/pluginhost/host.go` 仅新增 `HasSessionBindingAdvisor`/`AdviseSessionBinding`/`AdviseSessionBindingWithOutcome` 与路由类型别名。`internal/pluginhost` 变更集中在可选能力与宿主管理面：`rpc_schema.go`/`rpc_client.go` 透传两个新能力（分别要求 schema ≥ 14/15），`scheduler.go` 增加会话绑定顾问与结果通知，`management.go` 增加 v8 插件管理路由与原子 scoped 调用，loader/shadow/client_guard/host 增加 artifact SHA256 与 runtime generation（panic 熔断改按 generation 作用域，重载后的新代不再被旧代熔断），auth 规则重构新增 `plugin_owned` 标记并从 StorageJSON 继承 `auth_kind`/`use_siwc`。**本插件不受影响**：注册能力仍为 `model_provider`/`auth_provider`/`executor`/`quota_provider`，未实现 Scheduler/ManagementAPI/拦截器，未声明新能力；凭证语义复核——本插件凭证文件无 `auth_kind`/`use_siwc`/prefix，依赖 `api_key` 属性被判定为 APIKey，`credential_refresh_policy.go` 仍对 `AuthKindAPIKey` 返回空 `CredentialRefreshCheck`（15 分钟自驱体检仍必要），`preserveAuthDisabledState` 仍单向保留 `Disabled`，`email` Metadata 展示不变。其余变更集中在 Codex/Gemini/Claude/Antigravity/Google Ultra 等 provider、translator 与 SDK 新增共享凭证 helper，属消费侧。验证：临时 `-modfile` 指向 v8.1.29（零代码改动）`go build`/`go vet` 通过，`go test -count=1 -tags debug ./...` 全绿。**本次未升级 `go.mod` pin**：升到 v8.1.29 会把插件 Schema 抬到 15、宿主下限抬到 v8.1.29，而新增能力本插件并不使用，按「宿主先行」原则保持 pin = v8.1.18 / Schema 12。

**2026-12-12 已完成 v8.1.22 兼容性审计（仅审计，未升级 pin）：插件零改动，Schema 12 产物可直接在 v8.1.22 宿主运行。** v8.1.18→v8.1.22 共 30 个提交、184 个文件，插件体系相关仅 7 个：`sdk/pluginabi/types.go` 将 `SchemaVersion` 由 12 升至 13，并新增 `SchemaVersionResponseInterceptorOmitRequestBodies` / `SchemaVersionStreamChunkHeaderInitOmitRequestBodies`（均为 13）；`sdk/pluginapi/types.go` 纯加法（`Capabilities.ResponseInterceptorOmitRequestBodies`、`Capabilities.StreamChunkOmitRequestBodiesOnHeaderInit` 两个 bool 及注释）；`internal/pluginhost` 由 `rpc_schema.go`/`rpc_client.go` 透传这两个可选能力，`adapters_interceptors.go` 仅在插件声明且 schema ≥ 13 时省略 `OriginalRequest`/`RequestBody`，并为旧的 <v3 流拦截器新增「流起始未快照 body 则跳过该插件」的保护，另新增 issue8981 测试。**本插件不受影响**：注册能力只有 `model_provider`/`auth_provider`/`executor`/`quota_provider`，未实现 Request/Response/StreamChunk 拦截器，也未声明新增 flag；未声明时宿主行为与旧版完全一致（仍发送请求体）。其余变更集中在 meta HTTP/1.1、Claude/Codex/Antigravity/Gemini/translator、management 模型发现等宿主内部，属消费侧修复。验证：临时 `-modfile` 指向 v8.1.22（零代码改动）`go build`/`go vet` 通过，`go test -count=1 -tags debug ./...` 全绿。**本次未升级 `go.mod` pin**：升到 v8.1.22 会把插件 Schema 抬到 13、宿主下限抬到 v8.1.22，而新增能力本插件并不使用，按「宿主先行」原则保持 pin = v8.1.18 / Schema 12。

**2026-11-23 已完成 v8.1.1 宿主兼容性审计：插件零改动，现有 `.so` 可直接运行。** 本次仅更新审计基线，未升级 `go.mod` 的 SDK pin（仍为 v8.0.80）。v8.0.80→v8.1.1：`sdk/pluginabi/types.go` SHA256 一致、`sdk/pluginapi` 与 `internal/pluginhost/{rpc_schema.go,loader_*.go,abi.go}` 字节级一致（ABI 1 / Schema 10 未变）；`internal/pluginhost` 仅 `scheduler.go`（多 Scheduler 回落）与 `adapters_interceptors.go`（metadata 克隆去重键）变化，本插件未实现 Scheduler/拦截器；moego 从 `alpha.4` 升至 `alpha.5`（仅宿主依赖），`json.RawMessage` 仍是 stdlib 别名，流式解码优化不影响 envelope。v8.1.1 其余变更集中在 Copilot/Devin/Antigravity/Codex/xAI 等 provider 内部。用临时 modfile 指向 v8.1.1 编译通过（零代码改动）；全量测试与交叉编译在真正升级 pin 时仍需重跑。

**2026-11-28 已完成 v8.1.8 宿主兼容性审计（初始仅审计，同日随后升级 pin）：插件零改动，Schema 10 旧 `.so` 可直接在 v8.1.8 宿主运行。**v8.1.1→v8.1.8：`ABIVersion` 仍为 1，`SchemaVersion` 由 10 升至 11，新增 `scheduler.pick.cancel` 与 `host.context.done/wait`；`sdk/pluginapi` 仅新增 `SchedulerPickCancel`、`ExecutorAuthProviders` 与 HostContext 结构。宿主只拒绝“插件 Schema > 宿主 Schema”（规则见 `rpc_client.go`：`resp.SchemaVersion > pluginabi.SchemaVersion` 即拒绝）；未升级前本插件声明 10 可在 v8.1.8 运行，升级后声明 11 则要求宿主 ≥ v8.1.8。这些能力分别面向 Scheduler 与 Home 插件执行器，本插件未实现 Scheduler/Home，无需声明。`internal/pluginhost` 的变更集中在多 Scheduler 取消、Home 本地执行器分派/静态模型、插件重载与重配置保留、凭证对账（原子写、`Unavailable` 对账、`credential_quota` 验证释放）；标准 Executor 路径与 API-key 自动刷新排除逻辑未变（`AuthKindAPIKey` 仍不参与 auto-refresh），新对账只清 `Unavailable`，不清插件设置的 `Disabled`。最初用临时 `-modfile` 指向 v8.1.8 编译 `build_rc=0`；随后按需求正式升级 pin 到 v8.1.8（见下一条），插件现声明 Schema 11，宿主必须 ≥ v8.1.8。

**v8.0.80 → v8.1.8 升级执行记录（2026-11-28，已完成）：代码零改动，仅 `go.mod`/`go.sum`。** 变更：`github.com/router-for-me/CLIProxyAPI/v8 v8.0.80 → v8.1.8`，`go mod tidy` 顺带把 `github.com/MoeForge/moego` 从 `v0.1.0-alpha.4` 升到 `v0.1.0-alpha.5`（仍为 indirect，无需 `replace`）。插件代码、`main.go`、注册 payload 均未改动——`registrationResult.SchemaVersion` 取自 `pluginabi.SchemaVersion` 常量，故自动变为 11，`cliproxy_plugin_init` 的 ABI 校验仍为 1。验证结果：`go build`/`go vet` 通过；`go test -count=1 -tags debug ./...` 全绿；`go test -count=1 -race ./internal/plugin/` 通过；CGO 交叉编译（zig cc `x86_64-linux-gnu.2.17`）`.so` = 7,281,936 字节（较 v8.0.80 基线 7,281,120 仅 +816 字节），ELF64/ET_DYN/x86-64、`libc.so.6` glibc 依赖、4 个导出符号全部不变。已核对 `ABIVersion=1` / `SchemaVersion=11` 实际生效。**注意：Schema 11 意味着宿主必须 ≥ v8.1.8，旧宿主会在 `rpc_client.go` 的 `resp.SchemaVersion > pluginabi.SchemaVersion` 检查处拒绝加载本插件。**

### SDK pin 升级记录与注意事项（v8.0.50 → v8.0.77 → v8.0.80 → v8.1.1 → v8.1.8 → v8.1.15 → v8.1.18，当前 pin = v8.1.18；v8.1.31 已审计未升级）

**v8.1.15 → v8.1.18 升级执行记录（2026-12-08，已完成）：代码零改动，`go.mod`/`go.sum` 为唯一代码侧变更。** ⚠️ 本次与前几次不同：**`SchemaVersion` 由 11 升到 12，宿主下限被抬高到 v8.1.18**。变更：`github.com/router-for-me/CLIProxyAPI/v8 v8.1.15 → v8.1.18`；moego 仍为 `v0.1.0-alpha.5`（indirect）。逐文件比对：`sdk/pluginabi/types.go` 仅 +14/−1（`SchemaVersion=12`、新常量 `SchemaVersionCompaction`、`MethodCompactionCompact/Seal/Expand`），**无任何已有结构体改动**；`sdk/pluginapi/types.go` 纯加法 +210/−0（`CompactionProvider` 接口与 `Compaction*` 类型、`UsageMeasurement` 系列、`ModelRouteRequest.Alt`、`ModelInfo.SupportsDecisions`）；`sdk/pluginhost` 字节级一致；`internal/pluginhost` 新增 `compaction.go`/`adapters_executors_compaction.go`，usage measurements 贯通到 `UsageDetail.Measurements`，`stream_bridge.go` 增加调用方身份校验（`matchesCaller`）；`sdk/cliproxy/auth` 40 文件变动但语义不变——`AuthKindAPIKey` 仍在 `auto_refresh_loop.go:468` 被摘除（插件的 15 分钟自驱体检仍必要）、`preserveAuthDisabledState` 仍单向保留 `Disabled`、插件使用的 8 个 `ErrorCode*` 常量全部保留。**本插件不受 compaction 影响**：`usesHostResponsesCompaction` 要求 `inputFormat == outputFormat == openai-response` 才为真，标准 Executor 路径走 else 分支，且无 `CompactionHooks` 时 `expandResponsesCompactionCapsules` 直接返回。**`matchesCaller` 身份校验安全**：宿主在 C ABI 边界用 `withHostCallbackIdentity(ctx, entry.pluginID, entry.instance)` 注入，`entry.instance` 与 `rpcPluginAdapter.instance` 是同指针（均来自 loader 的 `hostCallbackInstance`），故 `host.stream.emit/close` 恒匹配。

**⚠️ Schema 迁移必须宿主先行（本次实测结论，务必遵守）**：用真实 CPA 二进制做了两组加载实验——(A) schema 12 插件 + **v8.1.15 宿主** → `pluginhost: plugin opencode-cliproxyapi plugin.register failed: plugin schema version 12 is not supported`，插件不加载；(B) schema 11 插件 + **v8.1.18 宿主** → `plugin loaded` + `plugin registered version=…`，正常工作。原因是 `internal/pluginhost/rpc_client.go` 的 `resp.SchemaVersion > pluginabi.SchemaVersion` 只拒绝**高版本插件**。因此升级步骤固定为：① 先改服务器 `CPA_VERSION` 升到目标版本并重启验证；② 再升级 `go.mod` pin 并发版。反过来会造成插件被宿主拒绝、模型全部消失。若必须回滚插件，用 `SchemaVersion` 未超宿主上限的旧产物。

验证：`go build`/`go vet` 通过；`go test -count=1 -tags debug ./...` 全绿；`go test -count=1 -race ./internal/plugin/ ./internal/catalog/` 通过；CGO 交叉编译（zig cc `x86_64-linux-gnu.2.17`）`.so` = 7,327,424 字节（较 v8.1.15 基线 7,326,240 仅 +1,184 字节），ELF64/ET_DYN/x86-64、`libc.so.6` glibc 依赖、4 个导出符号全部不变。版本号 1.0.2 → 1.0.3。

**v8.1.8 → v8.1.15 升级执行记录（2026-12-05，已完成）：代码零改动，仅 `go.mod`/`go.sum`。** 变更：`github.com/router-for-me/CLIProxyAPI/v8 v8.1.8 → v8.1.15`；`go mod tidy` 后 moego 仍为 `v0.1.0-alpha.5`（indirect，无需 `replace`）。逐文件比对（v8.1.8 vs v8.1.15，Go 模块缓存 SHA256）：`sdk/pluginabi/types.go`、`internal/pluginhost/{abi.go,rpc_schema.go,loader_unix.go,loader_windows.go,management.go,quota_provider.go,model_router.go,executor_route.go,http_bridge.go,http_operation_bridge.go,host.go,auth_callbacks.go}` **字节级一致**；`ABIVersion=1` / `SchemaVersion=11` 未变，故宿主下限仍是 v8.1.8，已部署的 v8.1.8 宿主无需升级即可加载本产物。插件面唯一变化是加法：`sdk/pluginapi/types.go` 新增 `ModelInfo.SupportsDecisions`（+`GetSupportsDecisions()`）与 `SchedulerPickResponse.{RejectHTTPStatus,RejectRetryAfterSeconds,RejectBody}`；`internal/pluginhost/adapters.go`、`sdk/pluginhost/host.go` 仅透传 `SupportsDecisions`。本插件不实现 Scheduler / Decisions / Home 执行器，均不涉及。其余变更集中在宿主内部（Antigravity Hub/credits、Copilot Fusion、Claude cloak/TLS、Codex、WS/SSE 投递对账、`usage.SupportStreamDelivery`/`WaitStreamDelivery`、`NormalizePluginPersistFileName`、`reconcileDisabledEraUnavailability`）。**流式投递对账（v8.1.9/v8.1.15 + #8733）是本区间最值得关注的宿主侧改动，但它是消费侧逻辑**：宿主用 `ObservePluginExecutorTerminalChunk` 识别终止帧（`[DONE]`、`message_stop`、`response.completed`、`finish_reason` 等），插件已按这些形态产出终止帧，因此协商可正常工作，插件无需配合。凭证语义复核：`auto_refresh_loop.go` 仍在 `AuthKindAPIKey` 处提前返回（API-key 凭证不参与 auto-refresh），`preserveAuthDisabledState` 仍单向保留 `Disabled`，`reconcileDisabledEraUnavailability` 只清宿主自己的 `Unavailable` 冷却态（显式跳过 `Disabled`/`StatusDisabled`）——插件 15 分钟自驱动体检、最后凭证保护、换 Key=新 ID 等约定全部继续成立。验证：`go build`/`go vet` 通过；`go test -count=1 -tags debug ./...` 全绿；`go test -count=1 -race ./internal/plugin/` 通过；CGO 交叉编译（zig cc `x86_64-linux-gnu.2.17`）`.so` = 7,326,240 字节（较 v8.1.8 基线 7,312,360 约 +14KB，源于宿主消费侧改动），ELF64/ET_DYN/x86-64、`libc.so.6` glibc 依赖、4 个导出符号全部不变。

**v8.1.1 → v8.1.8 宿主兼容结论（2026-11-28，审计结论；同日已据此外正式升级 pin）：代码零改动。** `sdk/pluginabi`：ABI 1 不变，Schema 10→11，新增 `SchemaVersionSchedulerPickCancel`、`MethodSchedulerPickCancel`、`MethodHostContextDone`、`MethodHostContextWait`；`sdk/pluginapi` 仅加法（`SchedulerPickCancel`、`ExecutorAuthProviders`、`HostContext*`）。`internal/pluginhost`：`scheduler.go`/`rpc_client.go` 增加取消推送，`executor_route.go`/`adapters_executors.go` 增加 Home 本地执行器分派与静态模型，`host.go` 增加重载/重配置保留；`rpc_schema.go` 仅新增可选字段/方法，现有方法名与 JSON 字段未变。`sdk/pluginhost/host.go` 仅新增 `StaticExecutorModels()`。moego 仍为 `alpha.5`，`RawMessage` 仍为 stdlib 别名。临时 `-modfile` 指向 v8.1.8 编译 `build_rc=0`；Schema 10 的旧 `.so` 可在 v8.1.8 加载。**已升级 pin，故现在声明 Schema 11，宿主需 ≥ v8.1.8。**

**v8.1.1 → v8.1.8 的凭证语义补充（2026-11-28 复核）**：v8.1.8 的 `fix(auth): reconcile disabled-era and orphaned unavailable flags`（#8523）改动了 `sdk/cliproxy/auth/metadata_merge.go` 的三元合并与 `conductor_lifecycle.go` 的 `reconcileDisabledEraUnavailability`。结论：**`Disabled` 仍是单向保留**（`preserveAuthDisabledState` 只写 true；新的 reconcile 显式跳过 `auth.Disabled || Status == StatusDisabled` 的凭证），新逻辑清理的是宿主自己的 `Unavailable` 冷却态（`StatusActive` 且无冷却截止/无 auth error 的孤立标志），不触碰插件基于 401 设置的禁用。因此「凭证身份 = Key 哈希」「最后凭证保护」「换 Key 表现为新 ID」等约定在 v8.1.8 上依然成立。

**v8.0.80 → v8.1.1 宿主兼容结论（2026-11-23，仅审计，未升级 pin）：代码零改动。** `sdk/pluginabi/types.go` SHA256 一致（`bf513d7c…`），ABI 1 / Schema 10；`sdk/pluginapi` 整目录一致；`rpc_schema.go`、`loader_unix.go`/`loader_windows.go`、`abi.go` 一致。`internal/pluginhost` 仅多 Scheduler 回落（`scheduler.go`）与拦截器 metadata 克隆去重键（`adapters_interceptors.go`）；`sdk/pluginhost/host.go` 新增 `SchedulerWantsAllPriorityCandidates()`，均为加法且本插件不涉及。moego `alpha.4`→`alpha.5` 仅改流式解码器前缀校验，`RawMessage` 仍为 `encoding/json.RawMessage` 别名。临时 `-modfile` 指向 v8.1.1 编译 `build_rc=0`；宿主 v8.1.0/v8.1.1 均可加载当前 `.so`。若升级 pin 到 v8.1.1，预期只需 `go.mod`/`go.sum` 变更，并重跑 `-tags debug` 全量测试、`-race` 与 CGO 交叉编译。

**v8.0.77 → v8.0.80 升级结论：代码零改动，依赖与共享库体积均不变。** v8.0.77→v8.0.80 的插件面变更全部为加法且集中在 `ResponseInterceptRequest`（`Kind`/`TerminateScope`/`Metadata`/after-auth termination），本插件不实现响应拦截器，透明无感。`sdk/pluginabi/types.go`（SHA 一致）、`rpc_schema.go`、`loader_*.go`、`abi.go` 字节级不变；`go.mod` 上游依赖（moego `v0.1.0-alpha.4`）完全一致，`go mod tidy` 无新增。实测 `.so` 体积 7,281,120 字节，与 v8.0.77 基线完全相同；ELF64/ET_DYN/x86-64、`libc.so.6` glibc 依赖、4 个导出符号全部不变。

**v8.0.50 → v8.0.77 历史结论（仍有效）：代码零改动，主要成本是依赖与共享库体积。** v8.0.50→v8.0.77 的插件面类型均为加法；本插件只 import `sdk/pluginabi` 与 `sdk/pluginapi`，编译/测试无需修改。实测共享库 `.so` 从 6,829,472 增至 7,281,152（+451,680，约 +6.6%），导出符号与 glibc 依赖不变。

**moego 依赖已处理**：v8.0.77/v8.0.80/v8.1.0 直接依赖 `github.com/MoeForge/moego v0.1.0-alpha.4`，v8.1.1 起升至 `v0.1.0-alpha.5`（v8.1.8 仍为 alpha.5，本仓库当前 pin 已随之解析为 alpha.5）；`go mod tidy` 会把它加入 `go.mod`（indirect）；**不需要 `replace`**。此前 v8.0.74 的 `alpha.3 => router-for-me/moego v0.1.3` replace 说明已过时，勿再照搬。alpha.5 的 `json.RawMessage` 仍是 `encoding/json.RawMessage` 的别名（改动仅在流式解码器前缀校验），与 stdlib 二进制兼容，现有 `encoding/json` envelope 序列化保持有效。

**未来升级的检查点**：① 若 `Envelope.Result` 不再是 stdlib 别名，需改用 `moego/json` 序列化 envelope；② 采用 `UsageAttribution` / `SchedulerContinuity` / `SchedulerPickCancel` / `ExecutorAuthProviders` / 新 `UsageDetail` 字段前先评估收益；③ 升级后至少跑 `go test -tags debug ./...`、`go test -race ./internal/plugin/`、CGO 交叉编译并复核体积/导出符号；④ 在目标宿主版本上做一次 E2E 冒烟。

### 关于 `/v0/management` 的「废弃」注记（不要误读）

CPA 仓库 `AGENTS.md` 声称 `/v0/management` 已废弃——那**仅针对内核自身管理端点的维护策略**（v8 新功能只进 `/v8/management`，v0 冻结只修编译错误），不是移除。官方文档 `docs/management-api-v8.md` 明确 "The existing `/v0/management` API remains supported"。

而**插件 Management API** 虽挂在同一前缀下，但属于 `internal/pluginhost` 子系统，是活跃维护的：

- `pluginhost/management.go` 的 `managementBasePath = "/v0/management"` 仍是插件路由注册的现行常量
- v8 的插件商店、插件配置（`/plugins/:id/config`）、插件额度（`/plugins/:id/quota`）端点全部挂在 `/v0/management` 组下
- 官方示例 `examples/plugin/management-api` 即此模式

**结论：插件路由继续挂 `/v0/management` 是正确且安全的。** 若未来 CPA 官方迁移插件路由前缀，本插件只需改两处：`main.go` 的 `matchPath` 前缀列表 + `resources/index.html` 里面板 `fetch` 的请求路径字符串。

### 升级新版 CPA 时的审计项

1. `sdk/pluginabi/types.go`：核对 `ABIVersion`（当前 1）与 `SchemaVersion`（当前 11）是否变化；若变化需同步 `main.go` 的 `cliproxy_plugin_init` 与 `registrationPayload`
2. `internal/pluginhost/loader_*.go`：核对 C ABI 结构体与 `cliproxy_plugin_init` 符号名是否变化
3. `internal/pluginhost/rpc_schema.go`：核对方法名（`plugin.register` / `management.register` / `management.handle` / `host.http.*`）与 JSON 字段名（rpc 外壳小写 tag、pluginapi 结构体大写无 tag）是否变化
4. `internal/api/server_management.go`：确认插件路由的挂载与鉴权方式是否迁移
5. 关注新增能力是否值得采用：如 `quota_provider`（注意：其凭据模型绑定 CPA auth 体系，本插件的配置式 API Key 模型不匹配，宿主不会为其发起 `quota.fetch`，暂不采用——详见 2026-10 合规审计记录）

### 已知行为差异（勿重复排查）

- **API-key 类凭证不会被 auto-refresh 调度**（v8.0.50 与 v8.0.61 均如此）：`sdk/cliproxy/auth/auto_refresh_loop.go` 的 `nextRefreshCheckAt` 在 `authPreferredInterval`（`refresh_interval_seconds` 的消费点）之前就返回 false 摘除 `AuthKindAPIKey`，`handleDueAuth` 对 `!shouldSchedule` 直接 `remove` 不执行刷新。因此带 `api_key` 属性的凭证永远不会收到周期性 `auth.refresh`——周期性健康检查必须由插件自驱动。`auth.refresh` 仍会在请求 401 的错误驱动刷新与管理界面手动刷新时到达。
- `preserveAuthDisabledState`（refresh 响应的单向 Disabled 保留）是 **v8.0.61 新增**：v8.0.50 的 pluginhost `RefreshAuth` 会直接采信插件响应中的 `Disabled`，健康刷新响应会把已禁用凭证洗白。插件侧已通过回填 `StorageJSON.disabled` 规避，但升级审计时注意这一差异。

- `host.http.do` 的请求体**没有 timeout 字段**，`timeout_ms` 会被宿主静默忽略。真实超时依赖 `host.http.operation_open` + 请求携带 `operation_id` + 超时后 `host.http.cancel`（已在 `hostbridge.go` 实现，旧版宿主自动降级为不可取消请求）
- `plugin.quiesce` 已显式处理（返回空成功信封）。v8.0.61 起宿主为 quiesce 引入 needsRecovery 状态机（`callQuiesceWithOutcome`）：quiesce 失败/不支持的插件在热替换回滚时会被标记需要恢复；由于本插件正确响应成功信封，行为不受影响，但若未来移除该处理器需重新验证热替换流程。
