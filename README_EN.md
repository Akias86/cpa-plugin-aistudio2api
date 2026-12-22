# AIStudio2API Native for CLIProxyAPI

<p align="center">
  <a href="./README.md">简体中文</a> | <strong>English</strong>
</p>

<p align="center">
  <a href="https://github.com/Mag1cFall/AIStudio2API"><img src="https://img.shields.io/badge/Upstream-Mag1cFall%2FAIStudio2API-blue?style=flat-square" alt="Upstream AIStudio2API" /></a>
  <a href="https://github.com/router-for-me/CLIProxyAPI"><img src="https://img.shields.io/badge/Host-CLIProxyAPI%20C%20ABI%20v1-emerald?style=flat-square" alt="CLIProxyAPI C ABI v1" /></a>
  <a href="./LICENSE"><img src="https://img.shields.io/badge/License-MIT-green?style=flat-square" alt="MIT License" /></a>
</p>

> **Upstream Attribution & Acknowledgements**  
> This repository is a native **[CLIProxyAPI](https://github.com/router-for-me/CLIProxyAPI)** dynamic-library plugin port (C ABI v1 / Schema v10) of **[Mag1cFall/AIStudio2API](https://github.com/Mag1cFall/AIStudio2API)**.  
> The core Google AI Studio protocol stack (MakerSuite `GenerateContent`, Build `CodeAssistantOffline`, Firefox/uTLS fingerprint spoofing, in-process SpiderMonkey BotGuard WAA VM, multi-account cooldown scheduling, and multi-protocol translation) originates from **[Mag1cFall/AIStudio2API](https://github.com/Mag1cFall/AIStudio2API)** under the [MIT License](./LICENSE).

> [!WARNING]
> **Security Notice: `-build` Code-Assistant Models Protected Off by Default (`v1.2.5`)**  
> Starting in `v1.2.4` / `v1.2.5` (synced with upstream [`Mag1cFall/AIStudio2API`](https://github.com/Mag1cFall/AIStudio2API) and [#11](https://github.com/jianli9158/cpa-plugin-aistudio2api/issues/11)), all `-build` code-assistant (Applet) models are **disabled by default (`enable_assistant_models: false`)**:
> 1. **How `-build` Applet Models Worked**: Under the hood, `-build` models invoked `CreateApplet` / `SaveApplet` to repeatedly create `"Untitled"` AI Studio Applets in the account's Google Drive and injected prompt overrides to hijack the Applet's internal file-editing tools for general function calling.
> 2. **Google AI Studio Applet Ban Wave**: Google recently tightened automated abuse and malware scanning on AI Studio Applets. When `-build` models were used with coding agents (such as Claude Code, Codex, or Cline), agent system prompts, shell commands, and code payloads uploaded into Applets frequently tripped Google's safety filters—resulting in permanent AI Studio account suspensions (`servicerestricted`).
> 3. **Recommended Usage**: Use standard **Playground channel models** without the `-build` suffix (e.g., `gemini-helium`, `gemini-4-hydrogen`, `gemini-3.8-flash`). If you specifically need `-build` models on disposable test accounts, explicitly set `enable_assistant_models: true` in plugin config.

---
## Key Features

Native 2.1.5 incorporates [AIStudio2API v0.4.0](https://github.com/Mag1cFall/AIStudio2API/releases/tag/v0.4.0) via the [original plugin v1.3.0](https://github.com/jianli9158/cpa-plugin-aistudio2api/releases/tag/v1.3.0), including shared engines, session renewal, reduced attachment memory usage, Nano Banana 3 and transcription support. Availability depends on each account's catalog and CPA's public routes. Internal Live WebSocket and transcription handlers do not automatically add endpoints to CPA.

- **In-Process SpiderMonkey BotGuard WAA Engine**: Statically links the Firefox 159 SpiderMonkey C++ engine directly into the plugin shared library (`.dylib` / `.so` / `.dll`), executing Google BotGuard WAA bytecode and generating fresh proofs in milliseconds inside the CLIProxyAPI process—no Python, Node.js, Playwright, or headless browser required.
- **Full Playground + Build Channel Support**:
  - **Playground channel** (`MakerSuiteService/GenerateContent`) supports models in the account catalog, including `gemini-helium`, `gemini-4-hydrogen` and `gemini-3.8-flash`. Available reasoning levels vary by model.
  - **Build Proxy Channel**: Supports the Build proxy channel and optional hidden-model discovery; high-risk `-build` code-assistant models are disabled by default unless `enable_assistant_models: true` is set.
- **Native 4-Protocol Input/Output**: Accepts and streams `chat-completions` (OpenAI Chat), `responses` (OpenAI Responses), `anthropic` (Claude Messages), and `gemini` (Google Gemini Native) formats.
- **Native management**: Sign in, edit credentials, toggle accounts, inspect quotas and reset cooldowns in EasyCLIProxyAPI / CLIProxyAPI. No separate dashboard or management key prompt.
- **Host selection**: CPA controls priority, weight, model exclusions and cross-account retries. The plugin executes only on the selected account and retains protocol translation, cooldown detection and same-account retries.
- **Discovery and routing**: CPA routes registered models. The legacy `aistudio/<model>` prefix is supported when the provider is available.
---

## Architecture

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

## Installation

Prebuilt packages are available only for **Windows and Linux**, both on x64 (`amd64`) and ARM64 (`arm64`).

Maintained by [Akias86](https://github.com/Akias86), this fork uses the [original plugin](https://github.com/jianli9158/cpa-plugin-aistudio2api)'s ID `aistudio2api` and credential format. **Do not load both builds.** If you installed the original from the official store, back up the configuration and credentials, uninstall the original and restart the core. CPA blocks cross-source updates and uninstallation removes the plugin configuration.

### Install from the custom registry

1. In EasyCLIProxyAPI, open **Plugins → Plugin settings → Additional store sources**, append this URL on its own line and save:
   ```text
   https://raw.githubusercontent.com/Akias86/cpa-plugin-aistudio2api/main/registry.json
   ```
2. Refresh the **Plugin store** and install **AIStudio2API Native** by **Akias86**.
3. Enable it in **Local plugins**, restart the core if prompted and check the version and credential status.

In CLIProxyAPI, append the same URL to `plugins.store-sources` as shown below, then install from the management center. The registry is only an index; packages and updates come from this repository's [GitHub Releases](https://github.com/Akias86/cpa-plugin-aistudio2api/releases).

### Manual installation

Stop the host and back up the existing files. Copy the library at the root of your platform ZIP into `plugins/<goos>/<goarch>/`, e.g. `plugins/windows/amd64/aistudio2api.dll` on Windows x64. Move old libraries out of that directory before restarting the host.

### Build from source
#### Prerequisites
- Go 1.27+ with `CGO_ENABLED=1`
- C/C++ compiler (macOS: Xcode Command Line Tools; Linux: GCC/Clang; Windows: MinGW-w64 / LLVM-MinGW)

#### Build Commands
```bash
git clone https://github.com/Akias86/cpa-plugin-aistudio2api.git
cd cpa-plugin-aistudio2api

# Automatically downloads SpiderMonkey static library and builds into dist/plugins/<goos>/<goarch>/
make build

# Run unit tests and dlopen C ABI integration tests
make test
```

---

## Configuration (`config.yaml`)

Enable the plugin in CLIProxyAPI's `config.yaml`:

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

| Field | Type | Default | Description |
| :--- | :---: | :---: | :--- |
| `waa_backend` | `enum` | `"spidermonkey"` | BotGuard WAA runtime engine (in-process `"spidermonkey"` VM, no external browser needed) |
| `data_dir` | `string` | `"~/.aistudio2api"` | Cache for sessions, cooldowns and models. Contains sensitive data; keep separate from the CPA auth directory |
| `proxy` | `string` | `""` | Default upstream proxy. Per-credential `proxy_url` takes precedence; clearing it restores the default |
| `warm_workers` | `int` | `2` | Number of pre-warmed WAA workers; set to `0` to start on demand |
| `max_active_workers` | `int` | `5` | Maximum concurrent active WAA workers |
| `per_account_concurrency` | `int` | `2` | Maximum concurrent generation requests per Google account |
| `fake_stream` | `bool` | `false` | Collect full response upstream via non-streaming RPC before streaming events to the client |
| `max_regenerations` | `int` | `3` | Maximum same-turn regenerations on abnormal finish (`MALFORMED_RESPONSE` / `MALFORMED_FUNCTION_CALL`), stream interruption, or trailing 5xx before any visible output (`0` disables retries) |
| `search_model_aliases` | `bool` | `true` | Add a `-search` alias for chat models that support Google Search, such as `gemini-helium-search` |
| `discover_hidden_models` | `bool` | `false` | Probe and include unreleased hidden models from the AI Studio frontend bundle |
| `upstream_channels` | `[]string` | `["playground"]` | Enabled upstream channels (defaults to `["playground"]`; set to `["playground", "build"]` to also enable Build proxy channel) |
| `first_event_hedge` | `string` | `"auto"` | First-event timeout backup request hedging policy (`auto` adapts to recent latency, or duration like `"6s"`, `off` to disable) |
| `first_event_hedge_models` | `string` | `"gemini-4-argon"` | Target models for first-event hedging (comma-separated, `*` for all models) |
| `enable_assistant_models` | `bool` | `false` | Enable high-risk `-build` code-assistant models (disabled by default to protect accounts; test accounts only) |
| `build_chat_protocol` | `enum` | `"auto"` | Protocol for enabled `-build` models: `auto`, `agency` (multi-turn tools) or `legacy`. Does not enable these models or select an account. |
| `allowed_mcp_hosts` | `string` | `""` | Administrator-controlled allowlist of trusted MCP server hosts/origins for host-side connections (comma-separated, e.g. `mcp.example.com,*.trusted.example.com`; empty disables host-side MCP connections by default; non-public IPs and unallowlisted redirects are always blocked) |
| `allowed_webhook_hosts` | `string` | `""` | Administrator-controlled allowlist of trusted hosts/origins for background interaction webhook delivery (comma-separated; empty disables webhook delivery by default; non-public IPs and redirects are always blocked) |
| `first_event_timeout` | `string` | `"off"` | Per-attempt timeout waiting for the first upstream event (`off` disables, or positive seconds like `"30"`; CPA decides whether to retry with another account) |
| `reply_tool` | `bool` | `false` | For SillyTavern: deliver replies via internal `final` tool call to mitigate streaming truncation in long/roleplay chats |
| `user_message_rewrite` | `enum` | `"off"` | For SillyTavern: rewrite outgoing user Chinese text to Traditional (`"traditional"`) or Martian (`"martian"`) while instructing the model to reply in Simplified Chinese |
| `thinking_guard` | `bool` | `false` | For SillyTavern: guide reasoning to stay brief/abstract without repeating sensitive terms and cap thinking effort at `low` |
| `hide_models` | `string` | `""` | Comma-separated catalog model IDs hidden from `/v1/models` and rejected with 404 |
| `generate_content_accounts` | `string` | `""` | Comma-separated account IDs that keep using `GenerateContent` for models migrated by Google to the Interactions task API |

---

## Login and credentials

If you already use AI Studio in a separate browser profile, [import that session from the EasyCLIProxyAPI sidebar](#import-an-existing-browser-session) without opening another browser or changing plugin settings. For a fresh login, use the OAuth flow below.

1. In EasyCLIProxyAPI, choose **OAuth Login → AIStudio2API → Start Login**. Complete sign-in in the isolated Chrome / Edge / Brave window opened automatically on the machine running CPA. Do not click **Open in browser** again. If an older version or another client opens a second window, select **Do Not Open Automatically** in the host’s OAuth browser settings.
2. CPA polls and saves the result. Alternatively run `cli-proxy-api --aistudio2api-login` to let CPA save a browser login. `--aistudio2api-status` reports the number of local cached sessions, not active CPA credentials.
3. Edit the proxy, prefix, priority, weight, note, excluded models and enabled state in **Credentials**. Use the host's quota, cooldown reset and log views. Host management authentication still applies.

### Import an existing browser session

1. Verify you can open [AI Studio](https://aistudio.google.com/) in your own signed-in profile. Export Google cookies from that profile. A JSON cookie array is recommended. Playwright StorageState, Netscape `cookies.txt` and a single-line `Cookie` request header also work.
2. Open **Plugins → AI Studio 账号导入** in the EasyCLIProxyAPI sidebar. Paste the export or select a file (up to 2 MiB), then click **识别账号** to identify available accounts.
3. Check the email, select one account and click **确认添加**. Once the page shows **账号已导入**, open **Credentials** to view the saved account or click **继续添加** to import another. Importing the same email updates its session and preserves its credential settings.

The page uses CPA management authentication and credential storage. Open it from a connected client over localhost or HTTPS. Confirm before the countdown ends. Canceling, timing out or starting over invalidates the previous selection. Clients without a plugin sidebar can use [credential JSON import](#headless-import).

Account discovery connects to Google through the plugin's `proxy` or the host proxy if unset. It does not copy the browser fingerprint or proxy settings. CPA adds only the selected email, but the saved Google cookies may include other sessions from that profile. Prefer one account per profile. Keep cookies and exported files private. If Google requests verification, complete it in the original browser and export again.

### When a new model is missing

When CPA loads a credential, the plugin registers models that match that account’s plan, access requirements, methods and enabled channels. Free accounts exclude paid models. Pro accounts exclude Ultra-only models. Models requiring a paid API key are excluded for every account. Search and custom aliases inherit the target model’s eligibility.

After sign-in, import or account activation, the plugin waits up to 10 seconds for that account’s catalog to sync. On timeout it uses only that account’s cache. The list may be empty until the first successful sync.

After a plan change or model launch, select **Refresh quota** and check the credential’s model list. CPA caches registrations. If the list is stale, restart the CPA core once to register the credentials again. The combined `/v1/models` list can include models available to other accounts. Also check `hide_models`, credential exclusions, prefixes and aliases.

### Quota and sign-in status

**Refresh quota** checks the selected account’s signing cookies and login through the AI Studio page and `GetLoggingContext`. It reads `GetAiStudioBenefitTier` and `ListModels` to update the plan and Playground permissions without calling a model. Build-only models use the latest synced Build catalog. An incomplete response keeps the last complete cache and displays a refresh warning. If login succeeds but verification is pending, the plugin reports zero available models and keeps ordinary requests blocked.

- If Google requires verification, open the [AI Studio verification page](https://aistudio.google.com/verify-account) with the affected account. Once verified, use **Refresh credentials**, then **Refresh quota**. You can keep the existing login and cache.
- While the service is running, manual and scheduled credential refreshes send a single `Hi` to `gemma-4-26b-a4b-it` only for accounts flagged for verification. The one-token output limit keeps usage small. Only a successful response clears the restriction. The plugin never substitutes another model. When the service is stopped, it only checks the login.
- On initial load, the plugin requests an immediate recheck for known expired or restricted accounts. Enabled credentials default to a 30-minute refresh interval. The host controls the actual schedule.
- If the session appears **expired immediately after import**, update the plugin, restart the CPA core and select **Refresh quota**. The plugin detects updated short-lived cookies for the same login. Keep the account and cache in place.
- If the session still appears **expired**, confirm that AI Studio opens in the original browser. Export fresh Google cookies and import the same email from the sidebar, or sign in again through the host's OAuth login. The plugin preserves the account's enabled setting.
- CLIProxyAPI 8.1.27 can display `token expired` after a credential refresh fails because of an account restriction, network issue or proxy error. Check **Refresh quota** for the specific reason. Retry later for timeouts or rate limits.
- The session interface provides no exact remaining balance. Counts cover eligible base models and the subset outside cooldown, including models that need special endpoints. Aliases add no extra entries. CPA may apply further exclusions. Individual requests can still hit limits.
- Cooldown bars show local scheduling restrictions and estimated recovery times. A model appears only when all supported channels are cooling down. **Reset cooldown** only clears local records. It cannot restore Google quota or renew an expired login.

### Headless import

Upload one JSON file per account through the host's credential importer, e.g. `aistudio2api-user@example.com.json`. Replace the example email and empty object with your email and a valid StorageState object, not a path or escaped string:

```json
{"type":"aistudio2api","account_id":"user@example.com","storage_state":{}}
```

A `cookie_header` string or `cookies` array can replace `storage_state`. Only import your own sessions. Never share or commit credential files.

### Migration

- Existing CPA credentials and the legacy `proxy` field remain supported. The previous plugin could set `disabled: true` on shutdown. Check in CPA and re-enable only intended credentials.
- Cache-only accounts are not exported automatically. Sign in again or import them. Removing a CPA credential does not erase cached sessions; stop the host, back up and remove the corresponding account cache directory for full cleanup.
- The plugin dashboard and private management routes are removed. The plugin ignores `sync_auth_files`, `pin_executor_account`, `route_unprefixed_models`, `routing_strategy`, `account_order`, `model_accounts`, `max_account_switches`, `account_switch_interval` and `max_quota_switches`. **Move model/account restrictions to CPA credential exclusions and routing before upgrading.**
- Prefer CPA's `oauth.model-alias` and `oauth.excluded-models` with provider `aistudio2api`. Legacy plugin `model_aliases` / `model_mapping` values are still read from YAML.

---

## API Request Examples

```bash
# Playground channel model (gemini-3.8-flash)
curl http://127.0.0.1:8317/v1/chat/completions \
  -H "Authorization: Bearer YOUR_CPA_API_KEY" \
  -H "Content-Type: application/json" \
  -d '{
    "model": "gemini-3.8-flash",
    "messages": [{"role": "user", "content": "Hello!"}],
    "stream": true
  }'

# Extra-high thinking level model (Gemini Helium, xhigh)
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

## License

Released under the **[MIT License](./LICENSE)**:
- Original project copyright: **[Mag1cFall/AIStudio2API](https://github.com/Mag1cFall/AIStudio2API)** (`Copyright (c) 2026 Mag1cFall`).
- Original CLIProxyAPI native plugin port: `Copyright (c) 2026 jianli9158`.
- AIStudio2API Native fork: `Copyright (c) 2026 Akias86`.
