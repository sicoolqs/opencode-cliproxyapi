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
