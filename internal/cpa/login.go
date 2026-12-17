package cpa

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"

	"github.com/Mag1cFall/AIStudio2API/internal/aistudio"
	"github.com/Mag1cFall/AIStudio2API/internal/api"
	"github.com/Mag1cFall/AIStudio2API/internal/pluginapi"
	"github.com/google/uuid"
)

const loginResourcePath = "/v0/resource/plugins/" + PluginID + "/login"
const loginInstructions = "请在插件自动启动的独立浏览器窗口中完成登录，然后返回宿主。"

// EasyCLIProxyAPI skips its own browser launch for plugin resource URLs.
func loginResourceURL(base string) string {
	u, err := url.Parse(strings.TrimSpace(base))
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" {
		return "http://127.0.0.1:8317" + loginResourcePath
	}
	return u.Scheme + "://" + u.Host + loginResourcePath
}

func handleLoginResource(raw []byte) (any, error) {
	var req pluginapi.ManagementRequest
	if err := json.Unmarshal(raw, &req); err != nil {
		return nil, err
	}
	if req.Method != http.MethodGet || req.Path != loginResourcePath {
		return pluginapi.ManagementResponse{StatusCode: http.StatusNotFound}, nil
	}
	return pluginapi.ManagementResponse{
		StatusCode: http.StatusOK,
		Headers:    http.Header{"Content-Type": {"text/plain; charset=utf-8"}},
		Body:       []byte(loginInstructions),
	}, nil
}

type loginSession struct {
	state   string
	expires time.Time
	result  chan loginResult
}

type loginResult struct {
	auth pluginapi.AuthData
	err  error
}

// Return the credential to CPA; never save a second copy to the host auth directory.
func (p *Plugin) login(ctx context.Context, host pluginapi.HostConfigSummary) (pluginapi.AuthData, error) {
	rt, err := p.Runtime()
	if err != nil {
		return pluginapi.AuthData{}, err
	}
	proxy := strings.TrimSpace(p.Config().Proxy)
	if proxy == "" {
		proxy = strings.TrimSpace(host.ProxyURL)
	}
	acc, err := rt.Admin.CreateAccount(ctx, api.AccountCreateInput{Proxy: proxy}, nil)
	if err != nil {
		return pluginapi.AuthData{}, err
	}
	_, state, _, found := rt.Pool().CredentialSnapshot(acc.ID)
	if !found || len(state.Cookies) == 0 {
		return pluginapi.AuthData{}, fmt.Errorf("login returned no AI Studio session")
	}

	p.credentialMu.Lock()
	delete(p.hostSessions, strings.ToLower(acc.ID))
	p.credentialMu.Unlock()
	return loginAuthData(host.AuthDir, acc, state)
}

// CLI logins replace the whole record, so carry over the matching account's host edits.
func loginAuthData(dir string, acc api.AdminAccount, state aistudio.StorageState) (pluginapi.AuthData, error) {
	name := authFileName(acc.ID)
	c := credential{id: acc.ID, fields: make(map[string]any)}
	if dir != "" {
		f, err := os.OpenInRoot(dir, name)
		if err == nil {
			defer f.Close()
			raw, err := io.ReadAll(f)
			if err != nil {
				return pluginapi.AuthData{}, err
			}
			c, err = credentialFields(raw, nil, nil)
			if err != nil {
				return pluginapi.AuthData{}, err
			}
			if !isAIStudioProvider(c.text("type")) || !strings.EqualFold(c.id, acc.ID) {
				return pluginapi.AuthData{}, fmt.Errorf("existing credential %q belongs to another account", name)
			}
		} else if !errors.Is(err, os.ErrNotExist) {
			return pluginapi.AuthData{}, err
		}
	}
	c.state = &state
	c.fields["tier"] = acc.BenefitTier
	c.fields["auth_user"] = 0
	delete(c.fields, "state")
	return c.authData(name, nil)
}

func (p *Plugin) handleAuthLoginStart(raw []byte) (any, error) {
	var req pluginapi.AuthLoginStartRequest
	if err := json.Unmarshal(raw, &req); err != nil {
		return nil, err
	}
	if chrome, _ := aistudio.FindLocalChromeBinary(); os.Getenv("AISTUDIO2API_NO_AUTO_BROWSER") != "" || chrome == "" {
		return nil, fmt.Errorf("本机浏览器登录不可用，请在宿主凭证管理中导入 AIStudio2API 凭证 JSON")
	}
	p.loginStateMu.Lock()
	defer p.loginStateMu.Unlock()
	if p.loginSession != nil && time.Now().Before(p.loginSession.expires) {
		return nil, fmt.Errorf("AI Studio 登录进行中，请先完成当前登录")
	}
	s := &loginSession{state: uuid.NewString(), expires: time.Now().Add(10 * time.Minute), result: make(chan loginResult, 1)}
	p.loginSession = s
	ctx, cancel := context.WithDeadline(p.pluginCtx(), s.expires)
	go func() {
		defer cancel()
		defer func() {
			if recover() != nil {
				s.result <- loginResult{err: fmt.Errorf("AI Studio browser login failed")}
			}
		}()
		auth, err := p.login(ctx, req.Host)
		s.result <- loginResult{auth: auth, err: err}
	}()
	return pluginapi.AuthLoginStartResponse{
		Provider: ProviderID, URL: loginResourceURL(req.BaseURL), State: s.state, ExpiresAt: s.expires,
		Metadata: map[string]any{"instructions": loginInstructions},
	}, nil
}

func (p *Plugin) handleAuthLoginPoll(raw []byte) (any, error) {
	var req pluginapi.AuthLoginPollRequest
	if err := json.Unmarshal(raw, &req); err != nil {
		return nil, err
	}
	p.loginStateMu.Lock()
	defer p.loginStateMu.Unlock()
	s := p.loginSession
	if s != nil && time.Now().After(s.expires) {
		p.loginSession = nil
		s = nil
	}
	if s == nil || s.state != req.State {
		return pluginapi.AuthLoginPollResponse{Status: pluginapi.AuthLoginStatusError, Message: "登录会话无效或已过期，请重新登录"}, nil
	}
	select {
	case result := <-s.result:
		p.loginSession = nil
		if result.err != nil {
			return pluginapi.AuthLoginPollResponse{Status: pluginapi.AuthLoginStatusError, Message: result.err.Error()}, nil
		}
		return pluginapi.AuthLoginPollResponse{Status: pluginapi.AuthLoginStatusSuccess, Auth: result.auth}, nil
	default:
		return pluginapi.AuthLoginPollResponse{Status: pluginapi.AuthLoginStatusPending, Message: "等待在本机独立浏览器窗口中登录 AI Studio"}, nil
	}
}

func (p *Plugin) handleCLIRegister() (any, error) {
	return pluginapi.CommandLineRegistrationResponse{Flags: []pluginapi.CommandLineFlag{
		{Name: "aistudio2api-login", Type: "bool", DefaultValue: "false", Usage: "Sign in to Google AI Studio using a local browser"},
		{Name: "aistudio2api-status", Type: "bool", DefaultValue: "false", Usage: "Print the local AI Studio runtime cache status"},
	}}, nil
}

func (p *Plugin) handleCLIRun(raw []byte) (any, error) {
	var req pluginapi.CommandLineExecutionRequest
	if err := json.Unmarshal(raw, &req); err != nil {
		return nil, err
	}
	triggered := func(key string) bool {
		flag := req.TriggeredFlags[key]
		return flag.Set && strings.EqualFold(flag.Value, "true")
	}
	if triggered("aistudio2api-login") {
		auth, err := p.login(p.pluginCtx(), req.Host)
		if err != nil {
			return pluginapi.CommandLineExecutionResponse{ExitCode: 1, Stderr: []byte(err.Error() + "\n")}, nil
		}
		return pluginapi.CommandLineExecutionResponse{Auths: []pluginapi.AuthData{auth}}, nil
	}
	if triggered("aistudio2api-status") {
		rt, err := p.Runtime()
		if err != nil {
			return nil, err
		}
		msg := fmt.Sprintf("AI Studio: %d cached sessions; manage active credentials in CPA.\n", len(rt.Pool().Status()))
		return pluginapi.CommandLineExecutionResponse{Stdout: []byte(msg)}, nil
	}
	return pluginapi.CommandLineExecutionResponse{}, nil
}
