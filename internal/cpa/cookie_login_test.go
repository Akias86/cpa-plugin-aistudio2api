package cpa

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Mag1cFall/AIStudio2API/internal/aistudio"
	"github.com/Mag1cFall/AIStudio2API/internal/chromeauth"
	"github.com/Mag1cFall/AIStudio2API/internal/pluginabi"
	"github.com/Mag1cFall/AIStudio2API/internal/pluginapi"
)

const testCookieHeader = "Cookie: SAPISID=test-secret; __Secure-1PAPISID=b; __Secure-3PAPISID=c; __Secure-1PSID=d"

func startSidebar(t *testing.T, p *Plugin, dir string) string {
	t.Helper()
	raw, _ := json.Marshal(pluginapi.AuthLoginStartRequest{
		BaseURL:  "https://localhost:9321/v0/management/oauth-callback?secret=unused",
		Host:     pluginapi.HostConfigSummary{AuthDir: dir, ProxyURL: "http://host.invalid"},
		Metadata: map[string]any{"aistudio2api_import": "cookie"},
	})
	out, err := p.HandleMethod(pluginabi.MethodAuthLoginStart, raw)
	if err != nil {
		t.Fatal(err)
	}
	start := out.(pluginapi.AuthLoginStartResponse)
	if start.State == "" || start.URL != "https://localhost:9321"+importResourcePath || !start.ExpiresAt.After(time.Now()) {
		t.Fatal("expected a static same-origin resource and a separate expiring login state")
	}
	return start.State
}

func importRequest(state, action, body string) pluginapi.ManagementRequest {
	h := make(http.Header)
	h.Set(importHeader, state)
	return pluginapi.ManagementRequest{Method: http.MethodPost, Path: importAPI + action, Headers: h, Body: []byte(body)}
}

func importPoll(t *testing.T, p *Plugin, state string, want pluginapi.AuthLoginStatus) pluginapi.AuthData {
	t.Helper()
	raw, _ := json.Marshal(pluginapi.AuthLoginPollRequest{State: state})
	out, err := p.HandleMethod(pluginabi.MethodAuthLoginPoll, raw)
	if err != nil {
		t.Fatal(err)
	}
	resp := out.(pluginapi.AuthLoginPollResponse)
	if resp.Status != want {
		t.Fatalf("login status %q, want %q", resp.Status, want)
	}
	return resp.Auth
}

func TestSidebarManagementRoutes(t *testing.T) {
	t.Setenv("AISTUDIO2API_NO_AUTO_BROWSER", "1")
	p := NewPlugin(nil)
	defer p.HandleMethod(pluginabi.MethodPluginShutdown, nil)
	out, err := p.HandleMethod(pluginabi.MethodManagementRegister, nil)
	if err != nil {
		t.Fatal(err)
	}
	reg := out.(pluginapi.ManagementRegistrationResponse)
	if len(reg.Resources) != 3 || len(reg.Routes) != 3 {
		t.Fatal("expected static login instructions, sidebar HTML and JS, and three management routes")
	}
	for _, resource := range reg.Resources {
		if (resource.Path == importResourcePath && resource.Menu != "AI Studio 账号导入") ||
			(resource.Path != importResourcePath && resource.Menu != "") {
			t.Fatal("only the sidebar HTML should be a menu entry")
		}
	}
	for _, route := range reg.Routes {
		if route.Method != "POST" || !strings.HasPrefix(route.Path, "/v0/management/aistudio2api/import/") {
			t.Fatal("all operations must require management authentication")
		}
	}
	state := startSidebar(t, p, t.TempDir())
	request := func(req pluginapi.ManagementRequest, want int) pluginapi.ManagementResponse {
		t.Helper()
		raw, _ := json.Marshal(req)
		out, err := p.HandleMethod(pluginabi.MethodManagementHandle, raw)
		if err != nil {
			t.Fatal(err)
		}
		resp := out.(pluginapi.ManagementResponse)
		if resp.StatusCode != want || strings.Contains(string(resp.Body), state) || strings.Contains(string(resp.Body), "test-secret") {
			t.Fatalf("unexpected management response (%d, want %d) or disclosure", resp.StatusCode, want)
		}
		return resp
	}
	for _, resource := range reg.Resources {
		resp := request(pluginapi.ManagementRequest{Method: "GET", Path: resource.Path}, 200)
		if len(resp.Body) == 0 || resp.Headers.Get("Cache-Control") != "no-store" || resp.Headers.Get("Content-Security-Policy") == "" {
			t.Fatal("missing resource or response protections")
		}
		request(pluginapi.ManagementRequest{Method: "POST", Path: resource.Path}, 404)
	}
	request(pluginapi.ManagementRequest{Method: "GET", Path: importAPI + "discover"}, 404)
	request(importRequest("", "discover", testCookieHeader), 410)
	request(importRequest("wrong", "cancel", ""), 410)
	request(importRequest(state, "discover", "test-secret"), 400)
	request(importRequest(state, "discover", strings.Repeat("x", maxCookieBytes+1)), 413)
	importPoll(t, p, state, pluginapi.AuthLoginStatusPending)
	next := startSidebar(t, p, t.TempDir())
	request(importRequest(state, "cancel", ""), 410)
	request(importRequest(next, "cancel", ""), 204)
	importPoll(t, p, next, pluginapi.AuthLoginStatusError)
}

func TestSidebarSelectAndSave(t *testing.T) {
	p := NewPlugin(nil)
	defer p.HandleMethod(pluginabi.MethodPluginShutdown, nil)
	p.pluginCfg.Proxy = "http://plugin.invalid"
	dir := t.TempDir()
	const email = "work@example.com"
	previous := `{"type":"aistudio2api","email":"work@example.com","disabled":true,"priority":5,"prefix":"team","proxy_url":"http://account.invalid","auth_user":0,"cookie_header":"old"}`
	path := filepath.Join(dir, authFileName(email))
	if err := os.WriteFile(path, []byte(previous), 0600); err != nil {
		t.Fatal(err)
	}
	state := startSidebar(t, p, dir)
	discover := func(ctx context.Context, cookies *aistudio.StorageState, proxy string) ([]chromeauth.CookieAccount, error) {
		if proxy != p.Config().Proxy || len(cookies.Cookies) != 4 {
			t.Fatal("wrong discovery proxy or unfiltered cookies")
		}
		cookies.Cookies[0].Value = "updated-test-secret"
		return []chromeauth.CookieAccount{
			{Email: "personal@example.com"},
			{Email: "restricted@example.com", AuthUser: 1, Restricted: "denied"},
			{Email: email, AuthUser: 2, BenefitTier: "Pro"}, {},
		}, nil
	}
	post := func(action, body string, want int) []byte {
		t.Helper()
		resp := p.handleCookieImport(importRequest(state, action, body), discover)
		if resp.StatusCode != want || strings.Contains(string(resp.Body), "test-secret") {
			t.Fatalf("unexpected %s response (%d, want %d) or disclosure", action, resp.StatusCode, want)
		}
		return resp.Body
	}
	pick := func(text string) string {
		t.Helper()
		var result struct {
			Accounts  []struct{ ID, Email string }
			Remaining int64
		}
		data := post("discover", text, 200)
		if err := json.Unmarshal(data, &result); err != nil || len(result.Accounts) != 2 ||
			result.Accounts[1].Email != email || result.Accounts[1].ID == "" || result.Remaining <= 0 {
			t.Fatal("discovery must list only eligible accounts and time remaining")
		}
		return result.Accounts[1].ID
	}
	old := pick(testCookieHeader)
	post("discover", "[test-secret", 400)
	post("confirm", old, 409)
	old = pick(`[{"domain":".google.com","name":"SAPISID","value":"test-secret"},
		{"domain":".google.com","name":"__Secure-1PAPISID","value":"b"},
		{"domain":".google.com","name":"__Secure-3PAPISID","value":"c"},
		{"domain":".google.com","name":"__Secure-1PSID","value":"d"},
		{"domain":"example.com","name":"other","value":"ignored"}]`)
	selection := pick(".google.com\tTRUE\t/\tTRUE\t0\tSAPISID\ttest-secret\n" +
		".google.com\tTRUE\t/\tTRUE\t0\t__Secure-1PAPISID\tb\n" +
		".google.com\tTRUE\t/\tTRUE\t0\t__Secure-3PAPISID\tc\n" +
		"#HttpOnly_.google.com\tTRUE\t/\tTRUE\t0\t__Secure-1PSID\td")
	post("confirm", old, 409)
	post("confirm", email, 409)
	importPoll(t, p, state, pluginapi.AuthLoginStatusPending)
	post("confirm", selection, 204)
	post("confirm", selection, 204) // Retrying a lost HTTP response must not enqueue a second credential.
	post("confirm", old, 410)
	post("cancel", "", 410)
	if _, err := p.handleAuthLoginStart([]byte("{}")); err == nil || !strings.Contains(err.Error(), "进行中") {
		t.Fatal("a new login could replace the confirmed result before polling")
	}
	auth := importPoll(t, p, state, pluginapi.AuthLoginStatusSuccess)
	post("confirm", selection, 410)
	importPoll(t, p, state, pluginapi.AuthLoginStatusError)
	c, err := decodeCredential(auth.StorageJSON, nil, nil)
	if err != nil || c.id != email || c.state == nil || c.state.Cookies[0].Value != "updated-test-secret" ||
		c.fields["auth_user"] != json.Number("2") || auth.Metadata["auth_user"] != 2 || c.text("tier") != "Pro" || !auth.Disabled || auth.Prefix != "team" ||
		auth.ProxyURL != "http://account.invalid" || auth.Metadata["storage_state"] != nil || auth.Metadata["cookie_header"] != nil {
		t.Fatal("selected account, session or existing settings did not survive import")
	}
	if data, err := os.ReadFile(path); err != nil || string(data) != previous {
		t.Fatal("the plugin bypassed host persistence")
	}

	// A user who never received the confirmation may cancel instead of retrying.
	state = startSidebar(t, p, dir)
	choice := pick(testCookieHeader)
	post("confirm", choice, 204)
	post("cancel", selection, 410)
	post("cancel", choice, 204)
	importPoll(t, p, state, pluginapi.AuthLoginStatusError)
}

func TestSidebarDiscoveryErrors(t *testing.T) {
	p := NewPlugin(nil)
	defer p.HandleMethod(pluginabi.MethodPluginShutdown, nil)
	state := startSidebar(t, p, t.TempDir())
	for _, tc := range []struct {
		err    error
		status int
	}{
		{chromeauth.ErrSignedOut, 400}, {chromeauth.ErrIsolated, 400},
		{errors.New("raw upstream test-secret"), 502}, {nil, 400},
	} {
		resp := p.handleCookieImport(importRequest(state, "discover", testCookieHeader),
			func(ctx context.Context, _ *aistudio.StorageState, proxy string) ([]chromeauth.CookieAccount, error) {
				if proxy != "http://host.invalid" {
					t.Fatal("missing host proxy fallback")
				}
				return []chromeauth.CookieAccount{{Restricted: "test-secret"}}, tc.err
			})
		if resp.StatusCode != tc.status || strings.Contains(string(resp.Body), "test-secret") {
			t.Fatal("unexpected error response or disclosure")
		}
	}
}

func TestSidebarInterruptDiscovery(t *testing.T) {
	for _, action := range []string{"cancel", "restart", "shutdown", "expire"} {
		t.Run(action, func(t *testing.T) {
			p := NewPlugin(nil)
			defer p.HandleMethod(pluginabi.MethodPluginShutdown, nil)
			state := startSidebar(t, p, t.TempDir())
			req := importRequest(state, "discover", testCookieHeader)
			started, done := make(chan struct{}), make(chan int, 1)
			go func() {
				resp := p.handleCookieImport(req, func(ctx context.Context, _ *aistudio.StorageState, _ string) ([]chromeauth.CookieAccount, error) {
					close(started)
					<-ctx.Done()
					return nil, ctx.Err()
				})
				done <- resp.StatusCode
			}()
			select {
			case <-started:
			case <-time.After(3 * time.Second):
				t.Fatal("discovery did not start")
			}
			if resp := p.handleCookieImport(req, nil); resp.StatusCode != 409 {
				t.Fatal("overlapping discovery should be rejected")
			}
			importPoll(t, p, state, pluginapi.AuthLoginStatusPending)
			switch action {
			case "cancel":
				p.handleCookieImport(importRequest(state, "cancel", ""), nil)
			case "restart":
				startSidebar(t, p, t.TempDir())
			case "shutdown":
				p.HandleMethod(pluginabi.MethodPluginShutdown, nil)
			case "expire":
				p.loginStateMu.Lock()
				p.loginSession.expiryTimer.Reset(0)
				p.loginStateMu.Unlock()
			}
			select {
			case code := <-done:
				if code != 410 {
					t.Fatalf("interrupted discovery returned %d", code)
				}
			case <-time.After(3 * time.Second):
				t.Fatal("discovery was not canceled")
			}
			importPoll(t, p, state, pluginapi.AuthLoginStatusError)
		})
	}
}
