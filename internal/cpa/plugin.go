package cpa

import (
	"context"
	"encoding/json"
	"fmt"
	"github.com/Mag1cFall/AIStudio2API/internal/api"
	"github.com/Mag1cFall/AIStudio2API/internal/app"
	"github.com/Mag1cFall/AIStudio2API/internal/config"
	"github.com/Mag1cFall/AIStudio2API/internal/pluginabi"
	"github.com/Mag1cFall/AIStudio2API/internal/pluginapi"
	"github.com/Mag1cFall/AIStudio2API/internal/waa/mozjs"
	"strings"
	"sync"
	"sync/atomic"
)

type HostCallFunc func(method string, payload []byte) ([]byte, error)

type Plugin struct {
	mu             sync.RWMutex
	ctx            context.Context
	cancel         context.CancelFunc
	pluginCfg      PluginConfig
	appCfg         config.Config
	modelMappings  []config.ModelAlias
	runtime        *app.PluginRuntime
	hostCall       HostCallFunc
	loginStateMu   sync.Mutex
	loginSession   *loginSession
	credentialMu   sync.Mutex
	hostSessions   map[string]hostSession
	hostAliases    map[string][]pluginapi.ModelAlias
	serviceStopped atomic.Bool
	shuttingDown   atomic.Bool
}

func NewPlugin(hostCall HostCallFunc) *Plugin {
	ctx, cancel := context.WithCancel(context.Background())
	return &Plugin{
		ctx:          ctx,
		cancel:       cancel,
		hostCall:     hostCall,
		hostSessions: make(map[string]hostSession),
	}
}

func (p *Plugin) SetHostCall(fn HostCallFunc) {
	p.mu.Lock()
	p.hostCall = fn
	p.mu.Unlock()
}

func (p *Plugin) Runtime() (*app.PluginRuntime, error) {
	if p.shuttingDown.Load() {
		return nil, fmt.Errorf("plugin is shutting down")
	}
	p.mu.RLock()
	rt := p.runtime
	p.mu.RUnlock()
	if rt != nil {
		return rt, nil
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.shuttingDown.Load() {
		return nil, fmt.Errorf("plugin is shutting down")
	}
	if p.runtime != nil {
		return p.runtime, nil
	}
	pcfg, cfg, err := ParsePluginConfig(nil)
	if err != nil {
		return nil, err
	}
	p.pluginCfg = pcfg
	p.appCfg = cfg
	p.modelMappings, _ = config.ParseModelMapping(cfg.ModelMapping)
	rt, err = app.NewPluginRuntime(p.ctx, cfg)
	if err != nil {
		return nil, err
	}
	rt.SetLogHook(p.forwardRuntimeLogToHost)
	p.runtime = rt
	return rt, nil
}

func (p *Plugin) Config() PluginConfig {
	p.mu.RLock()
	defer p.mu.RUnlock()
	return p.pluginCfg
}

func (p *Plugin) pluginCtx() context.Context {
	p.mu.RLock()
	ctx := p.ctx
	p.mu.RUnlock()
	return ctx
}

func (p *Plugin) startRuntimeAsync(rt *app.PluginRuntime) {
	if rt == nil {
		return
	}
	ctx := p.pluginCtx()
	go func() { _ = rt.EnsureRunning(ctx) }()
}

func (p *Plugin) cachedModelMappings() []config.ModelAlias {
	p.mu.RLock()
	defer p.mu.RUnlock()
	return p.modelMappings
}

type rpcLifecycleRequest struct {
	ConfigYAML    []byte `json:"config_yaml"`
	SchemaVersion uint32 `json:"schema_version"`
}

type rpcRegistration struct {
	SchemaVersion uint32             `json:"schema_version"`
	Metadata      pluginapi.Metadata `json:"metadata"`
	Capabilities  rpcCapabilities    `json:"capabilities"`
}

type rpcCapabilities struct {
	ModelProvider          bool                         `json:"model_provider"`
	AuthProvider           bool                         `json:"auth_provider"`
	Scheduler              bool                         `json:"scheduler"`
	ModelRouter            bool                         `json:"model_router"`
	Executor               bool                         `json:"executor"`
	ExecutorModelScope     pluginapi.ExecutorModelScope `json:"executor_model_scope"`
	ExecutorInputFormats   []string                     `json:"executor_input_formats,omitempty"`
	ExecutorOutputFormats  []string                     `json:"executor_output_formats,omitempty"`
	RequestLifecyclePlugin bool                         `json:"request_lifecycle_plugin"`
	CommandLinePlugin      bool                         `json:"command_line_plugin"`
	ManagementAPI          bool                         `json:"management_api"`
	QuotaProvider          bool                         `json:"quota_provider"`
}

func (p *Plugin) HandleMethod(method string, raw []byte) (any, error) {
	switch method {
	case pluginabi.MethodPluginRegister, pluginabi.MethodPluginReconfigure, "plugin.reload":
		return p.handleRegister(raw)
	case pluginabi.MethodPluginQuiesce:
		return p.handleQuiesce()
	case pluginabi.MethodPluginShutdown:
		return p.handleShutdown()

	// Auth Provider
	case pluginabi.MethodAuthIdentifier:
		return p.handleAuthIdentifier()
	case pluginabi.MethodAuthParse:
		return p.handleAuthParse(raw)
	case pluginabi.MethodAuthLoginStart:
		return p.handleAuthLoginStart(raw)
	case pluginabi.MethodAuthLoginPoll:
		return p.handleAuthLoginPoll(raw)
	case pluginabi.MethodAuthRefresh:
		return p.handleAuthRefresh(raw)

	// Model Provider & Router
	case pluginabi.MethodModelStatic:
		return p.handleModelStatic(raw)
	case pluginabi.MethodModelForAuth:
		return p.handleModelForAuth(raw)
	case pluginabi.MethodModelRoute:
		return p.handleModelRoute(raw)

	// Executor
	case pluginabi.MethodExecutorIdentifier:
		return p.handleExecutorIdentifier()
	case pluginabi.MethodExecutorExecute:
		return p.handleExecutorExecute(raw)
	case pluginabi.MethodExecutorExecuteStream:
		return p.handleExecutorExecuteStream(raw)
	case pluginabi.MethodExecutorCountTokens:
		return p.handleExecutorCountTokens(raw)
	case pluginabi.MethodExecutorHTTPRequest:
		return p.handleExecutorHTTPRequest(raw)

	// Quota
	case pluginabi.MethodQuotaIdentifier:
		return p.handleQuotaIdentifier()
	case pluginabi.MethodQuotaDescribe:
		return p.handleQuotaDescribe()
	case pluginabi.MethodQuotaFetch:
		return p.handleQuotaFetch(raw)
	case pluginabi.MethodQuotaReset:
		return p.handleQuotaReset(raw)

	case pluginabi.MethodManagementRegister:
		return pluginapi.ManagementRegistrationResponse{
			Resources: []pluginapi.ResourceRoute{{Path: loginResourcePath}},
		}, nil
	case pluginabi.MethodManagementHandle:
		return handleLoginResource(raw)

	// CLI
	case pluginabi.MethodCommandLineRegister:
		return p.handleCLIRegister()
	case pluginabi.MethodCommandLineExecute:
		return p.handleCLIRun(raw)
	default:
		return nil, pluginabi.NewError("unsupported_method", fmt.Sprintf("unsupported plugin method %s", method), 501)
	}
}

func (p *Plugin) handleRegister(raw []byte) (any, error) {
	var req rpcLifecycleRequest
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, &req); err != nil {
			return nil, err
		}
	}
	if err := p.applyConfig(req.ConfigYAML); err != nil {
		return nil, err
	}
	return p.registrationPayload(), nil
}

func (p *Plugin) registrationPayload() rpcRegistration {
	return rpcRegistration{
		SchemaVersion: pluginabi.SchemaVersion,
		Metadata: pluginapi.Metadata{
			Name:             PluginID,
			Version:          PluginVersion,
			Author:           "Akias86",
			GitHubRepository: "https://github.com/Akias86/cpa-plugin-aistudio2api",
			Logo:             "https://www.gstatic.com/lamda/images/gemini_sparkle_v002_d4735304ff6292a690345.svg",
			ConfigFields: []pluginapi.ConfigField{
				{
					Name:        "waa_backend",
					Type:        pluginapi.ConfigFieldTypeEnum,
					Default:     "spidermonkey",
					EnumValues:  []string{"spidermonkey"},
					Description: "BotGuard WAA 证明运行引擎（进程内 SpiderMonkey VM）",
				},
				{
					Name:        "data_dir",
					Type:        pluginapi.ConfigFieldTypeString,
					Default:     "~/.aistudio2api",
					Description: "存放 AI Studio 会话缓存、WAA 解释器缓存与模型目录的数据目录",
				},
				{
					Name:        "proxy",
					Type:        pluginapi.ConfigFieldTypeString,
					Default:     "",
					Description: "默认 HTTP/SOCKS5 代理；单个账号的代理请在宿主凭证管理中设置",
				},
				{
					Name:        "warm_workers",
					Type:        pluginapi.ConfigFieldTypeInteger,
					Default:     2,
					Description: "常驻就绪的 WAA 预热工作线程数（0 表示不预热，按需启动）",
				},
				{
					Name:        "max_active_workers",
					Type:        pluginapi.ConfigFieldTypeInteger,
					Default:     5,
					Description: "最大并发活跃 WAA 工作线程数",
				},
				{
					Name:        "per_account_concurrency",
					Type:        pluginapi.ConfigFieldTypeInteger,
					Default:     2,
					Description: "每个 AI Studio 账户的最大并发生成请求数",
				},
				{
					Name:        "enable_assistant_models",
					Type:        pluginapi.ConfigFieldTypeBoolean,
					Default:     false,
					Description: "是否启用高风控的 -build 写代码助手模型（Google 对频繁代码/命令操作的 Applet 易触发封禁限制，默认禁用）",
				},
				{
					Name:        "build_chat_protocol",
					Type:        pluginapi.ConfigFieldTypeEnum,
					Default:     "auto",
					EnumValues:  []string{"auto", "agency", "legacy"},
					Description: "已启用的 -build 模型使用的上游协议（auto 自动选择 / agency 多轮工具调用 / legacy 旧版）",
				},
				{
					Name:        "max_regenerations",
					Type:        pluginapi.ConfigFieldTypeInteger,
					Default:     3,
					Description: "异常结束、流中断或流尾 5xx 时同轮重新生成的最大次数（0 表示禁用重试）",
				},
				{
					Name:        "fake_stream",
					Type:        pluginapi.ConfigFieldTypeBoolean,
					Default:     false,
					Description: "伪流式响应：在上游生成完整响应后，再以流式事件分块推送给客户端",
				},
				{
					Name:        "allowed_mcp_hosts",
					Type:        pluginapi.ConfigFieldTypeString,
					Default:     "",
					Description: "英文逗号分隔的受信任 MCP 服务器主机/源白名单（默认留空禁用宿主侧 MCP 连接，例如 mcp.example.com,*.trusted.example.com；始终禁止内网/回环/链路本地 IP）",
				},
				{
					Name:        "allowed_webhook_hosts",
					Type:        pluginapi.ConfigFieldTypeString,
					Default:     "",
					Description: "英文逗号分隔的受信任后台交互 Webhook 主机/源白名单（默认留空禁用 Webhook 出站投递；始终禁止重定向与非公网 IP）",
				},
				{
					Name:        "first_event_timeout",
					Type:        pluginapi.ConfigFieldTypeString,
					Default:     "off",
					Description: "单次尝试等待上游首个事件的超时时间（off 表示不限制，或填写正整数秒，如 30；由宿主决定是否换号重试）",
				},
				{
					Name:        "reply_tool",
					Type:        pluginapi.ConfigFieldTypeBoolean,
					Default:     false,
					Description: "For SillyTavern：启用内部 final 回复工具交付正文，减轻长对话/角色扮演流式截断",
				},
				{
					Name:        "user_message_rewrite",
					Type:        pluginapi.ConfigFieldTypeEnum,
					Default:     "off",
					EnumValues:  []string{"off", "traditional", "martian"},
					Description: "For SillyTavern：发送前改写用户消息文字（off 关闭 / traditional 简转繁 / martian 火星文），并要求模型默认以简体中文回复",
				},
				{
					Name:        "thinking_guard",
					Type:        pluginapi.ConfigFieldTypeBoolean,
					Default:     false,
					Description: "For SillyTavern：引导思考阶段保持简洁抽象不复述敏感词并将思考上限收敛到低档，减轻思考阶段触发过滤截断",
				},
				{
					Name:        "hide_models",
					Type:        pluginapi.ConfigFieldTypeString,
					Default:     "",
					Description: "不在公开 API 中提供的目录模型 ID（英文逗号分隔；被隐藏的模型不出现在 /v1/models，请求时返回 404）",
				},
				{
					Name:        "generate_content_accounts",
					Type:        pluginapi.ConfigFieldTypeString,
					Default:     "",
					Description: "被 Google 迁移到任务接口（Interactions）的模型仍沿用旧 GenerateContent 发送方式的账户 ID（英文逗号分隔）",
				},
			},
		},
		Capabilities: rpcCapabilities{
			ModelProvider:      true,
			AuthProvider:       true,
			Scheduler:          false,
			ModelRouter:        true,
			Executor:           true,
			ExecutorModelScope: pluginapi.ExecutorModelScopeOAuth,
			ExecutorInputFormats: []string{
				"chat-completions",
				"responses",
				"anthropic",
				"gemini",
			},
			ExecutorOutputFormats: []string{
				"chat-completions",
				"responses",
				"anthropic",
				"gemini",
			},
			RequestLifecyclePlugin: false,
			CommandLinePlugin:      true,
			ManagementAPI:          true, // Only the static login instructions; no management routes.
			QuotaProvider:          true,
		},
	}
}

func (p *Plugin) applyConfig(configYAML []byte) error {
	pcfg, cfg, err := ParsePluginConfig(configYAML)
	if err != nil {
		return err
	}
	p.shuttingDown.Store(false)
	p.mu.Lock()
	p.pluginCfg = pcfg
	p.appCfg = cfg
	p.modelMappings, _ = config.ParseModelMapping(cfg.ModelMapping)
	p.serviceStopped.Store(false)
	rt := p.runtime
	if rt == nil {
		var rtErr error
		rt, rtErr = app.NewPluginRuntime(p.ctx, cfg)
		if rtErr != nil {
			p.mu.Unlock()
			return rtErr
		}
		rt.SetLogHook(p.forwardRuntimeLogToHost)
		p.runtime = rt
	} else {
		rt.ApplyLiveConfig(cfg)
	}
	p.mu.Unlock()
	return nil
}

func (p *Plugin) handleQuiesce() (any, error) {
	p.serviceStopped.Store(true)
	p.mu.RLock()
	rt := p.runtime
	ctx := p.ctx
	p.mu.RUnlock()
	if rt != nil {
		_, _ = rt.Admin.StopService(ctx)
	}
	return struct{}{}, nil
}

func (p *Plugin) handleShutdown() (any, error) {
	p.shuttingDown.Store(true)
	p.serviceStopped.Store(true)
	p.mu.Lock()
	rt := p.runtime
	p.hostAliases = nil
	p.runtime = nil
	p.modelMappings = nil
	cancel := p.cancel
	p.ctx, p.cancel = context.WithCancel(context.Background())
	p.mu.Unlock()
	p.loginStateMu.Lock()
	p.loginSession = nil
	p.loginStateMu.Unlock()
	if cancel != nil {
		cancel()
	}
	if rt != nil {
		_ = rt.Close()
	}
	p.credentialMu.Lock()
	clear(p.hostSessions)
	p.credentialMu.Unlock()
	mozjs.ClearStencilCache()
	return struct{}{}, nil
}

func (p *Plugin) callHost(method string, req any) (json.RawMessage, error) {
	p.mu.RLock()
	fn := p.hostCall
	p.mu.RUnlock()
	if fn == nil {
		return nil, fmt.Errorf("host callback is unavailable")
	}
	payload, err := json.Marshal(req)
	if err != nil {
		return nil, err
	}
	raw, err := fn(method, payload)
	if err != nil {
		return nil, err
	}
	var env pluginabi.Envelope
	if err := json.Unmarshal(raw, &env); err != nil {
		return nil, fmt.Errorf("decode host envelope for %s: %w", method, err)
	}
	if !env.OK {
		if env.Error != nil {
			return nil, env.Error
		}
		return nil, fmt.Errorf("host callback %s failed", method)
	}
	return env.Result, nil
}

func (p *Plugin) logHost(callbackID, level, message string, fields map[string]string) {
	req := map[string]any{
		"host_callback_id": strings.TrimSpace(callbackID),
		"level":            level,
		"message":          message,
		"fields":           fields,
	}
	_, _ = p.callHost(pluginabi.MethodHostLog, req)
}

func (p *Plugin) forwardRuntimeLogToHost(entry api.AdminLog) {
	if p.shuttingDown.Load() {
		return
	}
	lvl := strings.ToUpper(strings.TrimSpace(entry.Level))
	if lvl != "WARN" && lvl != "ERROR" {
		return
	}
	p.mu.RLock()
	hasHost := p.hostCall != nil
	p.mu.RUnlock()
	if !hasHost {
		return
	}
	fields := make(map[string]string, len(entry.Fields)+5)
	if entry.Source != "" {
		fields["source"] = entry.Source
	}
	if entry.Event != "" {
		fields["event"] = entry.Event
	}
	if entry.Request != nil {
		if entry.Request.Model != "" {
			fields["model"] = entry.Request.Model
		}
		if entry.Request.Status > 0 {
			fields["status"] = fmt.Sprintf("%d", entry.Request.Status)
		}
		if entry.Request.Error != "" {
			fields["error"] = entry.Request.Error
		}
	}
	for _, f := range entry.Fields {
		if f.Key != "" {
			fields[f.Key] = f.Value
		}
	}
	p.logHost("", strings.ToLower(lvl), entry.Message, fields)
}
