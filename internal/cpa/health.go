package cpa

import (
	"context"
	"errors"
	"net/http"
	"time"

	"github.com/Mag1cFall/AIStudio2API/internal/aistudio"
	"github.com/Mag1cFall/AIStudio2API/internal/camoufoxnative"
	"github.com/Mag1cFall/AIStudio2API/internal/pluginabi"
)

const sessionCheckTimeout = 10 * time.Second

// A host can have multiple auth files with the same email. Never use a different
// login's successful probe to vouch for the selected credential. A known host
// session may legitimately lag behind a cookie renewal in the worker.
func (p *Plugin) checkSelectedCredential(pool *aistudio.AccountPool, c credential) error {
	p.credentialMu.Lock()
	defer p.credentialMu.Unlock()
	cfg, current, state, found := pool.CredentialSnapshot(c.id)
	if c.expired() {
		key := sessionKey(*c.state)
		if key == [32]byte{} || key != p.hostSessions[c.id].key || key == sessionKey(current) || !current.HasValidSigningCookies(time.Now()) {
			return loginRequiredError()
		}
	}
	if !found {
		return aistudio.ErrAccountNotFound
	}
	// Cached denials block execution, not a fresh check of this same session.
	if !cfg.Enabled || state == aistudio.AccountDisabled || state == aistudio.AccountUnavailable {
		return credentialHealthError(cfg.Enabled, state, false, nil)
	}
	if c.state == nil {
		return nil
	}
	key := sessionKey(*c.state)
	if !p.matchesSession(c.id, key, current) {
		return checkFailedError("此凭证与当前 AI Studio 会话不一致，请重新加载凭证")
	}
	return nil
}

func disabledCredentialError() *pluginabi.Error {
	return pluginabi.NewError("credential_disabled", "AI Studio 凭证已停用", http.StatusForbidden)
}

func loginRequiredError() *pluginabi.Error {
	// CPA may wrap the error in a 502. EasyCLIProxyAPI also recognizes the
	// reauthentication instruction in the message, independently of HTTP status.
	return pluginabi.NewError("auth_required", "AI Studio 登录已失效，请重新登录 (sign in again)", http.StatusUnauthorized)
}

func checkFailedError(message string) *pluginabi.Error {
	err := pluginabi.NewError("session_check_failed", message, http.StatusServiceUnavailable)
	err.Retryable = true
	return err
}

// CPA treats a failed auth.refresh as an expired token. A verified login and
// permission to generate are separate: keep the latter blocked until tested.
func credentialProbeError(enabled bool, state aistudio.AccountState, verification bool, checkErr error) error {
	if enabled && state == aistudio.AccountRestricted && verification && checkErr == nil {
		return nil
	}
	return credentialHealthError(enabled, state, verification, checkErr)
}

// credentialHealthError keeps login, access and transport failures distinct.
// Never forward raw page redirects, proxy URLs or cookie contents to the host.
func credentialHealthError(enabled bool, state aistudio.AccountState, verification bool, checkErr error) error {
	rpcErr, _ := errors.AsType[*aistudio.RPCError](checkErr)
	switch {
	case !enabled || state == aistudio.AccountDisabled:
		return disabledCredentialError()
	case (state == aistudio.AccountRestricted && checkErr == nil) || aistudio.RestrictionDenial(checkErr) != nil:
		if (verification && checkErr == nil) || errors.Is(checkErr, camoufoxnative.ErrAccountVerification) {
			return pluginabi.NewError("verification_required", "请在 "+camoufoxnative.AccountVerificationURL+" 完成账号验证后刷新凭证", http.StatusForbidden)
		}
		return pluginabi.NewError("account_restricted", "Google 已限制此账号使用 AI Studio", http.StatusForbidden)
	case (state == aistudio.AccountAuthRequired && checkErr == nil) || aistudio.DefinitiveAuthenticationFailure(checkErr):
		return loginRequiredError()
	case state == aistudio.AccountUnavailable:
		return checkFailedError("AI Studio 账号暂不可用，请检查凭证和运行日志")
	case errors.Is(checkErr, camoufoxnative.ErrRegionNotSupported):
		return pluginabi.NewError("region_not_supported", "AI Studio 不支持当前网络出口地区，请检查代理", http.StatusForbidden)
	case rpcErr != nil && rpcErr.StatusCode == http.StatusForbidden:
		return pluginabi.NewError("access_denied", "AI Studio 拒绝访问，请检查账号权限或网络出口", http.StatusForbidden)
	case rpcErr != nil && rpcErr.StatusCode == http.StatusTooManyRequests:
		err := pluginabi.NewError("rate_limited", "AI Studio 检查请求过于频繁，请稍后重试", http.StatusTooManyRequests)
		err.Retryable = true
		return err
	case errors.Is(checkErr, context.DeadlineExceeded):
		return checkFailedError("AI Studio 登录状态检查超时，请重试")
	case checkErr != nil:
		return checkFailedError("无法确认 AI Studio 登录状态，请检查网络或代理后重试")
	}
	return nil
}
