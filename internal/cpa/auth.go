package cpa

import (
	"bytes"
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/Mag1cFall/AIStudio2API/internal/aistudio"
	"github.com/Mag1cFall/AIStudio2API/internal/api"
	"github.com/Mag1cFall/AIStudio2API/internal/app"
	"github.com/Mag1cFall/AIStudio2API/internal/pluginabi"
	"github.com/Mag1cFall/AIStudio2API/internal/pluginapi"
)

type rpcIdentifierResponse struct {
	Identifier          string   `json:"identifier"`
	Identifiers         []string `json:"identifiers,omitempty"`
	CredentialProviders []string `json:"credential_providers,omitempty"`
}

const credentialRefreshInterval = 30 * time.Minute

type hostSession struct {
	key              [sha256.Size]byte
	nextVerification time.Time
}

func isAIStudioProvider(provider string) bool {
	switch strings.ToLower(strings.TrimSpace(provider)) {
	case "aistudio2api", "aistudio", "google-aistudio", "makersuite":
		return true
	default:
		return false
	}
}

func (p *Plugin) handleAuthIdentifier() (any, error) {
	return rpcIdentifierResponse{
		Identifier:          ProviderID,
		Identifiers:         []string{ProviderID},
		CredentialProviders: []string{"aistudio2api", "aistudio", "google-aistudio"},
	}, nil
}

// Keep the entire CPA document, including fields unknown to this plugin.
type credential struct {
	id         string
	fields     map[string]any
	state      *aistudio.StorageState
	sourcePath string // Supplied by auth.parse, never taken from the credential JSON.
}

func (c credential) text(key string) string {
	value, _ := c.fields[key].(string)
	return strings.TrimSpace(value)
}

func (c credential) disabled() bool {
	disabled, _ := c.fields["disabled"].(bool)
	return disabled
}

func (c credential) expired() bool {
	return c.state != nil && !c.state.HasValidSigningCookies(time.Now())
}

func credentialFields(raw []byte, metadata map[string]any, attributes map[string]string) (credential, error) {
	fields := make(map[string]any)
	if len(raw) != 0 {
		decoder := json.NewDecoder(bytes.NewReader(raw))
		decoder.UseNumber()
		if err := decoder.Decode(&fields); err != nil || fields == nil || !json.Valid(raw) {
			return credential{}, fmt.Errorf("invalid AI Studio credential JSON")
		}
	}
	maps.Copy(fields, metadata)
	c := credential{fields: fields}
	for _, id := range []string{attributes["account_id"], c.text("account_id"), attributes["email"], c.text("email")} {
		if id = strings.ToLower(strings.TrimSpace(id)); id != "" {
			if c.id != "" && c.id != id {
				return credential{}, fmt.Errorf("inconsistent AI Studio credential identity")
			}
			c.id = id
		}
	}
	if c.id == "" && strings.Contains(c.text("label"), "@") {
		c.id = strings.ToLower(c.text("label"))
	}
	// Explicitly clearing proxy_url must not resurrect an old plugin proxy.
	for _, key := range []string{"proxy-url", "proxy"} {
		if value, ok := fields[key]; ok {
			if _, exists := fields["proxy_url"]; !exists {
				fields["proxy_url"] = value
			}
			delete(fields, key)
		}
	}
	if v, ok := fields["proxy_url"]; ok && v != nil {
		if _, ok := v.(string); !ok {
			return credential{}, fmt.Errorf("invalid proxy_url")
		}
	}
	if v, ok := fields["disabled"]; ok {
		if _, ok := v.(bool); !ok {
			return credential{}, fmt.Errorf("invalid disabled field")
		}
	}
	return c, nil
}

func decodeCredential(raw []byte, metadata map[string]any, attributes map[string]string) (credential, error) {
	c, err := credentialFields(raw, metadata, attributes)
	if err != nil {
		return credential{}, err
	}
	fields := c.fields
	var state aistudio.StorageState
	switch {
	case fields["storage_state"] != nil:
		data, e := json.Marshal(fields["storage_state"])
		if e != nil {
			return credential{}, e
		}
		err = json.Unmarshal(data, &state)
	case c.text("cookie_header") != "":
		state, err = aistudio.ParseCookieText(c.text("cookie_header"))
	case c.text("cookies") != "":
		state, err = aistudio.ParseCookieText(c.text("cookies"))
	case fields["cookies"] != nil:
		data, e := json.Marshal(fields["cookies"])
		if e != nil {
			return credential{}, e
		}
		state, err = aistudio.ParseCookieText(string(data))
		delete(fields, "origins")
	default:
		return c, nil
	}
	if errors.Is(err, aistudio.ErrLoginCookieMissing) || (err == nil && len(state.Cookies) == 0) {
		if c.disabled() {
			return c, nil
		}
		return c, loginRequiredError()
	}
	if err != nil || state.Validate() != nil {
		return credential{}, fmt.Errorf("invalid AI Studio storage_state or cookies")
	}
	extension, exists, err := state.AuthExtension()
	if err != nil {
		return credential{}, err
	}
	if exists && extension.Source.Email != "" {
		email := strings.ToLower(strings.TrimSpace(extension.Source.Email))
		if c.id != "" && c.id != email {
			return credential{}, fmt.Errorf("AI Studio session belongs to a different account")
		}
		c.id = email
	}
	c.state = &state
	return c, nil
}

func (c credential) authData(fileName string, attrs map[string]string) (pluginapi.AuthData, error) {
	if c.id == "" {
		return pluginapi.AuthData{}, fmt.Errorf("missing AI Studio account ID")
	}
	if fileName == "" {
		fileName = authFileName(c.id)
	}
	c.fields["type"], c.fields["provider"] = ProviderID, ProviderID
	c.fields["account_id"], c.fields["email"] = c.id, c.id
	delete(c.fields, "service_stopped")
	if c.state != nil {
		c.fields["storage_state"] = c.state
		delete(c.fields, "cookies")
		delete(c.fields, "cookie_header")
	}
	raw, err := json.Marshal(c.fields)
	if err != nil {
		return pluginapi.AuthData{}, err
	}
	meta := maps.Clone(c.fields)
	for _, key := range []string{"storage_state", "cookies", "cookie_header"} {
		delete(meta, key)
	}
	attributes := make(map[string]string, len(attrs)+2)
	maps.Copy(attributes, attrs)
	attributes["account_id"], attributes["provider"] = c.id, ProviderID
	// Cookie credentials have no OAuth expiry. CPA needs an interval in addition
	// to NextRefreshAfter to schedule subsequent checks. Keep it out of storage.
	if !c.disabled() && attributes["refresh_interval"] == "" && attributes["refreshInterval"] == "" &&
		attributes["refresh_interval_seconds"] == "" && attributes["refreshIntervalSeconds"] == "" {
		attributes["refresh_interval"] = credentialRefreshInterval.String()
	}
	if tier := c.text("tier"); tier != "" {
		attributes["tier"] = tier
	}
	label := c.text("label")
	if label == "" {
		label = c.id
	}
	return pluginapi.AuthData{
		ID: fileName, FileName: fileName, Provider: ProviderID, Label: label,
		Disabled: c.disabled(), ProxyURL: c.text("proxy_url"), Prefix: strings.Trim(c.text("prefix"), "/"),
		StorageJSON: raw, Metadata: meta, Attributes: attributes,
		NextRefreshAfter: time.Now().Add(credentialRefreshInterval),
	}, nil
}

func (p *Plugin) handleAuthParse(raw []byte) (any, error) {
	var req pluginapi.AuthParseRequest
	if err := json.Unmarshal(raw, &req); err != nil {
		return nil, err
	}
	name := strings.ToLower(strings.TrimSpace(req.FileName))
	if name != "" && (strings.ContainsAny(name, "/\\") || !strings.HasSuffix(name, ".json")) {
		return pluginapi.AuthParseResponse{}, nil
	}
	switch name {
	case "account.json", "storage-state.json", "runtime-state.json", "camoufox-fingerprint.json", "catalog.json":
		return pluginapi.AuthParseResponse{}, nil
	}
	var header struct{ Type, Provider string }
	_ = json.Unmarshal(req.RawJSON, &header)
	legacyName := header.Type == "" && header.Provider == "" && (strings.HasPrefix(name, "aistudio2api-") || strings.HasPrefix(name, "aistudio-"))
	if !legacyName && !isAIStudioProvider(header.Type) && !isAIStudioProvider(header.Provider) && !isAIStudioProvider(req.Provider) {
		return pluginapi.AuthParseResponse{}, nil
	}
	c, err := decodeCredential(req.RawJSON, nil, nil)
	authErr, _ := errors.AsType[*pluginabi.Error](err)
	missingCookies := authErr != nil && authErr.Code == "auth_required"
	if err != nil && !missingCookies {
		return nil, err
	}
	if c.id == "" && strings.Contains(name, "@") {
		c.id = strings.TrimPrefix(strings.TrimPrefix(strings.TrimSuffix(name, ".json"), "aistudio2api-"), "aistudio-")
	}
	c.sourcePath = req.Path
	if c.sourcePath == "" && req.Host.AuthDir != "" && req.FileName != "" {
		c.sourcePath = filepath.Join(req.Host.AuthDir, req.FileName)
	}
	rt, err := p.Runtime()
	if err != nil {
		return nil, err
	}
	// Keep an expired file visible for re-login even on a clean installation.
	// ImportAccountState rejects it, and it must not replace another login.
	expired := !c.disabled() && (missingCookies || c.expired() && p.checkSelectedCredential(rt.Pool(), c) != nil)
	if !expired {
		if err := p.applyCredential(p.pluginCtx(), rt, &c); err != nil {
			return nil, err
		}
	}
	auth, err := c.authData(req.FileName, nil)
	if err != nil {
		return nil, err
	}
	// CPA initially marks all enabled auth files active. Let it pick up a known
	// failure immediately without persisting a user-disabled flag.
	if !auth.Disabled {
		_, _, state, _ := rt.Pool().CredentialSnapshot(c.id)
		if expired || state == aistudio.AccountAuthRequired || state == aistudio.AccountRestricted {
			auth.NextRefreshAfter = time.Now()
			// CPA can immediately parse the file saved by auth.refresh. A
			// pending verification must not schedule an endless probe loop.
			if !expired && state == aistudio.AccountRestricted && rt.Pool().VerificationRequired(c.id) {
				p.credentialMu.Lock()
				next := p.hostSessions[c.id].nextVerification
				p.credentialMu.Unlock()
				if next.After(auth.NextRefreshAfter) {
					auth.NextRefreshAfter = next
				}
			}
		}
	}
	return pluginapi.AuthParseResponse{Handled: true, Auth: auth}, nil
}

// applyCredential only changes the local runtime. CPA owns persistence, including the user's disabled flag.
func (p *Plugin) applyCredential(ctx context.Context, rt *app.PluginRuntime, c *credential) error {
	p.credentialMu.Lock()
	defer p.credentialMu.Unlock()
	cfg, cached, _, found := rt.Pool().CredentialSnapshot(c.id)
	if c.disabled() {
		if found && cfg.Enabled {
			_, err := rt.Admin.SetAccountState(ctx, c.id, "disabled")
			return err
		}
		return nil
	}
	proxy := c.text("proxy_url")
	note := aistudio.TruncateAccountNote(c.text("note"))
	locale, timezone := c.text("locale"), c.text("timezone")
	authUser := cfg.AuthUser
	if v, ok := c.fields["auth_user"]; ok {
		b, err := json.Marshal(v)
		if err != nil || json.Unmarshal(b, &authUser) != nil || authUser < 0 || authUser > 9 {
			return fmt.Errorf("invalid auth_user")
		}
	}
	wasEnabled := found && cfg.Enabled
	// A settings-only edit can still carry the pre-renewal session until CPA persists auth.refresh.
	var hostKey [sha256.Size]byte
	replace := !found || authUser != cfg.AuthUser
	if c.state != nil {
		hostKey = sessionKey(*c.state)
		if !replace {
			if p.matchesSession(c.id, hostKey, cached) {
				replace = !cached.HasValidSigningCookies(time.Now()) && !c.expired() && hostKey == sessionKey(cached)
			} else {
				// On restart the worker may have renewed this login since CPA last saved it.
				_, seen := p.hostSessions[c.id]
				replace = seen || !c.hasNewerRuntimeSession(rt.Pool(), cached)
			}
		}
	}
	if c.state != nil && replace {
		acc, err := rt.Admin.ImportAccountState(ctx, api.AccountStateInput{
			Label: c.id, Proxy: proxy, Note: note, AuthUser: authUser, StorageState: *c.state,
			Locale: cmp.Or(locale, cfg.Locale), Timezone: cmp.Or(timezone, cfg.Timezone),
		})
		if err != nil {
			return err
		}
		c.id = strings.ToLower(acc.ID)
		cfg, _, _, found = rt.Pool().CredentialSnapshot(c.id)
	}
	if !found {
		return nil
	}
	if locale == "" {
		locale = cfg.Locale
	}
	if timezone == "" {
		timezone = cfg.Timezone
	}
	if !cfg.Enabled || cfg.Proxy != proxy || cfg.Note != note || cfg.Locale != locale || cfg.Timezone != timezone {
		_, err := rt.Admin.UpdateAccount(ctx, c.id, api.AccountInput{
			Label: c.id, Enabled: true, Proxy: proxy, Note: note, Locale: locale, Timezone: timezone,
		})
		if err != nil {
			return err
		}
	}
	if c.state != nil && p.hostSessions[c.id].key != hostKey {
		host := hostSession{key: hostKey}
		if hostKey == sessionKey(cached) {
			host.nextVerification = p.hostSessions[c.id].nextVerification
		}
		p.hostSessions[c.id] = host
	}
	if !wasEnabled && boolOrDefault(p.Config().AutoStart, true) {
		p.startRuntimeAsync(rt)
	}
	return nil
}

func (p *Plugin) handleAuthRefresh(raw []byte) (any, error) {
	var req pluginapi.AuthRefreshRequest
	if err := json.Unmarshal(raw, &req); err != nil {
		return nil, err
	}
	c, err := decodeCredential(req.StorageJSON, req.Metadata, req.Attributes)
	if err != nil {
		return nil, err
	}
	if c.disabled() {
		return c.refreshResponse(req)
	}
	rt, err := p.Runtime()
	if err != nil {
		return nil, err
	}
	pool := rt.Pool()
	if err := p.checkSelectedCredential(pool, c); err != nil {
		return nil, err
	}
	if p.serviceStopped.Load() {
		return nil, checkFailedError("AI Studio 插件已停止")
	}
	ctx, cancel := context.WithTimeout(p.pluginCtx(), 30*time.Second)
	defer cancel()
	// The host can request an immediate refresh while the asynchronous
	// auto-start from auth.parse is still queued.
	if pool.VerificationRequired(c.id) && boolOrDefault(p.Config().AutoStart, true) {
		_ = rt.EnsureRunning(ctx)
	}
	checkErr := rt.RefreshCredential(ctx, c.id)
	p.credentialMu.Lock()
	defer p.credentialMu.Unlock()
	if pool != rt.Pool() {
		return nil, checkFailedError("刷新期间 AI Studio 服务已重启，请重试")
	}
	cfg, session, state, found := pool.CredentialSnapshot(c.id)
	if !found {
		return nil, aistudio.ErrAccountNotFound
	}
	verification := pool.VerificationRequired(c.id)
	if err := credentialProbeError(cfg.Enabled, state, verification, checkErr); err != nil {
		return nil, err
	}
	if c.state != nil && !p.matchesSession(c.id, sessionKey(*c.state), session) {
		return nil, checkFailedError("刷新期间 AI Studio 登录已更换，请重试")
	}
	if !session.HasValidSigningCookies(time.Now()) {
		return nil, loginRequiredError()
	}
	c.state = &session
	response, err := c.refreshResponse(req)
	if err == nil {
		host := p.hostSessions[c.id]
		host.nextVerification = time.Time{}
		if verification {
			host.nextVerification = response.NextRefreshAfter
		}
		p.hostSessions[c.id] = host
	}
	return response, err
}

func (c credential) refreshResponse(req pluginapi.AuthRefreshRequest) (pluginapi.AuthRefreshResponse, error) {
	auth, err := c.authData(req.AuthID, req.Attributes)
	if err != nil {
		return pluginapi.AuthRefreshResponse{}, err
	}
	return pluginapi.AuthRefreshResponse{Auth: auth, NextRefreshAfter: auth.NextRefreshAfter}, nil
}

// Called with credentialMu held. A missing signing cookie must never match another missing one.
func (p *Plugin) matchesSession(id string, key [sha256.Size]byte, current aistudio.StorageState) bool {
	return key != [sha256.Size]byte{} && (key == p.hostSessions[id].key || key == sessionKey(current))
}

// File times only break a tie between two rotations of the same login when
// there is no in-memory history yet. A different login always takes effect.
func (c credential) hasNewerRuntimeSession(pool *aistudio.AccountPool, cached aistudio.StorageState) bool {
	if c.sourcePath == "" || !cached.HasValidSigningCookies(time.Now()) ||
		loginCookieKey(*c.state, false) != loginCookieKey(cached, false) {
		return false
	}
	account, err := pool.Account(c.id)
	if err != nil {
		return false
	}
	host, err := os.Stat(c.sourcePath)
	if err != nil || !host.Mode().IsRegular() {
		return false
	}
	local, err := os.Stat(account.StoragePath)
	return err == nil && local.ModTime().After(host.ModTime())
}

// Include the short-lived cookies so a fresh browser export replaces stale
// runtime state even if Google kept the same SID and signing cookies.
func sessionKey(state aistudio.StorageState) [sha256.Size]byte {
	return loginCookieKey(state, true)
}

func loginCookieKey(state aistudio.StorageState, includeRotation bool) [sha256.Size]byte {
	var values []string
	for _, name := range []string{"SAPISID", "__Secure-1PAPISID", "__Secure-3PAPISID", "__Secure-1PSID", "__Secure-3PSID", "SID"} {
		v, _ := state.CookieValue(name, "https://aistudio.google.com", time.Time{})
		if name == "SAPISID" && v == "" {
			return [sha256.Size]byte{}
		}
		values = append(values, v)
	}
	for _, name := range []string{"LSID", "__Host-1PLSID"} {
		v, _ := state.CookieValue(name, "https://accounts.google.com/", time.Time{})
		values = append(values, v)
	}
	if includeRotation {
		for _, name := range []string{"__Secure-1PSIDTS", "__Secure-3PSIDTS", "__Secure-1PSIDRTS", "SIDCC", "__Secure-1PSIDCC", "__Secure-3PSIDCC"} {
			v, _ := state.CookieValue(name, "https://aistudio.google.com/", time.Time{})
			values = append(values, v)
		}
	}
	data, _ := json.Marshal(values)
	return sha256.Sum256(data)
}

func authFileName(id string) string {
	return "aistudio2api-" + sanitizeFileComponent(id) + ".json"
}

func sanitizeFileComponent(s string) string {
	s = strings.ToLower(strings.TrimSpace(s))
	var b strings.Builder
	for _, r := range s {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') || r == '@' || r == '.' || r == '-' || r == '_' {
			b.WriteRune(r)
		} else {
			b.WriteByte('_')
		}
	}
	if b.Len() == 0 {
		return "account"
	}
	return b.String()
}
