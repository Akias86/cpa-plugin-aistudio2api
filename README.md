# AIStudio2API Native · CLIProxyAPI 插件

<p align="center">
  <strong>简体中文</strong> | <a href="./README_EN.md">English</a>
</p>

<p align="center">
  <a href="https://github.com/Mag1cFall/AIStudio2API"><img src="https://img.shields.io/badge/Upstream-Mag1cFall%2FAIStudio2API-blue?style=flat-square" alt="Upstream AIStudio2API" /></a>
  <a href="https://github.com/router-for-me/CLIProxyAPI"><img src="https://img.shields.io/badge/Host-CLIProxyAPI%20C%20ABI%20v1-emerald?style=flat-square" alt="CLIProxyAPI C ABI v1" /></a>
  <a href="./LICENSE"><img src="https://img.shields.io/badge/License-MIT-green?style=flat-square" alt="MIT License" /></a>
</p>

> **项目说明与致谢（Upstream Attribution）**  
> 本项目是将 **[Mag1cFall/AIStudio2API](https://github.com/Mag1cFall/AIStudio2API)** 完整移植为 **[CLIProxyAPI](https://github.com/router-for-me/CLIProxyAPI)** 原生动态库插件（Native C ABI v1 / Schema v10）的开源项目。  
> 核心协议栈（MakerSuite `GenerateContent`、Build `CodeAssistantOffline`、Firefox/uTLS 浏览器指纹伪装、进程内 SpiderMonkey BotGuard WAA 虚拟机、多账号冷却调度与多协议转换）均源自 **[Mag1cFall/AIStudio2API](https://github.com/Mag1cFall/AIStudio2API)**，遵循 [MIT License](./LICENSE)。

> [!WARNING]
> **关于 `-build` 代码助手模型的风控保护说明（`v1.2.5` 默认禁用保护）**  
> 自 `v1.2.4` 起（同步上游 [`Mag1cFall/AIStudio2API`](https://github.com/Mag1cFall/AIStudio2API) 与 [#11](https://github.com/jianli9158/cpa-plugin-aistudio2api/issues/11)），插件默认关闭全部 `-build` 后缀代码助手（Applet）模型（`enable_assistant_models: false`），原因如下：
> 1. **底层机制风险**：`-build` 代码助手模型在底层需要通过 `CreateApplet` / `SaveApplet` 在账号的 Google Drive 中频繁创建名为 `Untitled` 的 AI Studio Applet 应用，并通过提示词强行覆盖 Applet 内置的文件修改工具以模拟外部 Function Calling。
> 2. **触发 Google 集中风控封禁**：近期 Google 针对 AI Studio Applet 加强了自动化安全审查。当在 Claude Code、Codex、Cline 等 Agent 工具中使用 `-build` 模型时，Agent 的系统提示词、终端命令或敏感代码会被作为 Applet 源码/快照上传，极易触发 Google 的恶意软件与滥用检测，导致 Google 账号被永久限制访问 AI Studio（跳转 `servicerestricted`，显示“您对该产品的使用权限已被暂停”）。
> 3. **安全使用建议**：日常请直接使用无 `-build` 后缀的 **Playground 通道模型**（如 `gemini-helium`、`gemini-4-hydrogen`、`gemini-3.8-flash` 等）。如确需在**测试账号**中使用 `-build` 通道，可在插件配置中显式开启 `enable_assistant_models: true`。

---
## 核心特性

Native 2.1.5 基于 [AIStudio2API v0.4.0](https://github.com/Mag1cFall/AIStudio2API/releases/tag/v0.4.0) 和 [原插件 v1.3.0](https://github.com/jianli9158/cpa-plugin-aistudio2api/releases/tag/v1.3.0)，同步了多账号引擎共享、会话续签、附件内存优化、Nano Banana 3 和语音转录。实际可用的模型和 API 取决于账号目录和 CPA 暴露的接口。插件内置的 Live WebSocket 和转录处理器不会自动为宿主新增路由。

- **进程内 SpiderMonkey BotGuard WAA 引擎**：直接将 Firefox 159 SpiderMonkey C++ 引擎静态链接进动态库（`.dylib` / `.so` / `.dll`），在 CLIProxyAPI 进程内毫秒级完成 Google BotGuard WAA 字节码解释与签名生成，无需安装 Python、Node.js、Playwright 或无头浏览器。
- **Playground + Build 通道完整支持**：
  - **Playground 通道**（`MakerSuiteService/GenerateContent`）可使用账号目录中的 `gemini-helium`、`gemini-4-hydrogen`、`gemini-3.8-flash` 等模型。思考等级以模型实际支持的档位为准。
  - **Build 代理通道**：支持 Build 代理通道与隐藏模型发现；高风控 `-build` 代码助手模型默认受保护禁用，需设置 `enable_assistant_models: true` 才会开放目录与路由。
- **四协议原生输入输出**：同时支持 `chat-completions`（OpenAI Chat）、`responses`（OpenAI Responses）、`anthropic`（Claude Messages）与 `gemini`（Google Gemini Native）请求/流式响应。
- **宿主原生管理**：在 EasyCLIProxyAPI / CLIProxyAPI 登录、编辑凭证、启停账号、查看额度及重置冷却。无需打开独立网页或向插件提供 CPA 管理密钥。
- **按宿主选定的账号执行**：CPA 负责账号优先级、权重、模型排除和跨账号重试。插件只在指定账号上执行，保留协议转换、上游冷却检测和同账号重试。
- **模型发现与路由**：按凭证提供模型目录。普通模型交给 CPA 路由；仅在有对应提供商时兼容 `aistudio/<模型>` 前缀。
---

## 架构概览

```mermaid
flowchart LR
    Client["Client (OpenAI / Responses / Claude / Gemini)"] --> CPA["CLIProxyAPI Host"]
    CPA -->|"C ABI v1 (pluginabi)"| Plugin["aistudio2api.{dylib,so,dll}"]
    subgraph Plugin["cpa-plugin-aistudio2api (In-Process)"]
        Router["CPA-selected credential"] --> Runtime["AIStudio2API Runtime Manager"]
        Runtime --> Pool["Session cache & cooldowns"]
        Runtime --> SM["In-Process SpiderMonkey VM (BotGuard WAA)"]
        UTLS["Firefox 159 uTLS / HTTP2 / HTTP3 Client"]
    end
    UTLS -->|"MakerSuite RPC (GenerateContent / CodeAssistantOffline)"| Google["Google AI Studio Upstream"]
```

---

## 安装方式

预编译安装包仅提供 **Windows 和 Linux** 版本，均支持 x64（`amd64`）和 ARM64（`arm64`）。

本分支由 [Akias86](https://github.com/Akias86) 维护，与 [原插件](https://github.com/jianli9158/cpa-plugin-aistudio2api) 共用插件 ID `aistudio2api` 和凭证格式。**不要同时加载两版。** 若已从官方商店安装原版，请先备份配置和凭证，再卸载原版并重启内核。CPA 不允许直接跨源更新，卸载会移除对应插件配置。

### 通过自建插件源安装

1. 打开 EasyCLIProxyAPI **插件 → 插件设置 → 附加商店来源**，另起一行粘贴下方地址并保存：
   ```text
   https://raw.githubusercontent.com/Akias86/cpa-plugin-aistudio2api/main/registry.json
   ```
2. 刷新**插件商店**，选择作者为 **Akias86** 的 **AIStudio2API Native**，点击安装。
3. 在**本地插件**启用插件，按提示重启内核，检查版本和凭证启用状态。

使用 CLIProxyAPI 时，也可将地址追加到下方配置中的 `plugins.store-sources`，再从管理中心安装。源文件只提供索引，安装包和更新来自本仓库的 [GitHub Releases](https://github.com/Akias86/cpa-plugin-aistudio2api/releases)。

### 手动安装

停止宿主并备份旧文件，将对应平台 ZIP 根目录的动态库放入 `plugins/<goos>/<goarch>/`。Windows x64 使用 `plugins/windows/amd64/aistudio2api.dll`。移走旧版动态库后重启宿主。

### 从源码构建
#### 环境要求
- Go 1.27+（需开启 `CGO_ENABLED=1`）
- C/C++ 编译器（macOS: Xcode Command Line Tools；Linux: GCC/Clang；Windows: MinGW-w64 / LLVM-MinGW）

#### 构建命令
```bash
git clone https://github.com/Akias86/cpa-plugin-aistudio2api.git
cd cpa-plugin-aistudio2api

# 自动下载 SpiderMonkey 预编译静态库并编译动态库到 dist/plugins/<goos>/<goarch>/
make build

# 运行完整单元测试与 dlopen C ABI 集成测试
make test
```

---

## 配置说明 (`config.yaml`)

在 CLIProxyAPI 的 `config.yaml` 中启用插件：

```yaml
plugins:
  enabled: true
  dir: "plugins"
  store-sources:
    - "https://raw.githubusercontent.com/Akias86/cpa-plugin-aistudio2api/main/registry.json"
  configs:
    aistudio2api:
      enabled: true
      waa_backend: "spidermonkey"
      data_dir: "~/.aistudio2api"
      proxy: ""
      warm_workers: 2
      max_active_workers: 5
      per_account_concurrency: 2
      fake_stream: false
```

| 配置项 | 类型 | 默认值 | 说明 |
| :--- | :---: | :---: | :--- |
| `waa_backend` | `enum` | `"spidermonkey"` | BotGuard WAA 运行时后端（固定为进程内 `"spidermonkey"` 引擎，无需外部浏览器） |
| `data_dir` | `string` | `"~/.aistudio2api"` | 会话、冷却和模型目录缓存；含敏感登录数据，请勿与宿主凭证目录混用 |
| `proxy` | `string` | `""` | 默认上游代理。单个凭证的 `proxy_url` 优先，清空后恢复默认代理 |
| `warm_workers` | `int` | `2` | 常驻预热的 WAA Worker 数量；设为 `0` 时不预热，收到请求后按需启动 |
| `max_active_workers` | `int` | `5` | 最大活跃 WAA Worker 数量 |
| `per_account_concurrency` | `int` | `2` | 单 Google 账号最大并发生成请求数 |
| `fake_stream` | `bool` | `false` | 伪流式开关：开启后向上游使用非流式完整收集响应后再向客户端流式下发事件 |
| `max_regenerations` | `int` | `3` | 单轮在无可见输出前发生异常结束（如 `MALFORMED_RESPONSE` / `MALFORMED_FUNCTION_CALL`）、流中断或流尾 5xx 时同轮重新生成的最大次数（`0` 表示禁用重试） |
| `search_model_aliases` | `bool` | `true` | 为支持 Google 搜索的对话模型添加 `-search` 别名，例如 `gemini-helium-search` |
| `discover_hidden_models` | `bool` | `false` | 是否从官网前端脚本探测并加入账户未公开的隐藏模型 |
| `upstream_channels` | `[]string` | `["playground"]` | 启用的上游通道（默认 `["playground"]`，如需开启 Build 代理通道可设为 `["playground", "build"]`） |
| `first_event_hedge` | `string` | `"auto"` | 首包超时并发备用请求策略（`auto` 按近期首包耗时自适应，或填写秒数如 `"6s"`，`off` 关闭） |
| `first_event_hedge_models` | `string` | `"gemini-4-argon"` | 启用首包并发备用请求的目标模型列表（逗号分隔，`*` 表示全部模型） |
| `enable_assistant_models` | `bool` | `false` | 是否开启高风控 `-build` 写代码助手通道（默认关闭以防账号被 Google 封禁，仅建议测试账号开启） |
| `build_chat_protocol` | `enum` | `"auto"` | 已启用的 `-build` 模型使用的协议：`auto` 自动选择、`agency` 多轮工具调用、`legacy` 旧版。不会开启模型或另行选择账号 |
| `allowed_mcp_hosts` | `string` | `""` | 管理员允许宿主连接的受信任 MCP 服务器主机/源白名单（逗号分隔，例如 `mcp.example.com,*.trusted.example.com`；默认留空禁用宿主侧 MCP 连接，并始终禁止非公网 IP 与非白名单重定向） |
| `allowed_webhook_hosts` | `string` | `""` | 管理员允许投递后台交互 Webhook 的受信任主机/源白名单（逗号分隔；默认留空禁用 Webhook 出站投递，并始终禁止非公网 IP 与重定向） |
| `first_event_timeout` | `string` | `"off"` | 单次尝试从取得账户起等待上游首个事件的超时时间（`off` 不限制，或填写正整数秒如 `"30"`；跨账号重试由宿主决定） |
| `reply_tool` | `bool` | `false` | For SillyTavern：经内部 `final` 工具交付正文，减轻长对话与角色扮演场景的流式截断 |
| `user_message_rewrite` | `enum` | `"off"` | For SillyTavern：发送前将用户消息改写为繁体（`"traditional"`）或火星文（`"martian"`），并要求模型默认以简体中文回复 |
| `thinking_guard` | `bool` | `false` | For SillyTavern：引导思考阶段保持简洁抽象不复述敏感词并将思考上限收敛到低档，减轻思考阶段触发过滤截断 |
| `hide_models` | `string` | `""` | 不在公开 API 中提供的目录模型 ID（逗号分隔；被隐藏模型不出现在 `/v1/models`，请求返回 404） |
| `generate_content_accounts` | `string` | `""` | 被 Google 迁移到任务接口（Interactions）的模型仍沿用旧 `GenerateContent` 发送方式的账户 ID（逗号分隔） |

---

## 登录和凭证管理

已在指纹浏览器登录的用户可以直接在 [EasyCLIProxyAPI 侧栏导入账号](#从指纹浏览器添加账号)，无需弹出浏览器或修改插件配置。需要全新登录时，使用以下 OAuth 入口。

1. 在 EasyCLIProxyAPI 的 **OAuth 登录** 中选择 **AIStudio2API → 开始登录**。在运行 CPA 的机器上自动弹出的独立 Chrome / Edge / Brave 窗口中完成登录。不需要再点「在浏览器中打开」。若旧版或其他客户端仍自动打开第二个窗口，将宿主的授权浏览器设为「不自动打开」。
2. 宿主轮询成功后保存凭证。也可运行 `cli-proxy-api --aistudio2api-login`，由 CPA 保存登录结果。`--aistudio2api-status` 只显示本地缓存数量，不代表宿主可用账号数。
3. 在 **凭证管理** 中修改代理、前缀、优先级、权重、备注、排除模型和启用状态。配额、冷却重置及日志使用宿主入口。宿主本身的管理鉴权仍然有效。

### 从指纹浏览器添加账号

1. 在指纹浏览器中确认自己的账号能打开 [AI Studio](https://aistudio.google.com/)，使用该环境的 Cookie 导出功能导出 Google Cookie。推荐使用 JSON 数组，也支持 Playwright StorageState、Netscape `cookies.txt` 或单行 `Cookie` 请求头。
2. 在 EasyCLIProxyAPI 侧栏打开 **插件 → AI Studio 账号导入**。粘贴导出的内容或选择文件（最大 2 MiB），点击 **识别账号**。
3. 核对邮箱，选择一个账号并点击 **确认添加**。页面显示「账号已导入」后，即可在 **凭证管理** 中查看，或点击 **继续添加**。重新导入同一邮箱会更新登录状态并保留原有凭证设置。

导入页使用 CPA 的管理鉴权和凭证保存流程。请从已连接的客户端进入，使用本机地址或 HTTPS。识别后请在页面倒计时结束前确认。取消、超时或重新开始会使上次选择失效。不提供插件侧栏的客户端可使用[凭证 JSON 导入](#无桌面环境导入)。

插件用配置的 `proxy`（留空时使用宿主代理）连接 Google 识别账号，不会读取指纹浏览器的代理或指纹。一次只添加选中的邮箱，保存的 Google Cookie 仍可能包含该环境的其他会话，建议每个环境只登录一个账号。请勿分享 Cookie 或导出文件。若 Google 要求重新验证，请先在原浏览器完成验证再导出。

### 新模型没有出现在列表中

CPA 加载凭证时，插件按该账号的套餐、模型访问条件、调用方法和已启用通道注册模型。免费账号看不到付费专属模型，Pro 账号看不到 Ultra 专属模型。仅接受付费 API Key 的模型不会注册。搜索别名和自定义别名跟随目标模型的权限。

登录、导入或启用账号后，插件最多等待该账号的目录同步 10 秒。超时后只使用该账号的缓存。首次同步尚未取得目录时，凭证的模型列表可能为空。

套餐变更或新模型上线后，点击**刷新额度**，再查看凭证的模型列表。CPA 会缓存注册结果，如果列表仍旧，请重启一次 CPA 核心让它重新注册凭证。多个账号的 `/v1/models` 是合并列表，其他账号有权使用的模型仍会出现。还可检查 `hide_models`、凭证排除规则、前缀和别名。

### 额度与登录状态

**刷新额度**会核对选中账号的签名 Cookie，通过 AI Studio 页面和 `GetLoggingContext` 检查登录，再读取 `GetAiStudioBenefitTier` 与 `ListModels` 更新套餐和 Playground 权限。此操作不调用模型。Build 专属模型仍使用最近同步的 Build 目录。套餐或目录响应不完整时，保留上一次完整缓存并提示刷新失败。登录有效但仍待验证的账号会显示可用模型为 0，插件继续拦截该账号的普通请求。

- **需要验证**时，用对应账号打开 [AI Studio 账号验证页](https://aistudio.google.com/verify-account)。如果已完成验证，直接点击**刷新凭证**，再点**刷新额度**。无需删除缓存或重复登录。
- 服务运行期间，只有 Google 曾要求验证的账号会在手动或定时刷新凭证时发送一条 `Hi` 给 `gemma-4-26b-a4b-it`，最多输出 1 个 token，可能消耗少量额度。复查成功后才解除限制。模型不可用时不改用其他模型。生成服务未启动时只检查登录。
- 插件首次加载已知失效或受限的凭证时会请求宿主立即复查。已启用凭证的默认刷新间隔是 30 分钟，实际时间由宿主调度。
- **刚导入就提示登录已失效**时，升级插件并重启 CPA 核心，再点击 **刷新额度**。插件会识别同一登录下更新的短期 Cookie。无需先删除账号或清空缓存。
- 若仍提示 **登录已失效**，请在原浏览器确认能打开 AI Studio，重新导出最新的 Google Cookie 并从侧栏导入同一邮箱，或使用宿主的 OAuth 入口重新登录。插件保留账号的启停设置。
- CLIProxyAPI 8.1.27 在凭证刷新失败后，可能把账号受限、网络或代理错误也显示为 `token expired`。请查看**刷新额度**返回的具体原因。超时或请求过于频繁时可稍后重试。
- 当前会话接口没有提供精确剩余额度。插件统计符合权限的基础模型数和其中未冷却的模型数，含专用接口模型，不重复计算别名。宿主还会应用凭证排除规则。模型实际调用仍可能受限。
- 冷却条显示本地调度限制和预计恢复时间。只有所有可用通道都在冷却，才会列出该模型。**重置冷却**只清除本地记录，无法恢复 Google 额度或修复失效的登录。

### 无桌面环境导入

通过宿主的凭证导入功能上传每个账号一个 JSON 文件，例如 `aistudio2api-user@example.com.json`。将下面的邮箱和空对象替换为自己的邮箱和有效的 StorageState 对象（不是路径或转义字符串）：

```json
{"type":"aistudio2api","account_id":"user@example.com","storage_state":{}}
```

也可以用 `cookie_header` 字符串或 `cookies` 数组替代 `storage_state`。只导入自己的会话，不要提交或分享凭证文件。

### 从旧版迁移

- 已有 CPA 凭证可继续使用，兼容旧的 `proxy` 字段。旧版退出时可能写入 `disabled: true`；新版不会猜测用户意图，请在宿主中检查并按需重新启用。
- 仅存在于插件缓存中的账号不会再自动生成凭证，需重新登录或导入。删除宿主凭证不会清除本地会话缓存；如需彻底清理，请停服、备份并移除对应账号的缓存目录。
- 不再提供插件 WebUI 或私有管理路由。`sync_auth_files`、`pin_executor_account`、`route_unprefixed_models`、`routing_strategy`、`account_order`、`model_accounts`、`max_account_switches`、`account_switch_interval`、`max_quota_switches` 不再生效。**升级前请把账号与模型限制迁移到 CPA 的凭证排除规则和路由配置。**
- 优先使用 CPA 的 `oauth.model-alias` 和 `oauth.excluded-models`（提供商名为 `aistudio2api`）。旧的插件级 `model_aliases` / `model_mapping` 仍可从 YAML 读取。

---

## 调用示例

```bash
# 调用 Playground 通道模型 (gemini-3.8-flash)
curl http://127.0.0.1:8317/v1/chat/completions \
  -H "Authorization: Bearer YOUR_CPA_API_KEY" \
  -H "Content-Type: application/json" \
  -d '{
    "model": "gemini-3.8-flash",
    "messages": [{"role": "user", "content": "Hello!"}],
    "stream": true
  }'

# 调用高思考等级模型 (Gemini Helium, xhigh)
curl http://127.0.0.1:8317/v1/chat/completions \
  -H "Authorization: Bearer YOUR_CPA_API_KEY" \
  -H "Content-Type: application/json" \
  -d '{
    "model": "gemini-helium",
    "reasoning_effort": "xhigh",
    "messages": [{"role": "user", "content": "Hello!"}],
    "stream": true
  }'
```

---

## 开源协议 (License)

本项目基于 **[MIT License](./LICENSE)** 开源：
- 原项目版权归属于 **[Mag1cFall/AIStudio2API](https://github.com/Mag1cFall/AIStudio2API)** (`Copyright (c) 2026 Mag1cFall`)。
- 原版 CLIProxyAPI 插件移植：`Copyright (c) 2026 jianli9158`。
- AIStudio2API Native 分支：`Copyright (c) 2026 Akias86`。
