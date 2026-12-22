package cpa

import (
	"encoding/json"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Mag1cFall/AIStudio2API/internal/chromeauth"
	"github.com/Mag1cFall/AIStudio2API/internal/pluginabi"
	"github.com/Mag1cFall/AIStudio2API/internal/pluginapi"
)

func TestReloginReplacesSessionAfterCPAFileMerge(t *testing.T) {
	dir := t.TempDir()
	const id = "same@example.com"
	name := authFileName(id)
	previous := map[string]any{
		"type": ProviderID, "email": id, "disabled": true, "priority": 7,
		"storage_state": map[string]any{"cookies": []string{"old-state"}},
		"cookie_header": "old-header", "cookies": []string{"old-cookies"},
	}
	raw, _ := json.Marshal(previous)
	if err := os.WriteFile(filepath.Join(dir, name), raw, 0600); err != nil {
		t.Fatal(err)
	}
	fresh, err := decodeCredential(nil, map[string]any{"email": id, "cookie_header": testCookieHeader}, nil)
	if err != nil {
		t.Fatal(err)
	}
	auth, err := loginAuthData(dir, chromeauth.CookieAccount{Email: id, AuthUser: 2}, *fresh.state)
	if err != nil {
		t.Fatal(err)
	}
	// Match CPA's MergeExistingAuthMetadata and mergedStorageJSON on re-login.
	maps.Copy(previous, auth.Metadata)
	var saved map[string]any
	if err := json.Unmarshal(auth.StorageJSON, &saved); err != nil {
		t.Fatal(err)
	}
	maps.Copy(saved, previous)
	raw, _ = json.Marshal(saved)
	parsed, err := decodeCredential(raw, nil, nil)
	if err != nil || parsed.state == nil || parsed.state.Cookies[0].Value != "test-secret" ||
		strings.Contains(string(raw), "old-") || !parsed.disabled() || parsed.fields["auth_user"] != json.Number("2") {
		t.Fatal("CPA file merge restored stale session data or lost the selected account")
	}
	normal, err := parsed.authData(name, nil)
	if err != nil || normal.Metadata["storage_state"] != nil || normal.Metadata["cookie_header"] != nil || normal.Metadata["cookies"] != nil {
		t.Fatal("login-only session override escaped into parsed credential metadata")
	}
}

func TestNativeImportAndRelogin(t *testing.T) {
	const id = "user@example.com"
	raw := []byte(`{"type":"aistudio2api","email":"user@example.com","cookie_header":"SAPISID=one; __Secure-1PAPISID=two; __Secure-3PAPISID=three; __Secure-1PSID=four"}`)
	c, err := decodeCredential(raw, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	auth, err := c.authData("", nil)
	if err != nil || auth.FileName != "aistudio2api-user@example.com.json" || auth.Metadata["cookie_header"] != nil || auth.Metadata["storage_state"] != nil {
		t.Fatal("native import did not separate session data from metadata")
	}
	session, err := decodeCredential(auth.StorageJSON, auth.Metadata, auth.Attributes)
	if err != nil || session.state == nil || len(session.state.Cookies) != 4 {
		t.Fatal("session did not survive native import")
	}

	dir := t.TempDir()
	path := filepath.Join(dir, auth.FileName)
	previous := []byte(`{"type":"aistudio2api","account_id":"user@example.com","disabled":true,"priority":9,"proxy":"http://127.0.0.1:1","prefix":"work","excluded_models":["x"],"cookie_header":"expired"}`)
	if err := os.WriteFile(path, previous, 0600); err != nil {
		t.Fatal(err)
	}
	account := chromeauth.CookieAccount{Email: id}
	auth, err = loginAuthData(dir, account, *session.state)
	if err != nil {
		t.Fatal(err)
	}
	if !auth.Disabled || auth.Prefix != "work" || auth.ProxyURL != "http://127.0.0.1:1" || auth.Metadata["excluded_models"] == nil || auth.Metadata["priority"] == nil || strings.Contains(string(auth.StorageJSON), "expired") {
		t.Fatal("re-login lost host settings or retained the expired session")
	}
	if disk, err := os.ReadFile(path); err != nil || string(disk) != string(previous) {
		t.Fatal("login bypassed host persistence")
	}
	if err := os.WriteFile(path, []byte(`{"type":"aistudio2api","account_id":"different@example.com"}`), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := loginAuthData(dir, account, *session.state); err == nil {
		t.Fatal("merged another account's credential")
	}
}

func TestLoginUsesPluginResourceInsteadOfOpeningSecondBrowser(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("AISTUDIO2API_DATA_DIR", dir)
	t.Setenv("AISTUDIO2API_NO_AUTO_BROWSER", "")
	stub := filepath.Join(dir, "not-a-browser")
	if err := os.WriteFile(stub, nil, 0600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("AISTUDIO2API_CHROME_PATH", stub)
	p := NewPlugin(nil)
	defer p.HandleMethod(pluginabi.MethodPluginShutdown, nil)
	out, err := p.HandleMethod(pluginabi.MethodAuthLoginStart, []byte(`{"BaseURL":"https://localhost:9321/v8/management?secret=unused"}`))
	if err != nil {
		t.Fatal(err)
	}
	start := out.(pluginapi.AuthLoginStartResponse)
	<-p.loginSession.result
	const path = "/v0/resource/plugins/aistudio2api/login"
	if start.URL != "https://localhost:9321"+path || start.State == "" {
		t.Fatalf("unexpected login URL or missing state: %q", start.URL)
	}
	out, err = p.HandleMethod(pluginabi.MethodManagementRegister, nil)
	if err != nil {
		t.Fatal(err)
	}
	reg := out.(pluginapi.ManagementRegistrationResponse)
	if len(reg.Resources) == 0 || reg.Resources[0].Path != path || reg.Resources[0].Menu != "" {
		t.Fatal("expected the menu-free login resource")
	}
	raw, _ := json.Marshal(pluginapi.ManagementRequest{Method: "GET", Path: path})
	out, err = p.HandleMethod(pluginabi.MethodManagementHandle, raw)
	if err != nil {
		t.Fatal(err)
	}
	resp := out.(pluginapi.ManagementResponse)
	if resp.StatusCode != 200 || !strings.HasPrefix(resp.Headers.Get("Content-Type"), "text/plain") || strings.Contains(string(resp.Body), start.State) {
		t.Fatal("expected static login instructions without session data")
	}
}

func TestLoginPollIsSingleUse(t *testing.T) {
	p := NewPlugin(nil)
	s := &loginSession{state: "expected", expires: time.Now().Add(time.Minute), result: make(chan loginResult, 1)}
	p.loginSession = s
	poll := func(state string) pluginapi.AuthLoginPollResponse {
		t.Helper()
		raw, _ := json.Marshal(pluginapi.AuthLoginPollRequest{State: state})
		out, err := p.handleAuthLoginPoll(raw)
		if err != nil {
			t.Fatal(err)
		}
		return out.(pluginapi.AuthLoginPollResponse)
	}
	if poll(s.state).Status != pluginapi.AuthLoginStatusPending {
		t.Fatal("login not pending")
	}
	s.result <- loginResult{auth: pluginapi.AuthData{ID: "expected.json"}}
	if r := poll("wrong"); r.Status != pluginapi.AuthLoginStatusError || r.Auth.ID != "" {
		t.Fatal("mismatched state received login")
	}
	if r := poll(s.state); r.Status != pluginapi.AuthLoginStatusSuccess || r.Auth.ID != "expected.json" {
		t.Fatal("login not delivered")
	}
	if r := poll(s.state); r.Status != pluginapi.AuthLoginStatusError || r.Auth.ID != "" {
		t.Fatal("login replayed")
	}
}
