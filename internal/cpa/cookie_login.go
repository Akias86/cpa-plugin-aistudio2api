package cpa

import (
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"net/http"
	"sync"
	"time"

	"github.com/Mag1cFall/AIStudio2API/internal/aistudio"
	"github.com/Mag1cFall/AIStudio2API/internal/chromeauth"
	"github.com/Mag1cFall/AIStudio2API/internal/pluginapi"
	"github.com/google/uuid"
)

//go:embed cookie_login.html
var cookieLoginHTML []byte

//go:embed cookie_login.js
var cookieLoginJS []byte

const (
	importResourcePath = "/v0/resource/plugins/" + PluginID + "/import"
	importAPI          = "/v0/management/" + PluginID + "/import/"
	importHeader       = "X-AIStudio-Import"
	maxCookieBytes     = 2 << 20
)

func managementRegistration() pluginapi.ManagementRegistrationResponse {
	// Resource GETs are public. Only CPA's authenticated management routes may
	// accept cookies, return detected emails or change a pending login.
	return pluginapi.ManagementRegistrationResponse{
		Resources: []pluginapi.ResourceRoute{
			{Path: loginResourcePath},
			{Path: importResourcePath, Menu: "AI Studio 账号导入", Description: "导入已登录浏览器的 Google Cookie"},
			{Path: importResourcePath + ".js"},
		},
		Routes: []pluginapi.ManagementRoute{
			{Method: http.MethodPost, Path: importAPI + "discover"},
			{Method: http.MethodPost, Path: importAPI + "confirm"},
			{Method: http.MethodPost, Path: importAPI + "cancel"},
		},
	}
}

func managementResponse(status int, mime string, body []byte) pluginapi.ManagementResponse {
	return pluginapi.ManagementResponse{
		StatusCode: status,
		Headers: http.Header{
			"Content-Type":            {mime + "; charset=utf-8"},
			"Cache-Control":           {"no-store"},
			"X-Content-Type-Options":  {"nosniff"},
			"Referrer-Policy":         {"same-origin"},
			"Content-Security-Policy": {"default-src 'none'; script-src 'self'; style-src 'unsafe-inline'; connect-src 'self'; frame-ancestors 'self'; base-uri 'none'; form-action 'none'"},
		},
		Body: body,
	}
}

func importError(status int, message string) pluginapi.ManagementResponse {
	body, _ := json.Marshal(map[string]string{"import_error": message})
	return managementResponse(status, "application/json", body)
}

func (p *Plugin) handleManagement(raw []byte) (any, error) {
	var req pluginapi.ManagementRequest
	if err := json.Unmarshal(raw, &req); err != nil {
		return nil, err
	}
	if req.Method == http.MethodGet {
		switch req.Path {
		case loginResourcePath:
			return managementResponse(http.StatusOK, "text/plain", []byte(loginInstructions)), nil
		case importResourcePath:
			return managementResponse(http.StatusOK, "text/html", cookieLoginHTML), nil
		case importResourcePath + ".js":
			return managementResponse(http.StatusOK, "text/javascript", cookieLoginJS), nil
		}
	}
	if req.Method == http.MethodPost {
		switch req.Path {
		case importAPI + "discover", importAPI + "confirm", importAPI + "cancel":
			return p.handleCookieImport(req, chromeauth.DiscoverCookieAccounts), nil
		}
	}
	return pluginapi.ManagementResponse{StatusCode: http.StatusNotFound}, nil
}

type cookieDiscovery func(context.Context, *aistudio.StorageState, string) ([]chromeauth.CookieAccount, error)

type cookieImport struct {
	ctx            context.Context
	cancel         context.CancelFunc
	authDir, proxy string

	// A slow Google request must not block cancellation, shutdown or host polling.
	mu      sync.Mutex
	state   aistudio.StorageState
	choices map[string]chromeauth.CookieAccount
}

func (p *Plugin) handleCookieImport(req pluginapi.ManagementRequest, discover cookieDiscovery) pluginapi.ManagementResponse {
	const expired = "导入已取消或过期，请重新识别账号。"
	p.loginStateMu.Lock()
	s := p.loginSession
	if s == nil || s.state != req.Headers.Get(importHeader) || !time.Now().Before(s.expires) {
		p.loginStateMu.Unlock()
		return importError(http.StatusGone, expired)
	}
	h := s.importer
	if h == nil {
		// The confirmation may have succeeded just before the connection
		// dropped. Only the same choice can be retried or withdrawn pre-poll.
		sameChoice := s.confirmedID != "" && string(req.Body) == s.confirmedID
		if sameChoice && req.Path == importAPI+"cancel" {
			p.setLoginLocked(nil)
		}
		p.loginStateMu.Unlock()
		if sameChoice && (req.Path == importAPI+"confirm" || req.Path == importAPI+"cancel") {
			return managementResponse(http.StatusNoContent, "text/plain", nil)
		}
		return importError(http.StatusGone, expired)
	}
	if req.Path == importAPI+"cancel" {
		p.setLoginLocked(nil)
		p.loginStateMu.Unlock()
		return managementResponse(http.StatusNoContent, "text/plain", nil)
	}
	p.loginStateMu.Unlock()

	if !h.mu.TryLock() {
		return importError(http.StatusConflict, "正在处理上一次请求，请稍后重试。")
	}
	defer h.mu.Unlock()
	if h.ctx.Err() != nil {
		return importError(http.StatusGone, expired)
	}
	if req.Path == importAPI+"discover" {
		resp := h.identify(req.Body, discover, s.expires)
		if h.ctx.Err() != nil || !time.Now().Before(s.expires) {
			return importError(http.StatusGone, expired)
		}
		return resp
	}

	acc, ok := h.choices[string(req.Body)]
	if !ok {
		return importError(http.StatusConflict, "账号选择已失效，请返回重新识别。")
	}
	if !h.state.HasValidSigningCookies(time.Now()) {
		return importError(http.StatusConflict, "登录 Cookie 已过期，请返回重新导入。")
	}
	auth, err := loginAuthData(h.authDir, acc, h.state)
	if err != nil {
		return importError(http.StatusConflict, "无法合并现有凭证，请检查宿主凭证目录和账号是否匹配。")
	}

	// Only CPA's single-use login poll gets the credential. The page receives
	// no session material and waits for CPA to report the actual save result.
	p.loginStateMu.Lock()
	defer p.loginStateMu.Unlock()
	if p.loginSession != s || h.ctx.Err() != nil || !time.Now().Before(s.expires) {
		return importError(http.StatusGone, expired)
	}
	s.importer = nil
	s.confirmedID = string(req.Body)
	h.cancel()
	s.result <- loginResult{auth: auth}
	return managementResponse(http.StatusNoContent, "text/plain", nil)
}

func (h *cookieImport) identify(body []byte, discover cookieDiscovery, expires time.Time) pluginapi.ManagementResponse {
	// Invalidate the previous selection even on a malformed second submission.
	h.state, h.choices = aistudio.StorageState{}, nil
	if len(body) > maxCookieBytes {
		return importError(http.StatusRequestEntityTooLarge, "导入内容超过 2 MiB，请只导出当前环境的 Google Cookie。")
	}
	state, err := aistudio.ParseCookieText(string(body))
	// Parser and upstream errors may contain user input. Return fixed messages only.
	if errors.Is(err, aistudio.ErrLoginCookieMissing) {
		return importError(http.StatusBadRequest, "缺少有效的登录 Cookie，请在已登录 AI Studio 的环境中重新导出完整 Cookie。")
	}
	if err != nil {
		return importError(http.StatusBadRequest, "无法解析 Cookie，请检查 JSON、Netscape 文件或单行 Cookie 请求头。")
	}
	ctx, cancel := context.WithTimeout(h.ctx, time.Minute)
	defer cancel()
	accounts, err := discover(ctx, &state, h.proxy)
	if errors.Is(err, chromeauth.ErrSignedOut) || errors.Is(err, chromeauth.ErrIsolated) {
		return importError(http.StatusBadRequest, "登录已失效，请在原浏览器中登录 AI Studio 后重新导出。")
	}
	if err != nil {
		return importError(http.StatusBadGateway, "无法识别 AI Studio 账号，请检查 CPA 的网络、代理和账号访问权限。")
	}
	type option struct {
		ID    string `json:"id"`
		Email string `json:"email"`
	}
	var options []option
	h.choices = make(map[string]chromeauth.CookieAccount)
	for _, account := range accounts {
		if account.Restricted != "" || account.Email == "" {
			continue
		}
		id := uuid.NewString()
		h.choices[id] = account
		options = append(options, option{ID: id, Email: account.Email})
	}
	if len(options) == 0 {
		return importError(http.StatusBadRequest, "未找到可访问 AI Studio 的账号，请先在原浏览器中确认访问权限。")
	}
	h.state = state
	data, _ := json.Marshal(map[string]any{"accounts": options, "remaining": time.Until(expires).Milliseconds()})
	return managementResponse(http.StatusOK, "application/json", data)
}
