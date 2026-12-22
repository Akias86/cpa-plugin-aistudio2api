package cpa

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"strings"
	"time"

	"github.com/Mag1cFall/AIStudio2API/internal/aistudio"
	"github.com/Mag1cFall/AIStudio2API/internal/api"
	"github.com/Mag1cFall/AIStudio2API/internal/chromeauth"
	"github.com/Mag1cFall/AIStudio2API/internal/pluginapi"
	"github.com/google/uuid"
)

const loginResourcePath = "/v0/resource/plugins/" + PluginID + "/login"
const loginInstructions = "请在插件自动启动的独立浏览器窗口中完成登录，然后返回宿主。"

// EasyCLIProxyAPI skips its own browser launch for plugin resource URLs.
func loginResourceURL(base, path string) string {
	u, err := url.Parse(strings.TrimSpace(base))
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" {
		return "http://127.0.0.1:8317" + path
	}
	return u.Scheme + "://" + u.Host + path
}

type loginSession struct {
	state        string
	expires      time.Time
	result       chan loginResult
	instructions string
	importer     *cookieImport // Non-nil until the sidebar selection is confirmed.
	confirmedID  string        // Allow a lost confirmation response to be retried before the poll.
	expiryTimer  *time.Timer
}

type loginResult struct {
	auth pluginapi.AuthData
	err  error
}

// Called with loginStateMu held. Drop even a completed credential if CPA stops polling.
func (p *Plugin) setLoginLocked(s *loginSession) {
	if old := p.loginSession; old != nil {
		if old.importer != nil {
			old.importer.cancel()
			old.importer = nil
		}
		if old.expiryTimer != nil {
			old.expiryTimer.Stop()
		}
	}
	p.loginSession = s
	if s != nil {
		s.expiryTimer = time.AfterFunc(time.Until(s.expires), func() {
			p.loginStateMu.Lock()
			defer p.loginStateMu.Unlock()
			if p.loginSession == s {
				p.setLoginLocked(nil)
			}
		})
	}
}

// Return the credential to CPA; never save a second copy to the host auth directory.
func (p *Plugin) login(ctx context.Context, host pluginapi.HostConfigSummary) (pluginapi.AuthData, error) {
	rt, err := p.Runtime()
	if err != nil {
		return pluginapi.AuthData{}, err
	}
	acc, err := rt.Admin.CreateAccount(ctx, api.AccountCreateInput{Proxy: p.loginProxy(host)}, nil)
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
	return loginAuthData(host.AuthDir, chromeauth.CookieAccount{Email: acc.ID, BenefitTier: acc.BenefitTier}, state)
}

func (p *Plugin) loginProxy(host pluginapi.HostConfigSummary) string {
	if proxy := strings.TrimSpace(p.Config().Proxy); proxy != "" {
		return proxy
	}
	return strings.TrimSpace(host.ProxyURL)
}

// Logins can replace the whole record, so carry over the matching account's host edits.
func loginAuthData(dir string, acc chromeauth.CookieAccount, state aistudio.StorageState) (pluginapi.AuthData, error) {
	name := authFileName(acc.Email)
	c := credential{id: acc.Email, fields: make(map[string]any)}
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
			if !isAIStudioProvider(c.text("type")) || !strings.EqualFold(c.id, acc.Email) {
				return pluginapi.AuthData{}, fmt.Errorf("existing credential %q belongs to another account", name)
			}
		} else if !errors.Is(err, os.ErrNotExist) {
			return pluginapi.AuthData{}, err
		}
	}
	c.state = &state
	if acc.BenefitTier != "" {
		c.fields["tier"] = acc.BenefitTier
	}
	c.fields["auth_user"] = acc.AuthUser
	delete(c.fields, "state")
	_, hadState := c.fields["storage_state"]
	_, hadCookies := c.fields["cookies"]
	_, hadHeader := c.fields["cookie_header"]
	auth, err := c.authData(name, nil)
	if err != nil {
		return pluginapi.AuthData{}, err
	}
	// CPA merges missing metadata from the previous file *over* StorageJSON
	// when saving a login. Override only keys already in that file, and only
	// for the handoff to CPA. Parse and refresh keep sessions out of metadata.
	if hadState {
		auth.Metadata["storage_state"] = c.state
	}
	if hadCookies {
		auth.Metadata["cookies"] = nil
	}
	if hadHeader {
		auth.Metadata["cookie_header"] = nil
	}
	return auth, nil
}

func (p *Plugin) handleAuthLoginStart(raw []byte) (any, error) {
	var req pluginapi.AuthLoginStartRequest
	if err := json.Unmarshal(raw, &req); err != nil {
		return nil, err
	}
	p.loginStateMu.Lock()
	defer p.loginStateMu.Unlock()
	if p.shuttingDown.Load() {
		return nil, fmt.Errorf("plugin is shutting down")
	}
	// A closed sidebar may leave an unconfirmed import. Never replace a result awaiting CPA.
	if active := p.loginSession; active != nil && active.importer == nil && time.Now().Before(active.expires) {
		return nil, fmt.Errorf("AI Studio 登录进行中，请先完成当前登录")
	}
	s := &loginSession{
		state: uuid.NewString(), expires: time.Now().Add(10 * time.Minute),
		result: make(chan loginResult, 1), instructions: loginInstructions,
	}
	if req.Metadata["aistudio2api_import"] == "cookie" {
		ctx, cancel := context.WithCancel(p.pluginCtx())
		s.importer = &cookieImport{ctx: ctx, cancel: cancel, authDir: req.Host.AuthDir, proxy: p.loginProxy(req.Host)}
		s.instructions = "请在「AI Studio 账号导入」中核对邮箱并确认添加。"
		p.setLoginLocked(s)
		return pluginapi.AuthLoginStartResponse{
			Provider: ProviderID, URL: loginResourceURL(req.BaseURL, importResourcePath), State: s.state, ExpiresAt: s.expires,
			Metadata: map[string]any{"instructions": s.instructions},
		}, nil
	}
	if chrome, _ := aistudio.FindLocalChromeBinary(); os.Getenv("AISTUDIO2API_NO_AUTO_BROWSER") != "" || chrome == "" {
		return nil, fmt.Errorf("本机浏览器登录不可用，请使用插件侧栏的「AI Studio 账号导入」，或在宿主凭证管理中导入 AIStudio2API 凭证 JSON")
	}
	p.setLoginLocked(s)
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
		Provider: ProviderID, URL: loginResourceURL(req.BaseURL, loginResourcePath), State: s.state, ExpiresAt: s.expires,
		Metadata: map[string]any{"instructions": s.instructions},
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
	if s != nil && !time.Now().Before(s.expires) {
		p.setLoginLocked(nil)
		s = nil
	}
	if s == nil || s.state != req.State {
		return pluginapi.AuthLoginPollResponse{Status: pluginapi.AuthLoginStatusError, Message: "登录会话无效或已过期，请重新登录"}, nil
	}
	select {
	case result := <-s.result:
		p.setLoginLocked(nil)
		if result.err != nil {
			return pluginapi.AuthLoginPollResponse{Status: pluginapi.AuthLoginStatusError, Message: result.err.Error()}, nil
		}
		return pluginapi.AuthLoginPollResponse{Status: pluginapi.AuthLoginStatusSuccess, Auth: result.auth}, nil
	default:
		return pluginapi.AuthLoginPollResponse{Status: pluginapi.AuthLoginStatusPending, Message: s.instructions}, nil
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
