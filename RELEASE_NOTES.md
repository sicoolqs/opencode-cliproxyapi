## v1.0.4

### 新增

- **认证文件卡片显示账号邮箱**：卡片标题不再是固定的文件名（如 `Personal`），而是该 Key 所属账号的邮箱。多把 Key 分属不同账号时一眼可辨。
  - 取数端点为 Console `GET /console/api/v2/me`（文档标注 `access: any_key`，即使 Models-only 权限的 Key 也能应答，不消耗 token）；
  - **账号 ID 绝不显示**：上游报文里的 `credential.user.id` / `key_id` 在解码时即被丢弃，只保留 email；
  - 每个 Key 仅在缺失邮箱时查询一次，成功后写入凭证文件（`email` 字段），此后不再请求；
  - 查询失败纯属性能展示问题：凭证不受任何影响，下一轮自动重试；
  - 新增配置 `account-url`（默认 `https://opencode.ai/console/api/v2/me`），设为空字符串可整体关闭。

### 升级说明

- 直接替换插件产物并重启即可。首次注册会为每个 Key 补一次 `/me` 查询并回填邮箱到凭证文件（文件中其他字段不变）。
- 宿主要求不变：`v8.1.18+`（本项目以 CPA v8.1.25 完成本功能的端到端验证）。

## v1.0.3

### ⚠️ 升级前必读：宿主必须先升级

本版本将 SDK pin 升到 CPA `v8.1.18`，插件声明的 `SchemaVersion` 从 11 变为 **12**。CPA 的规则是「宿主 Schema ≥ 插件 Schema」，所以：

- **v8.1.18 之前的宿主会拒绝加载本插件**，日志报 `plugin schema version 12 is not supported`，接口上模型会全部消失。
- 正确顺序：先升级 CPA 镜像到 `v8.1.18+` 并重启确认插件列表正常，再替换插件产物。
- 若暂时无法升级宿主，请继续使用 `v1.0.2`（Schema 11，在 v8.1.18 上同样可用）。

### 技术说明

- SDK pin：`github.com/router-for-me/CLIProxyAPI/v8 v8.1.15 → v8.1.18`，代码零改动（`go.mod`/`go.sum` 为唯一变更）。
- `ABIVersion` 仍为 1；`SchemaVersion` 11 → 12，新增 compaction 相关常量与方法名，**无任何已有结构体改动**。
- v8.1.18 新增的 Responses compaction 接管（`compaction.compact/seal/expand`）与 usage measurements 对两种计划透明：本插件不声明 `compaction_provider`，标准 Executor 路径不受影响。
- 从 v8.1.18 起宿主对 `host.stream.emit/close` 增加调用方身份校验；插件在 C ABI 边界携带的身份与 stream 打开者一致，实测流式输出正常。

### 升级说明

- 只改插件产物，插件 ID、provider、凭证与配置键均未变化，无需迁移。

## v1.0.2

### 修复

- **退订 OpenCode Go 不再是「黑盒」**：取消订阅后，Go 目录接口返回 `403`（`EntitlementError`）。此前该状态在插件里完全静默，且冷启动会因 Go 目录失败而连带丢掉 Zen 目录。现在：
  - Go 模型从目录中撤下（不再把永远 403 的模型无限期挂在列表里），**不受 `catalog.stale-while-unavailable` 保护**；
  - Zen 目录照常刷新并继续服务，两条腿互不短路；
  - 请求已撤下的 Go 模型返回 `403 auth_failure` 并说明「subscription required」，不再误报 `invalid model`；
  - 额度卡片显示「订阅未生效」说明分组，而不是整卡报错；
  - 凭证保持启用（同一把 key 仍在服务 Zen），只记录一条含指纹的 warn 日志。
- **Zen 快照真正得到保留**：文档一直声称 Zen 刷新失败会保留上一份快照，但 `Manager.zenRaw` 此前只声明未赋值，实际会丢掉 Zen 模型。本次修复，并让 `SeedFrom` 同时播种两个计划平面（否则 outage 期间重配置会让 Zen 模型消失一个刷新周期）。
- **凭证探测区分 403 的两种含义**：新增 `credentialUnentitled`，只有 `403` + `EntitlementError`/`Account.Disabled`/`OpenCode Go subscription required` 才判为订阅失效；其他 403（WAF、代理注入）仍视为「不确定」，不会把瞬时拦截当成退订。

### 技术说明

- SDK pin：`github.com/router-for-me/CLIProxyAPI/v8 v8.1.8 → v8.1.15`。`pluginabi` 与 `internal/pluginhost` 关键文件字节级一致，`ABIVersion=1` / `SchemaVersion=11` 未变，**宿主下限仍为 v8.1.8**。
- 插件面唯一变化是加法（`ModelInfo.SupportsDecisions`、`SchedulerPickResponse.Reject*`），本插件不实现 Scheduler / Decisions，不涉及。

### 升级说明

- 直接替换插件产物并重启 CLIProxyAPI 即可。插件 ID、provider、凭证与配置键均未变化，无需迁移。

## v1.0.1

### 新增

- **管理面板插件列表显示图标与友好名称**：列表标题由插件 ID `opencode-cliproxyapi` 改为显示名 **OpenCode (Go 订阅 + Zen 按量付费)**，作者显示为 `sicoolqs`，并显示 OpenCode 官方标志图标。
- 图标编译在插件内部（`internal/logo/logo.svg`），不依赖外部网络；随系统深浅色自动切换配色，方形不透明底板保证在面板的任意主题下都完整可见。

### 升级说明

- 只需替换插件产物并重启 CLIProxyAPI，图标随新产物即刻生效。插件 ID、provider、凭证与配置键均未变化。
- 宿主注册日志的 `plugin_name` 字段随显示名变化，脚本请按 `plugin_id` 匹配。

## v1.0.0

### 重要变更

- **插件更名为 `opencode-cliproxyapi`**（原 `opencode-go-cliproxyapi`）。构建产物同步改名：`opencode-cliproxyapi.so` / `.dll` / `.dylib`。升级时请删除旧文件。
- **provider ID 改为 `opencode`**（原 `opencode-go`），凭证 ID 前缀同步变为 `opencode-key-<sha256>`。这是凭证卡片的标题来源，升级前必须手工迁移服务器上的凭证文件（见「升级说明」）。
- **同时支持 OpenCode Go（订阅）与 OpenCode Zen（按量付费）**。两者共用同一把 API key，无需分别配置。

### 新增

- **Zen 计划接入**：配置 `zen.enabled: true` 后，插件会同时拉取 Zen 模型目录（`https://opencode.ai/inference/v1/models`）与 Go 目录（`.../inference/go/v1/models`），并合并发布。Zen 模型使用 `opencode-zen/<id>` 前缀，Go 模型使用 `opencode-go/<id>`。
- **交集模型双版本**：同时存在于两个目录的模型（如 `glm-5.3-flash`、`deepseek-v4.1-flash`）会注册两条独立记录：
  ```yaml
  opencode-go/glm-5.3-flash     # 走订阅额度
  opencode-zen/glm-5.3-flash    # 走 Zen 余额
  ```
  裸模型 ID（`glm-5.3-flash`）默认解析到 Go，保持向后兼容。
- **单卡片双额度**：认证文件仍只有一张卡片，一次刷新同时更新两组额度：
  - `OpenCode Go` 分组：5 小时 / 每周 / 每月三个窗口的百分比
  - `OpenCode Zen` 分组：账户可用余额（美元），附计费模式与信用额度
- **客户端协议自适应对两个计划均生效**：Zen 模型同样遵循 `routing.mode`（`native` / `prefer-client-protocol` / `anthropic`）与 `route-overrides`，不因换计划而降级。

### 技术说明

- Zen 余额接口为 `https://opencode.ai/console/api/billing/status`，返回 `availableMicroCents`（1/1,000,000 美分）。该金额以文本形式呈现，因为宿主 `QuotaBucket` 没有货币字段。
- Zen 目录中非文本模型（embeddings / systemone / videos / transcriptions）会被诊断性排除，与 Go 目录的处理一致。
- Zen 目录刷新失败不会影响 Go 目录：上一份 Zen 快照继续服务，并输出一条诊断。Go 与 Zen 的失败互相隔离。
  - 注：v1.0.0/v1.0.1 中「保留上一份 Zen 快照」实际未生效（`zenRaw` 只声明未赋值），v1.0.2 修复。
- 未配置 `zen:` 段时行为与 v0.2.x 完全一致（仅拉取 Go 目录）。

### 配置示例

```yaml
plugins:
  configs:
    opencode-cliproxyapi:
      enabled: true
      api-keys:
        - value: "oc_sk_..."
          name: "Personal"
      routing:
        mode: "prefer-client-protocol"
        allow-translation: true
      zen:
        enabled: true          # 开启后同时支持 Go 与 Zen
```

### 升级说明

- 用 `opencode-cliproxyapi.so`（或对应平台产物）替换旧的 `opencode-go-cliproxyapi.so`。
- CPA 配置中 `plugins.configs.opencode-go-cliproxyapi` 改名或新增为 `plugins.configs.opencode-cliproxyapi`。
- 需要 Zen 时在配置中加 `zen.enabled: true`；不加则维持原行为。
- **迁移已有凭证**（provider 改名，必须先做）。在 `auths/` 目录下把旧凭证文件的 `type` 与 `id` 改成新值，例如：

  ```json
  {"type":"opencode-go","id":"opencode-go-key-<sha256>","api_key":"oc_sk_...","label":"Personal"}
  ```

  改为：

  ```json
  {"type":"opencode","provider":"opencode","id":"opencode-key-<sha256>","api_key":"oc_sk_...","label":"Personal"}
  ```

  `<sha256>` 是 API key 的 SHA-256 十六进制值，可直接沿用旧 ID 后半段，只替换前缀。
  未迁移的凭证不会被识别为本站插件，会显示为未知 provider。

- 重启 CLIProxyAPI。

**完整变更记录**：https://github.com/sicoolqs/opencode-cliproxyapi/compare/v0.2.2...v1.0.0
