package cpa_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Mag1cFall/AIStudio2API/internal/aistudio"
	"github.com/Mag1cFall/AIStudio2API/internal/api"
	"github.com/Mag1cFall/AIStudio2API/internal/cpa"
	"github.com/Mag1cFall/AIStudio2API/internal/pluginabi"
	"github.com/Mag1cFall/AIStudio2API/internal/pluginapi"
	"github.com/Mag1cFall/AIStudio2API/internal/waa"
)

func TestPluginLifecycleAndCapabilities(t *testing.T) {
	tmpDir := t.TempDir()
	t.Setenv("HOME", tmpDir)
	var hostCallsMu sync.Mutex
	var hostCalls []string
	p := cpa.NewPlugin(func(method string, payload []byte) ([]byte, error) {
		hostCallsMu.Lock()
		hostCalls = append(hostCalls, method)
		hostCallsMu.Unlock()
		return json.Marshal(pluginabi.Envelope{
			OK:     true,
			Result: json.RawMessage(`{}`),
		})
	})
	defer func() {
		_, _ = p.HandleMethod(pluginabi.MethodPluginShutdown, nil)
	}()

	cfgYAML := []byte("data_dir: " + tmpDir + "\nwaa_backend: spidermonkey\nauto_start: false\n")
	regReq, _ := json.Marshal(map[string]any{
		"config_yaml":    cfgYAML,
		"schema_version": pluginabi.SchemaVersion,
	})

	// 1. plugin.register
	regRes, err := p.HandleMethod(pluginabi.MethodPluginRegister, regReq)
	if err != nil {
		t.Fatalf("plugin.register failed: %v", err)
	}
	regJSON, _ := json.Marshal(regRes)
	if !strings.Contains(string(regJSON), `"Name":"aistudio2api"`) {
		t.Fatalf("unexpected registration metadata: %s", string(regJSON))
	}
	if !strings.Contains(string(regJSON), `"Logo":"https://www.gstatic.com/lamda/images/gemini_sparkle_v002_d4735304ff6292a690345.svg"`) {
		t.Fatalf("missing expected logo in registration metadata: %s", string(regJSON))
	}
	if !strings.Contains(string(regJSON), `"executor":true`) || !strings.Contains(string(regJSON), `"auth_provider":true`) {
		t.Fatalf("missing expected capabilities: %s", string(regJSON))
	}
	if !strings.Contains(string(regJSON), `"request_lifecycle_plugin":false`) {
		t.Fatalf("expected request_lifecycle_plugin=false to avoid per-request no-op CGO RPC: %s", string(regJSON))
	}

	// 2. auth.identifier & auth.parse
	authIDRes, err := p.HandleMethod(pluginabi.MethodAuthIdentifier, nil)
	if err != nil {
		t.Fatalf("auth.identifier failed: %v", err)
	}
	authIDJSON, _ := json.Marshal(authIDRes)
	if !strings.Contains(string(authIDJSON), `"identifiers":["aistudio2api"]`) || strings.Contains(string(authIDJSON), `"identifiers":["aistudio2api","aistudio"`) {
		t.Fatalf("expected single primary identifier in auth.identifier, got: %s", string(authIDJSON))
	}

	// Unrelated provider should return Handled: false
	unrelatedParseReq, _ := json.Marshal(pluginapi.AuthParseRequest{
		Provider: "openai",
		FileName: "openai-key.json",
		RawJSON:  []byte(`{"type":"openai"}`),
	})
	unrelatedRes, err := p.HandleMethod(pluginabi.MethodAuthParse, unrelatedParseReq)
	if err != nil {
		t.Fatalf("auth.parse unrelated failed: %v", err)
	}
	if unrelatedRes.(pluginapi.AuthParseResponse).Handled {
		t.Fatalf("expected Handled=false for unrelated provider")
	}

	// Matching aistudio2api auth file
	matchingParseReq, _ := json.Marshal(pluginapi.AuthParseRequest{
		Provider: "aistudio2api",
		FileName: "aistudio2api-user@example.com.json",
		RawJSON:  []byte(`{"type":"aistudio2api","account_id":"user@example.com","tier":"PRO"}`),
	})
	matchingRes, err := p.HandleMethod(pluginabi.MethodAuthParse, matchingParseReq)
	if err != nil {
		t.Fatalf("auth.parse matching failed: %v", err)
	}
	parsedAuth := matchingRes.(pluginapi.AuthParseResponse)
	if !parsedAuth.Handled || parsedAuth.Auth.Provider != "aistudio2api" || parsedAuth.Auth.Attributes["account_id"] != "user@example.com" {
		t.Fatalf("unexpected parsed auth: %+v", parsedAuth)
	}

	// 3. model.static & model.for_auth & model.route
	staticRes, err := p.HandleMethod(pluginabi.MethodModelStatic, []byte(`{}`))
	if err != nil {
		t.Fatalf("model.static failed: %v", err)
	}
	modelResp := staticRes.(pluginapi.ModelResponse)
	if modelResp.Provider != "aistudio2api" || len(modelResp.Models) == 0 {
		t.Fatalf("expected non-empty models from model.static, got: %+v", modelResp)
	}
	hasPrefixed := false
	hasUnprefixed := false
	for _, m := range modelResp.Models {
		if m.ID == "gemini-3.1-pro-preview" {
			hasUnprefixed = true
		}
		if strings.HasPrefix(m.ID, "aistudio/") {
			hasPrefixed = true
		}
	}
	if !hasUnprefixed || hasPrefixed {
		t.Fatalf("expected unprefixed gemini-3.1-pro-preview without duplicate aistudio/* prefix in catalog")
	}

	routeReq, _ := json.Marshal(pluginapi.ModelRouteRequest{
		RequestedModel: "aistudio/gemini-3.1-pro-preview",
		Body:           []byte(`{"model":"aistudio/gemini-3.1-pro-preview","messages":[{"role":"user","content":"hi"}]}`),
	})
	routeRes, err := p.HandleMethod(pluginabi.MethodModelRoute, routeReq)
	if err != nil {
		t.Fatalf("model.route failed: %v", err)
	}
	rResp := routeRes.(pluginapi.ModelRouteResponse)
	if rResp.Handled {
		t.Fatal("must not route without a host provider")
	}
	if !strings.Contains(string(regJSON), `"management_api":true`) || !strings.Contains(string(regJSON), `"scheduler":false`) {
		t.Fatal("expected plugin resources without a scheduler")
	}
	if _, err := p.HandleMethod(pluginabi.MethodSchedulerPick, nil); err == nil {
		t.Fatal("scheduler must remain disabled")
	}
	// 5. quota.describe & quota.fetch
	qDesc, err := p.HandleMethod(pluginabi.MethodQuotaDescribe, nil)
	if err != nil {
		t.Fatalf("quota.describe failed: %v", err)
	}
	if !qDesc.(pluginapi.QuotaDescribeResponse).SupportsReset {
		t.Fatalf("expected SupportsReset=true")
	}

	for _, method := range []string{pluginabi.MethodQuotaFetch, pluginabi.MethodQuotaReset} {
		if _, err := p.HandleMethod(method, []byte("{}")); err == nil {
			t.Fatalf("%s must not fall back to another account", method)
		}
	}
	t.Setenv("AISTUDIO2API_NO_AUTO_BROWSER", "1")
	if _, err := p.HandleMethod(pluginabi.MethodAuthLoginStart, []byte("{}")); err == nil || !strings.Contains(err.Error(), "JSON") {
		t.Fatal("missing browser should explain the native import fallback")
	}
	poll, err := p.HandleMethod(pluginabi.MethodAuthLoginPoll, []byte(`{"State":"unknown"}`))
	if err != nil || poll.(pluginapi.AuthLoginPollResponse).Status != pluginapi.AuthLoginStatusError {
		t.Fatalf("unknown login must not return another session: %v", err)
	}
}

func TestSpiderMonkeyBotGuardVMIntegration(t *testing.T) {
	// Verify that the embedded SpiderMonkey C++ engine initializes the Firefox DOM, loads a BotGuard VM, and produces a WAA proof snapshot
	rt, err := waa.NewRuntime(t.Context(), waa.Options{
		Challenge: waa.Challenge{
			InterpreterHash: "test_hash",
			Program:         "test_program_bytes",
			GlobalName:      "_bg_test",
		},
		Interpreter: `window._bg_test = { a: function(prog, cb) { cb(function(deliver) { deliver("spidermonkey_waa_proof_" + prog); }, function(){}); } };`,
	})
	if err != nil {
		t.Fatalf("waa.NewRuntime failed: %v", err)
	}
	defer rt.Close()

	proof, err := rt.Proof(t.Context(), "sha256_digest", "hello world")
	if err != nil {
		t.Fatalf("rt.Snapshot failed: %v", err)
	}
	if proof != "spidermonkey_waa_proof_test_program_bytes" {
		t.Fatalf("unexpected WAA proof from SpiderMonkey: %q", proof)
	}
}

func TestBuiltDynamicLibraryExists(t *testing.T) {
	dylibPath := strings.TrimSpace(os.Getenv("CPA_PLUGIN_LIB_PATH"))
	if dylibPath == "" {
		ext := ".so"
		switch runtime.GOOS {
		case "darwin":
			ext = ".dylib"
		case "windows":
			ext = ".dll"
		}
		dylibPath = filepath.Join("..", "..", "dist", "plugins", runtime.GOOS, runtime.GOARCH, "aistudio2api"+ext)
	}
	info, err := os.Stat(dylibPath)
	if err != nil {
		t.Skipf("shared library not found at %s: %v", dylibPath, err)
	}
	if info.Size() < 10*1024*1024 {
		t.Fatalf("expected static-linked SpiderMonkey shared library > 10MB, got %d bytes", info.Size())
	}
}

func TestDefaultUpstreamChannelsAndStreamedCallUnaryFallback(t *testing.T) {
	_, appCfg, err := cpa.ParsePluginConfig([]byte(`{}`))
	if err != nil {
		t.Fatalf("ParsePluginConfig failed: %v", err)
	}
	if len(appCfg.UpstreamChannels) != 1 || appCfg.UpstreamChannels[0] != "playground" {
		t.Fatalf("expected default UpstreamChannels=[\"playground\"], got %#v", appCfg.UpstreamChannels)
	}

	// Verify BuildGenerationDisabled detects PROXY_GENERATION_DISABLED errors for unary fallback
	disabledErr := &aistudio.RPCError{
		Method:     "ProxyStreamedCall",
		StatusCode: http.StatusBadRequest,
		Code:       3,
		Message:    "PROXY_GENERATION_DISABLED: streamGenerateContent is not supported",
	}
	if !aistudio.BuildGenerationDisabled(disabledErr) {
		t.Fatalf("expected BuildGenerationDisabled=true for %v", disabledErr)
	}
}

func TestExcludedModelsAndAliasPreservation(t *testing.T) {
	tmpDir := t.TempDir()
	t.Setenv("HOME", tmpDir)
	_ = os.MkdirAll(filepath.Join(tmpDir, ".cli-proxy-api"), 0o700)
	accDir := filepath.Join(tmpDir, "accounts", "test@example.com")
	_ = os.MkdirAll(accDir, 0o700)
	_ = os.WriteFile(filepath.Join(accDir, "account.json"), []byte(`{"label":"test@example.com","enabled":true,"locale":"en-US","timezone":"Asia/Tokyo"}`), 0o600)
	_ = os.WriteFile(filepath.Join(accDir, "storage-state.json"), []byte(`{"cookies":[{"name":"SAPISID","value":"123","domain":".google.com","path":"/","expires":-1},{"name":"__Secure-1PSID","value":"456","domain":".google.com","path":"/","expires":-1}]}`), 0o600)
	p := cpa.NewPlugin(nil)
	defer func() {
		_, _ = p.HandleMethod(pluginabi.MethodPluginShutdown, nil)
	}()

	cfgYAML := []byte("data_dir: " + tmpDir + "\nwaa_backend: spidermonkey\nauto_start: false\nmodel_mapping: my-custom-pro=gemini-3.1-pro-preview\n")
	regReq, _ := json.Marshal(map[string]any{
		"config_yaml":    cfgYAML,
		"schema_version": pluginabi.SchemaVersion,
	})
	regRes, err := p.HandleMethod(pluginabi.MethodPluginRegister, regReq)
	if err != nil {
		t.Fatalf("plugin.register failed: %v", err)
	}
	regJSON, _ := json.Marshal(regRes)
	if !strings.Contains(string(regJSON), `"executor_model_scope":"oauth"`) {
		t.Fatalf("expected executor_model_scope=oauth, got %s", string(regJSON))
	}

	rawCred := []byte(`{
		"type": "aistudio2api",
		"account_id": "test@example.com",
		"tier": "Pro",
		"prefix": "ais",
		"priority": 10,
		"weight": 5,
		"note": "work account",
		"excluded_models": ["gemini-3.8-flash*"],
		"model_aliases": {"fast": "gemini-3.1-pro-preview"}
	}`)
	parseReq, _ := json.Marshal(pluginapi.AuthParseRequest{
		Provider: "aistudio2api",
		FileName: "aistudio2api-test@example.com.json",
		RawJSON:  rawCred,
	})
	parseRes, err := p.HandleMethod(pluginabi.MethodAuthParse, parseReq)
	if err != nil {
		t.Fatalf("auth.parse failed: %v", err)
	}
	parsed := parseRes.(pluginapi.AuthParseResponse)
	if !parsed.Handled || parsed.Auth.Prefix != "ais" {
		t.Fatalf("expected Handled=true and Prefix=ais, got %+v", parsed)
	}
	if parsed.Auth.Metadata["note"] != "work account" {
		t.Fatalf("expected Metadata[note] preserved, got %#v", parsed.Auth.Metadata)
	}
	if !strings.Contains(string(parsed.Auth.StorageJSON), `"excluded_models"`) || !strings.Contains(string(parsed.Auth.StorageJSON), `"model_aliases"`) {
		t.Fatalf("expected StorageJSON to preserve excluded_models and model_aliases, got %s", string(parsed.Auth.StorageJSON))
	}

	// A configured alias is registered only when the target is entitled.
	rt, err := p.Runtime()
	if err != nil {
		t.Fatal(err)
	}
	if err := rt.Pool().SetCatalog("test@example.com", aistudio.BenefitTierPro, []aistudio.Model{
		{ID: "gemini-3.1-pro-preview", Methods: []string{"generateContent"}, AccessModes: []int64{1, 3}},
	}); err != nil {
		t.Fatal(err)
	}
	catalog, err := p.HandleMethod(pluginabi.MethodModelStatic, nil)
	encoded, _ := json.Marshal(catalog)
	if err != nil || !strings.Contains(string(encoded), "my-custom-pro") {
		t.Fatal("alias missing from catalog")
	}

	// Excluded model on account should not be hijacked by model.route
	routeExclReq, _ := json.Marshal(pluginapi.ModelRouteRequest{
		RequestedModel: "gemini-3.8-flash",
	})
	routeExclRes, err := p.HandleMethod(pluginabi.MethodModelRoute, routeExclReq)
	if err != nil {
		t.Fatalf("model.route excluded failed: %v", err)
	}
	if routeExclRes.(pluginapi.ModelRouteResponse).Handled {
		t.Fatalf("expected Handled=false for excluded model gemini-3.8-flash")
	}

	// Re-register/reconfigure with existing account in runtime must not deadlock
	reconfRes, err := p.HandleMethod(pluginabi.MethodPluginReconfigure, regReq)
	if err != nil || reconfRes == nil {
		t.Fatalf("plugin.reconfigure with existing account failed: %v", err)
	}
}

func TestHostCredentialLifecycle(t *testing.T) {
	tmpDir := t.TempDir()
	dataDir := filepath.Join(tmpDir, "data")
	customAuthDir := filepath.Join(tmpDir, "custom-host-auths")
	if err := os.MkdirAll(customAuthDir, 0o700); err != nil {
		t.Fatalf("mkdir custom auth dir: %v", err)
	}
	accDir := filepath.Join(dataDir, "accounts", "proxyuser@gmail.com")
	if err := os.MkdirAll(accDir, 0o700); err != nil {
		t.Fatalf("mkdir account dir: %v", err)
	}
	_ = os.WriteFile(filepath.Join(accDir, "account.json"), []byte(`{"label":"proxyuser@gmail.com","enabled":true,"proxy":"http://alice:super-secret-pass@127.0.0.1:7890","locale":"en-US","timezone":"America/Los_Angeles"}`), 0o600)
	_ = os.WriteFile(filepath.Join(accDir, "storage-state.json"), []byte(`{"cookies":[{"name":"SAPISID","value":"sapisid-val","domain":".google.com","path":"/","secure":true,"sameSite":"None","expires":-1},{"name":"__Secure-1PSID","value":"1psid-val","domain":".google.com","path":"/","secure":true,"sameSite":"None","expires":-1},{"name":"__Secure-3PSID","value":"3psid-val","domain":".google.com","path":"/","secure":true,"sameSite":"None","expires":-1},{"name":"SID","value":"sid-val","domain":".google.com","path":"/","sameSite":"Lax","expires":-1}],"origins":[]}`), 0o600)

	p := cpa.NewPlugin(nil)
	defer func() {
		_, _ = p.HandleMethod(pluginabi.MethodPluginShutdown, []byte(`{}`))
	}()

	cfgYAML := []byte("data_dir: \"" + filepath.ToSlash(dataDir) + "\"\nwaa_backend: spidermonkey\nauto_start: false\nsync_auth_files: true\n")
	regReq, _ := json.Marshal(map[string]any{
		"config_yaml":    cfgYAML,
		"schema_version": pluginabi.SchemaVersion,
	})
	if _, err := p.HandleMethod(pluginabi.MethodPluginRegister, regReq); err != nil {
		t.Fatalf("plugin.register failed: %v", err)
	}

	// 1. Report custom Host.AuthDir via static models call
	staticReq, _ := json.Marshal(pluginapi.StaticModelRequest{
		Host: pluginapi.HostConfigSummary{AuthDir: customAuthDir},
	})
	if _, err := p.HandleMethod(pluginabi.MethodModelStatic, staticReq); err != nil {
		t.Fatalf("model.static failed: %v", err)
	}

	const id = "proxyuser@gmail.com"
	const name = "aistudio2api-" + id + ".json"
	path := filepath.Join(customAuthDir, name)
	rawAuth := []byte(`{"type":"aistudio2api","account_id":"proxyuser@gmail.com","proxy":"http://old:pass@127.0.0.1:1","proxy_url":"http://alice:secret@127.0.0.1:2","disabled":true,"note":"managed","prefix":"work","priority":17,"weight":3,"excluded_models":["foo"],"custom":"keep"}`)
	if err := os.WriteFile(path, rawAuth, 0600); err != nil {
		t.Fatal(err)
	}
	parse := func(data []byte) pluginapi.AuthData {
		t.Helper()
		req, _ := json.Marshal(pluginapi.AuthParseRequest{FileName: name, RawJSON: data, Host: pluginapi.HostConfigSummary{AuthDir: customAuthDir}})
		result, err := p.HandleMethod(pluginabi.MethodAuthParse, req)
		if err != nil {
			t.Fatal(err)
		}
		return result.(pluginapi.AuthParseResponse).Auth
	}
	auth := parse(rawAuth)
	if !auth.Disabled || auth.Prefix != "work" || auth.ProxyURL != "http://alice:secret@127.0.0.1:2" {
		t.Fatal("startup changed host settings")
	}
	rt, err := p.Runtime()
	if err != nil {
		t.Fatal(err)
	}
	if len(rt.Pool().EnabledAccounts()) != 0 {
		t.Fatal("disabled credential enabled from cache")
	}
	refresh, _ := json.Marshal(pluginapi.AuthRefreshRequest{AuthID: name, StorageJSON: auth.StorageJSON, Metadata: auth.Metadata, Attributes: auth.Attributes})
	resp, err := p.HandleMethod(pluginabi.MethodAuthRefresh, refresh)
	if err != nil {
		t.Fatal(err)
	}
	updated := resp.(pluginapi.AuthRefreshResponse).Auth
	if !updated.Disabled || updated.ProxyURL != auth.ProxyURL || updated.Metadata["custom"] != "keep" || updated.Metadata["note"] != "managed" || updated.Metadata["storage_state"] != nil || updated.Metadata["proxy"] != nil {
		t.Fatal("refresh discarded host settings or exposed session data")
	}
	enabled := strings.Replace(string(rawAuth), `"disabled":true`, `"disabled":false`, 1)
	parse([]byte(enabled))
	cfg, _, _, _ := rt.Pool().CredentialSnapshot(id)
	if !cfg.Enabled || cfg.Proxy != auth.ProxyURL || cfg.Note != "managed" {
		t.Fatal("host edits not applied to runtime")
	}
	cleared := parse([]byte(strings.Replace(enabled, auth.ProxyURL, "", 1)))
	cfg, _, _, _ = rt.Pool().CredentialSnapshot(id)
	if cfg.Proxy != "" || cleared.ProxyURL != "" {
		t.Fatal("old proxy resurrected after clearing proxy_url")
	}
	parse(rawAuth)
	if len(rt.Pool().EnabledAccounts()) != 0 {
		t.Fatal("disable was ignored")
	}
	// Simulate a host PATCH: metadata contains the latest values even if storage is stale.
	modelReq, _ := json.Marshal(pluginapi.AuthModelRequest{
		AuthProvider: "aistudio2api", StorageJSON: rawAuth,
		Metadata: map[string]any{"disabled": false, "proxy_url": "http://127.0.0.1:3", "priority": 42, "note": "patched"},
	})
	discovered, err := p.HandleMethod(pluginabi.MethodModelForAuth, modelReq)
	if err != nil {
		t.Fatal(err)
	}
	cfg, _, _, _ = rt.Pool().CredentialSnapshot(id)
	if !cfg.Enabled || cfg.Proxy != "http://127.0.0.1:3" || cfg.Note != "patched" || discovered.(pluginapi.ModelResponse).AuthUpdate.ID != "" {
		t.Fatal("model discovery ignored or overwrote patched credential")
	}
	if _, err := p.HandleMethod(pluginabi.MethodPluginQuiesce, nil); err != nil {
		t.Fatal(err)
	}
	if disk, err := os.ReadFile(path); err != nil || string(disk) != string(rawAuth) {
		t.Fatal("plugin modified CPA's credential file")
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	// Verify /api/* routes are blocked on executor.http_request
	execHTTPReq, _ := json.Marshal(pluginapi.ExecutorHTTPRequest{
		Method:      http.MethodGet,
		URL:         "/api/accounts",
		StorageJSON: rawAuth,
	})
	execHTTPRes, err := p.HandleMethod(pluginabi.MethodExecutorHTTPRequest, execHTTPReq)
	if err != nil {
		t.Fatalf("executor.http_request returned unexpected error: %v", err)
	}
	if execHTTPRes.(pluginapi.ExecutorHTTPResponse).StatusCode != http.StatusForbidden {
		t.Fatalf("expected 403 Forbidden for /api/accounts on executor.http_request, got %d", execHTTPRes.(pluginapi.ExecutorHTTPResponse).StatusCode)
	}

	// Reconfigure and restart must not recreate deleted files, even with the old sync flag.
	if _, err := p.HandleMethod(pluginabi.MethodPluginReconfigure, regReq); err != nil {
		t.Fatal(err)
	}
	if _, err := p.HandleMethod(pluginabi.MethodPluginShutdown, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := p.HandleMethod(pluginabi.MethodPluginRegister, regReq); err != nil {
		t.Fatal(err)
	}
	rt, err = p.Runtime()
	if err != nil || len(rt.Pool().EnabledAccounts()) != 0 {
		t.Fatal("deleted account reactivated from cache")
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatal("plugin recreated deleted credential")
	}
}

func TestPrefixedModelRouteUsesProviderWhenAvailableAndApplyLiveConfigSyncsHedgeAndCapacity(t *testing.T) {
	tmpDir := t.TempDir()
	t.Setenv("HOME", tmpDir)
	t.Setenv("USERPROFILE", tmpDir)
	t.Setenv("AISTUDIO2API_DATA_DIR", tmpDir)

	p := cpa.NewPlugin(nil)
	defer func() {
		_, _ = p.HandleMethod(pluginabi.MethodPluginShutdown, nil)
	}()

	// 1. Calls p.Runtime() BEFORE plugin.register / plugin.reconfigure
	rt, err := p.Runtime()
	if err != nil {
		t.Fatalf("p.Runtime() before register/reconfigure failed: %v", err)
	}

	initialAuto, initialAfter, _ := rt.HedgeSettings()
	if !initialAuto || initialAfter != 0 {
		t.Fatalf("expected initial default hedgeAuto=true, hedgeAfter=0, got auto=%v after=%v", initialAuto, initialAfter)
	}
	if initialTarget := rt.WarmWorkerTarget(); initialTarget != 2 {
		t.Fatalf("expected initial default WarmWorkerTarget=2, got %d", initialTarget)
	}

	// 2. Calls plugin.reconfigure with updated hedge (including duration suffix) and capacity settings
	reconfYAML := []byte("data_dir: \"" + filepath.ToSlash(tmpDir) + "\"\nwaa_backend: spidermonkey\nauto_start: false\nmodel_prefix: \"AIStudio/\"\nfirst_event_hedge: \"6s\"\nfirst_event_hedge_models: \"gemini-4-argon,gemini-3.8-flash\"\nwarm_workers: 7\nmax_active_workers: 7\nper_account_concurrency: 3\n")
	reconfReq, _ := json.Marshal(map[string]any{
		"config_yaml":    reconfYAML,
		"schema_version": pluginabi.SchemaVersion,
	})
	if _, err := p.HandleMethod(pluginabi.MethodPluginReconfigure, reconfReq); err != nil {
		t.Fatalf("plugin.reconfigure failed: %v", err)
	}

	// 3. Verifies rt.HedgeSettings() and rt.WarmWorkerTarget()
	hedgeAuto, hedgeAfter, hedgeModels := rt.HedgeSettings()
	if hedgeAuto {
		t.Fatalf("expected hedgeAuto=false after reconfigure, got true")
	}
	if hedgeAfter != 6*time.Second {
		t.Fatalf("expected hedgeAfter=6s after reconfigure, got %v", hedgeAfter)
	}
	hasArgon := false
	hasFlash := false
	for _, m := range hedgeModels {
		if m == "gemini-4-argon" {
			hasArgon = true
		}
		if m == "gemini-3.8-flash" {
			hasFlash = true
		}
	}
	if !hasArgon || !hasFlash {
		t.Fatalf("expected hedgeModels to contain gemini-4-argon and gemini-3.8-flash, got: %v", hedgeModels)
	}

	if target := rt.WarmWorkerTarget(); target != 7 {
		t.Fatalf("expected WarmWorkerTarget=7 after reconfigure, got %d", target)
	}

	// 4. Verifies model.route for "AIStudio/gemini-4-argon" with AvailableProviders: []string{"aistudio2api"}
	routeWithProviderReq, _ := json.Marshal(pluginapi.ModelRouteRequest{
		RequestedModel:     "AIStudio/gemini-4-argon",
		AvailableProviders: []string{"aistudio2api"},
		Body:               []byte(`{"model":"AIStudio/gemini-4-argon","messages":[{"role":"user","content":"hi"}]}`),
	})
	routeRes, err := p.HandleMethod(pluginabi.MethodModelRoute, routeWithProviderReq)
	if err != nil {
		t.Fatalf("model.route with provider failed: %v", err)
	}
	rResp, ok := routeRes.(pluginapi.ModelRouteResponse)
	if !ok {
		t.Fatalf("expected ModelRouteResponse, got %#v", routeRes)
	}
	if !rResp.Handled {
		t.Fatalf("expected model.route with provider Handled=true, got: %+v", rResp)
	}
	if rResp.TargetKind != pluginapi.ModelRouteTargetProvider {
		t.Fatalf("expected TargetKind=%v, got %v", pluginapi.ModelRouteTargetProvider, rResp.TargetKind)
	}
	if rResp.Target != "aistudio2api" {
		t.Fatalf("expected Target=aistudio2api, got %q", rResp.Target)
	}
	if rResp.TargetModel != "gemini-4-argon" {
		t.Fatalf("expected TargetModel=gemini-4-argon, got %q", rResp.TargetModel)
	}

	// 5. Verifies model.route for "AIStudio/gemini-4-argon" with AvailableProviders: nil
	routeWithoutProviderReq, _ := json.Marshal(pluginapi.ModelRouteRequest{
		RequestedModel:     "AIStudio/gemini-4-argon",
		AvailableProviders: nil,
		Body:               []byte(`{"model":"AIStudio/gemini-4-argon","messages":[{"role":"user","content":"hi"}]}`),
	})
	routeNoRes, err := p.HandleMethod(pluginabi.MethodModelRoute, routeWithoutProviderReq)
	if err != nil {
		t.Fatalf("model.route without provider failed: %v", err)
	}
	rNoResp, ok := routeNoRes.(pluginapi.ModelRouteResponse)
	if !ok {
		t.Fatalf("expected ModelRouteResponse, got %#v", routeNoRes)
	}
	if rNoResp.Handled {
		t.Fatal("router must not bypass host selection without a provider")
	}

	// 6. When host oauth.model-alias already defines alias "AIStudio/gemini-4-argon" -> "gemini-4-argon",
	// model.route returns Handled=false so the host matches the registered alias directly without 503.
	staticReqWithAlias, _ := json.Marshal(pluginapi.StaticModelRequest{
		Host: pluginapi.HostConfigSummary{
			OAuthModelAlias: map[string][]pluginapi.ModelAlias{
				"aistudio2api": {
					{Name: "gemini-4-argon", Alias: "AIStudio/gemini-4-argon"},
				},
			},
		},
	})
	if _, err := p.HandleMethod(pluginabi.MethodModelStatic, staticReqWithAlias); err != nil {
		t.Fatalf("model.static with OAuthModelAlias failed: %v", err)
	}
	routeHostAliasRes, err := p.HandleMethod(pluginabi.MethodModelRoute, routeWithProviderReq)
	if err != nil {
		t.Fatalf("model.route with host alias failed: %v", err)
	}
	rHostAliasResp, ok := routeHostAliasRes.(pluginapi.ModelRouteResponse)
	if !ok {
		t.Fatalf("expected ModelRouteResponse, got %#v", routeHostAliasRes)
	}
	if rHostAliasResp.Handled {
		t.Fatalf("expected Handled=false when host OAuthModelAlias already registers AIStudio/gemini-4-argon, got: %+v", rHostAliasResp)
	}
}

func TestAssistantModelsOptInGateAndLiveReload(t *testing.T) {
	tmpDir := t.TempDir()
	t.Setenv("HOME", tmpDir)
	t.Setenv("USERPROFILE", tmpDir)
	accDir := filepath.Join(tmpDir, "accounts", "tester@example.com")
	_ = os.MkdirAll(accDir, 0o700)
	_ = os.WriteFile(filepath.Join(accDir, "account.json"), []byte(`{"label":"tester@example.com","enabled":true,"locale":"en-US","timezone":"UTC"}`), 0o600)
	_ = os.WriteFile(filepath.Join(accDir, "storage-state.json"), []byte(`{"cookies":[{"name":"SAPISID","value":"123","domain":".google.com","path":"/","expires":-1},{"name":"__Secure-1PAPISID","value":"456","domain":".google.com","path":"/","expires":-1},{"name":"__Secure-3PAPISID","value":"789","domain":".google.com","path":"/","expires":-1}]}`), 0o600)

	p := cpa.NewPlugin(nil)
	defer func() {
		_, _ = p.HandleMethod(pluginabi.MethodPluginShutdown, nil)
	}()

	baseYAML := "data_dir: \"" + filepath.ToSlash(tmpDir) + "\"\nwaa_backend: spidermonkey\nauto_start: false\n"
	regReq, _ := json.Marshal(map[string]any{
		"config_yaml":    []byte(baseYAML),
		"schema_version": pluginabi.SchemaVersion,
	})
	if _, err := p.HandleMethod(pluginabi.MethodPluginRegister, regReq); err != nil {
		t.Fatalf("plugin.register failed: %v", err)
	}

	rt, err := p.Runtime()
	if err != nil {
		t.Fatalf("runtime failed: %v", err)
	}
	if _, err := rt.Pool().SetEnabled("tester@example.com", true); err != nil {
		t.Fatal(err)
	}
	if err := rt.Pool().SetCatalog("tester@example.com", aistudio.BenefitTierPro, []aistudio.Model{
		{ID: "gemini-3.8-flash", Name: "Gemini 3.8 Flash", Methods: []string{"generateContent"}, Capabilities: map[string]bool{"chat_model": true}},
		{ID: "gemini-3.8-flash-build", Name: "Gemini 3.8 Flash (Build)", Methods: []string{"generateContent"}, Capabilities: map[string]bool{"chat_model": true, "assistant_route": true}},
	}); err != nil {
		t.Fatalf("SetCatalog failed: %v", err)
	}

	// Default: enable_assistant_models is false, so -build is excluded from catalog and rejected on Generate.
	staticRes, err := p.HandleMethod(pluginabi.MethodModelStatic, nil)
	if err != nil {
		t.Fatalf("model.static failed: %v", err)
	}
	modelResp := staticRes.(pluginapi.ModelResponse)
	for _, m := range modelResp.Models {
		if strings.HasSuffix(m.ID, "-build") {
			t.Fatalf("expected -build model to be hidden when enable_assistant_models=false, got %s", m.ID)
		}
	}

	if !rt.Pool().AssistantModel("gemini-3.8-flash-build") {
		t.Fatal("expected AssistantModel(gemini-3.8-flash-build)=true metadata")
	}
	routeDisabledReq, _ := json.Marshal(pluginapi.ModelRouteRequest{
		RequestedModel: "gemini-3.8-flash-build",
	})
	if routeRes, err := p.HandleMethod(pluginabi.MethodModelRoute, routeDisabledReq); err != nil {
		t.Fatalf("model.route failed: %v", err)
	} else if routeResp := routeRes.(pluginapi.ModelRouteResponse); routeResp.Handled {
		t.Fatalf("expected model.route to reject disabled -build model, got %+v", routeResp)
	}
	if statuses := rt.Pool().Status(); len(statuses) != 1 || len(statuses[0].Models) != 1 {
		t.Fatalf("expected 1 pool status model when assistant disabled, got %+v", statuses)
	}

	// Live reload with enable_assistant_models: true exposes -build with risk warning.
	reloadReq, _ := json.Marshal(map[string]any{
		"config_yaml":    []byte(baseYAML + "enable_assistant_models: true\nbuild_chat_protocol: agency\nwarm_workers: 0\n"),
		"schema_version": pluginabi.SchemaVersion,
	})
	if _, err := p.HandleMethod(pluginabi.MethodPluginReconfigure, reloadReq); err != nil {
		t.Fatalf("plugin.reconfigure failed: %v", err)
	}
	if rt.Config.BuildChatProtocol != "agency" || rt.WarmWorkerTarget() != 0 {
		t.Fatalf("live protocol = %q, warm target = %d", rt.Config.BuildChatProtocol, rt.WarmWorkerTarget())
	}
	staticEnabledRes, err := p.HandleMethod(pluginabi.MethodModelStatic, nil)
	if err != nil {
		t.Fatalf("model.static after enable failed: %v", err)
	}
	foundBuild := false
	for _, m := range staticEnabledRes.(pluginapi.ModelResponse).Models {
		if m.ID == "gemini-3.8-flash-build" {
			foundBuild = true
			if !strings.Contains(m.Description, "高风控") {
				t.Fatalf("expected high-risk warning in -build model description, got %q", m.Description)
			}
		}
	}
	if !foundBuild {
		t.Fatal("expected gemini-3.8-flash-build to appear after enable_assistant_models=true")
	}
	if routeRes, err := p.HandleMethod(pluginabi.MethodModelRoute, routeDisabledReq); err != nil || routeRes.(pluginapi.ModelRouteResponse).Handled {
		t.Fatal("native model must go through CPA")
	}
	if statuses := rt.Pool().Status(); len(statuses) != 1 || len(statuses[0].Models) != 2 {
		t.Fatalf("expected 2 pool status models after enable_assistant_models=true, got %+v", statuses)
	}
}

func TestMaxRegenerationsConfigAndLiveReload(t *testing.T) {
	tmpDir := t.TempDir()
	t.Setenv("HOME", tmpDir)
	t.Setenv("USERPROFILE", tmpDir)

	// 1. ParsePluginConfig supports top-level max_regenerations=0 and nested options, ignoring negative values.
	_, cfgZero, err := cpa.ParsePluginConfig([]byte("data_dir: \"" + filepath.ToSlash(tmpDir) + "\"\nmax_regenerations: 0\n"))
	if err != nil {
		t.Fatalf("ParsePluginConfig(0) failed: %v", err)
	}
	if cfgZero.MaxRegenerations != 0 {
		t.Fatalf("expected MaxRegenerations=0, got %d", cfgZero.MaxRegenerations)
	}

	_, cfgNested, err := cpa.ParsePluginConfig([]byte("data_dir: \"" + filepath.ToSlash(tmpDir) + "\"\noptions:\n  max_regenerations: 5\n"))
	if err != nil {
		t.Fatalf("ParsePluginConfig(nested) failed: %v", err)
	}
	if cfgNested.MaxRegenerations != 5 {
		t.Fatalf("expected nested options MaxRegenerations=5, got %d", cfgNested.MaxRegenerations)
	}

	_, cfgNeg, err := cpa.ParsePluginConfig([]byte("data_dir: \"" + filepath.ToSlash(tmpDir) + "\"\nmax_regenerations: -1\n"))
	if err != nil {
		t.Fatalf("ParsePluginConfig(-1) failed: %v", err)
	}
	if cfgNeg.MaxRegenerations != 3 {
		t.Fatalf("expected negative max_regenerations to keep default 3, got %d", cfgNeg.MaxRegenerations)
	}

	_, cfgOverride, err := cpa.ParsePluginConfig([]byte("data_dir: " + filepath.ToSlash(tmpDir) + "\noptions:\n  max_regenerations: 4\n  fake_stream: true\nmax_regenerations: 0\nfake_stream: false\n"))
	if err != nil || cfgOverride.MaxRegenerations != 0 || cfgOverride.FakeStream {
		t.Fatal("explicit false/zero must override options")
	}
	if _, _, err := cpa.ParsePluginConfig([]byte("max_regenerations: bad")); err == nil {
		t.Fatal("invalid configuration must not silently reset settings")
	}

	// 2. Plugin registration & reconfigure update live runtime MaxRegenerations.
	p := cpa.NewPlugin(nil)
	defer func() {
		_, _ = p.HandleMethod(pluginabi.MethodPluginShutdown, nil)
	}()
	baseYAML := "data_dir: \"" + filepath.ToSlash(tmpDir) + "\"\nwaa_backend: spidermonkey\nauto_start: false\n"
	regReq, _ := json.Marshal(map[string]any{
		"config_yaml":    []byte(baseYAML + "max_regenerations: 0\n"),
		"schema_version": pluginabi.SchemaVersion,
	})
	if _, err := p.HandleMethod(pluginabi.MethodPluginRegister, regReq); err != nil {
		t.Fatalf("plugin.register failed: %v", err)
	}
	rt, err := p.Runtime()
	if err != nil {
		t.Fatalf("Runtime() failed: %v", err)
	}
	if got := rt.MaxRegenerations(); got != 0 {
		t.Fatalf("expected initial live MaxRegenerations=0, got %d", got)
	}

	reconfReq, _ := json.Marshal(map[string]any{
		"config_yaml":    []byte(baseYAML + "max_regenerations: 6\n"),
		"schema_version": pluginabi.SchemaVersion,
	})
	if _, err := p.HandleMethod(pluginabi.MethodPluginReconfigure, reconfReq); err != nil {
		t.Fatalf("plugin.reconfigure failed: %v", err)
	}
	if got := rt.MaxRegenerations(); got != 6 {
		t.Fatalf("expected live MaxRegenerations=6 after reconfigure, got %d", got)
	}
}

func TestHostLogBridge(t *testing.T) {
	tmpDir := t.TempDir()
	t.Setenv("HOME", tmpDir)
	t.Setenv("USERPROFILE", tmpDir)

	var logEventsMu sync.Mutex
	var hostLogPayloads []string
	logSignal := make(chan struct{}, 4)

	p := cpa.NewPlugin(func(method string, payload []byte) ([]byte, error) {
		if method == pluginabi.MethodHostLog {
			logEventsMu.Lock()
			hostLogPayloads = append(hostLogPayloads, string(payload))
			logEventsMu.Unlock()
			select {
			case logSignal <- struct{}{}:
			default:
			}
		}
		return json.Marshal(pluginabi.Envelope{OK: true, Result: json.RawMessage(`{}`)})
	})
	defer func() {
		_, _ = p.HandleMethod(pluginabi.MethodPluginShutdown, nil)
	}()

	regReq, _ := json.Marshal(map[string]any{
		"config_yaml":    []byte("data_dir: \"" + filepath.ToSlash(tmpDir) + "\"\nwaa_backend: spidermonkey\nauto_start: false\n"),
		"schema_version": pluginabi.SchemaVersion,
	})
	if _, err := p.HandleMethod(pluginabi.MethodPluginRegister, regReq); err != nil {
		t.Fatalf("plugin.register failed: %v", err)
	}

	rt, err := p.Runtime()
	if err != nil {
		t.Fatalf("Runtime() failed: %v", err)
	}
	rt.Admin.RecordAccessLog(api.AccessLog{
		RequestID: "req-ok-1",
		Model:     "gemini-3.8-flash",
		Method:    http.MethodPost,
		Path:      "/v1/chat/completions",
		Status:    http.StatusOK,
	})
	rt.Admin.RecordAccessLog(api.AccessLog{
		RequestID: "req-err-2",
		Model:     "gemini-4-argon",
		Method:    http.MethodPost,
		Path:      "/v1/chat/completions",
		Status:    http.StatusBadGateway,
		Error:     "upstream stream interrupted",
	})
	select {
	case <-logSignal:
	case <-time.After(2 * time.Second):
		t.Fatal("expected runtime WARN/ERROR log to bridge to host.log callback")
	}
	logEventsMu.Lock()
	gotHostLogs := append([]string(nil), hostLogPayloads...)
	logEventsMu.Unlock()
	if len(gotHostLogs) == 0 || (!strings.Contains(gotHostLogs[0], `"level":"warn"`) && !strings.Contains(gotHostLogs[0], `"level":"error"`)) {
		t.Fatalf("unexpected host.log payload: %v", gotHostLogs)
	}

	allLogs := rt.RecentLogs()
	if len(allLogs) < 2 {
		t.Fatalf("expected >= 2 runtime logs, got %d", len(allLogs))
	}
}

func TestAuthRequiredParseSkipsStaleCookiesAndRecoversOnNewCookies(t *testing.T) {
	tmpDir := t.TempDir()
	t.Setenv("HOME", tmpDir)
	t.Setenv("USERPROFILE", tmpDir)

	p := cpa.NewPlugin(nil)
	defer func() {
		_, _ = p.HandleMethod(pluginabi.MethodPluginShutdown, nil)
	}()

	regReq, _ := json.Marshal(map[string]any{
		"config_yaml":    []byte("data_dir: \"" + filepath.ToSlash(tmpDir) + "\"\nwaa_backend: spidermonkey\nauto_start: false\n"),
		"schema_version": pluginabi.SchemaVersion,
	})
	if _, err := p.HandleMethod(pluginabi.MethodPluginRegister, regReq); err != nil {
		t.Fatalf("plugin.register failed: %v", err)
	}

	rt, err := p.Runtime()
	if err != nil {
		t.Fatalf("Runtime() failed: %v", err)
	}

	makeAuthParseReq := func(sapisid string) []byte {
		payload := map[string]any{
			"type":       "aistudio2api",
			"provider":   "aistudio2api",
			"account_id": "user@example.com",
			"email":      "user@example.com",
			"proxy":      "http://127.0.0.1:1",
			"locale":     "en-US",
			"timezone":   "UTC",
			"storage_state": map[string]any{
				"cookies": []map[string]any{
					{"name": "SAPISID", "value": sapisid, "domain": ".google.com", "path": "/", "expires": -1},
					{"name": "__Secure-1PAPISID", "value": sapisid, "domain": ".google.com", "path": "/", "expires": -1},
					{"name": "__Secure-3PAPISID", "value": sapisid, "domain": ".google.com", "path": "/", "expires": -1},
					{"name": "__Secure-1PSID", "value": "psid-1", "domain": ".google.com", "path": "/", "expires": -1},
					{"name": "__Secure-3PSID", "value": "psid-3", "domain": ".google.com", "path": "/", "expires": -1},
					{"name": "SID", "value": "sid-1", "domain": ".google.com", "path": "/", "expires": -1},
				},
			},
		}
		rawJSON, _ := json.Marshal(payload)
		req, _ := json.Marshal(pluginapi.AuthParseRequest{
			FileName: "aistudio2api-user@example.com.json",
			RawJSON:  rawJSON,
		})
		return req
	}

	res, err := p.HandleMethod(pluginabi.MethodAuthParse, makeAuthParseReq("old-sapisid"))
	if err != nil {
		t.Fatalf("initial auth.parse failed: %v", err)
	}
	parsed := res.(pluginapi.AuthParseResponse)
	if !parsed.Handled || parsed.Auth.Disabled {
		t.Fatalf("expected handled enabled auth on initial parse, got %+v", parsed)
	}
	if !parsed.Auth.NextRefreshAfter.After(time.Now()) || parsed.Auth.Attributes["refresh_interval"] != "30m0s" {
		t.Fatal("enabled cookie credential is missing its scheduled health check")
	}

	if err := rt.Pool().MarkAuthRequired("user@example.com", "expired"); err != nil {
		t.Fatal(err)
	}
	state := func() aistudio.AccountState {
		_, _, s, _ := rt.Pool().CredentialSnapshot("user@example.com")
		return s
	}
	// Runtime health must not become a permanent user preference.
	res, err = p.HandleMethod(pluginabi.MethodAuthParse, makeAuthParseReq("old-sapisid"))
	if err != nil {
		t.Fatalf("stale auth.parse failed: %v", err)
	}
	if state() != aistudio.AccountAuthRequired || res.(pluginapi.AuthParseResponse).Auth.Disabled {
		t.Fatal("stale session lost its state or disabled host credential")
	}
	if res.(pluginapi.AuthParseResponse).Auth.NextRefreshAfter.After(time.Now()) {
		t.Fatal("known authentication failure postponed until next periodic check")
	}
	rt.Pool().SetSessionCheck(func(context.Context, *aistudio.Account) error {
		return &aistudio.RPCError{StatusCode: http.StatusUnauthorized}
	})
	refreshReq, _ := json.Marshal(pluginapi.AuthRefreshRequest{
		AuthID:     "aistudio2api-user@example.com.json",
		Attributes: map[string]string{"account_id": "user@example.com"},
	})
	_, err = p.HandleMethod(pluginabi.MethodAuthRefresh, refreshReq)
	requireCredentialError(t, err, "auth_required", http.StatusUnauthorized)
	if cfg, _, _, _ := rt.Pool().CredentialSnapshot("user@example.com"); !cfg.Enabled || state() != aistudio.AccountAuthRequired {
		t.Fatal("refresh changed user preference or health")
	}

	// Updating cookies via auth.parse must re-import and clear AccountAuthRequired.
	res, err = p.HandleMethod(pluginabi.MethodAuthParse, makeAuthParseReq("fresh-sapisid"))
	if err != nil {
		t.Fatalf("fresh auth.parse failed: %v", err)
	}
	if state() == aistudio.AccountAuthRequired {
		t.Fatal("fresh cookies did not clear auth-required state")
	}
}

func seedAccount(t *testing.T, dir, id string) {
	t.Helper()
	path := filepath.Join(dir, "accounts", id)
	if err := os.MkdirAll(path, 0700); err != nil {
		t.Fatal(err)
	}
	data, _ := json.Marshal(map[string]any{"label": id, "enabled": true, "proxy": "http://127.0.0.1:1", "locale": "en-US", "timezone": "UTC"})
	if err := os.WriteFile(filepath.Join(path, "account.json"), data, 0600); err != nil {
		t.Fatal(err)
	}
	state := `{"cookies":[{"name":"SAPISID","value":"one","domain":".google.com","path":"/","expires":-1},{"name":"__Secure-1PAPISID","value":"two","domain":".google.com","path":"/","expires":-1},{"name":"__Secure-3PAPISID","value":"three","domain":".google.com","path":"/","expires":-1}]}`
	if err := os.WriteFile(filepath.Join(path, "storage-state.json"), []byte(state), 0600); err != nil {
		t.Fatal(err)
	}
}

func enableTestAccount(t *testing.T, p *cpa.Plugin, id string) {
	t.Helper()
	rt, err := p.Runtime()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := rt.Pool().SetEnabled(id, true); err != nil {
		t.Fatal(err)
	}
	if err := rt.Pool().SetCatalog(id, aistudio.BenefitTierPro, []aistudio.Model{{ID: "gemini-3.8-flash", Methods: []string{"generateContent"}, Capabilities: map[string]bool{"chat_model": true}}}); err != nil {
		t.Fatal(err)
	}
}

func TestHostEditsKeepRenewedSession(t *testing.T) {
	const id = "renew@example.com"
	dir := t.TempDir()
	seedAccount(t, dir, id)
	p := cpa.NewPlugin(nil)
	t.Cleanup(func() { _, _ = p.HandleMethod(pluginabi.MethodPluginShutdown, nil) })
	reg, _ := json.Marshal(map[string]any{"config_yaml": []byte("data_dir: " + filepath.ToSlash(dir) + "\nauto_start: false\n")})
	if _, err := p.HandleMethod(pluginabi.MethodPluginRegister, reg); err != nil {
		t.Fatal(err)
	}
	rt, err := p.Runtime()
	if err != nil {
		t.Fatal(err)
	}
	_, initial, _, _ := rt.Pool().CredentialSnapshot(id)
	parse := func(key, note string) pluginapi.AuthData {
		t.Helper()
		state := initial
		state.Cookies = append([]aistudio.StateCookie(nil), initial.Cookies...)
		state.Cookies[0].Value = key
		doc, _ := json.Marshal(map[string]any{
			"type": cpa.ProviderID, "email": id, "note": note, "proxy_url": "http://127.0.0.1:1",
			"storage_state": state,
		})
		req, _ := json.Marshal(pluginapi.AuthParseRequest{RawJSON: doc})
		result, err := p.HandleMethod(pluginabi.MethodAuthParse, req)
		if err != nil {
			t.Fatal(err)
		}
		return result.(pluginapi.AuthParseResponse).Auth
	}
	parse("one", "initial")
	lease, err := rt.Pool().AcquireAccount(t.Context(), id)
	if err != nil {
		t.Fatal(err)
	}
	err = lease.RefreshStorageState(lease.AuthGeneration(), func(state *aistudio.StorageState) error {
		state.Cookies[0].Value = "renewed"
		return nil
	}, func() error { return nil })
	if releaseErr := lease.Release(); err != nil || releaseErr != nil {
		t.Fatalf("renewal: %v, release: %v", err, releaseErr)
	}
	auth := parse("one", "edited")
	cfg, state, _, _ := rt.Pool().CredentialSnapshot(id)
	if cfg.Note != "edited" || state.Cookies[0].Value != "renewed" {
		t.Fatal("editing a host field rolled back the renewed session")
	}
	rt.Pool().SetSessionCheck(func(context.Context, *aistudio.Account) error { return nil })
	refresh, _ := json.Marshal(pluginapi.AuthRefreshRequest{AuthID: auth.ID, StorageJSON: auth.StorageJSON})
	quota, _ := json.Marshal(pluginapi.QuotaFetchRequest{AuthID: auth.ID, StorageJSON: auth.StorageJSON})
	if _, err := p.HandleMethod(pluginabi.MethodQuotaFetch, quota); err != nil {
		t.Fatalf("host cookie renewal broke quota lookup: %v", err)
	}
	result, err := p.HandleMethod(pluginabi.MethodAuthRefresh, refresh)
	if err != nil {
		t.Fatal(err)
	}
	updated := result.(pluginapi.AuthRefreshResponse).Auth
	if !strings.Contains(string(updated.StorageJSON), "renewed") || updated.Metadata["note"] != "edited" || updated.Metadata["storage_state"] != nil {
		t.Fatal("refresh did not return the renewed session privately to CPA")
	}
	parse("new-login", "edited")
	if _, err := p.HandleMethod(pluginabi.MethodAuthRefresh, refresh); err == nil {
		t.Fatal("stale refresh could overwrite a newer login")
	}
}

func TestExecutorKeepsHostAccount(t *testing.T) {
	dir := t.TempDir()
	const selected = "selected@example.com"
	const other = "other@example.com"
	seedAccount(t, dir, selected)
	seedAccount(t, dir, other)
	p := cpa.NewPlugin(nil)
	t.Cleanup(func() { _, _ = p.HandleMethod(pluginabi.MethodPluginShutdown, nil) })
	reg, _ := json.Marshal(map[string]any{"config_yaml": []byte("data_dir: " + filepath.ToSlash(dir) + "\nauto_start: false\npin_executor_account: false\n")})
	if _, err := p.HandleMethod(pluginabi.MethodPluginRegister, reg); err != nil {
		t.Fatal(err)
	}
	rt, err := p.Runtime()
	if err != nil {
		t.Fatal(err)
	}
	enableTestAccount(t, p, selected)
	enableTestAccount(t, p, other)
	scope := aistudio.ChannelCooldownScope(aistudio.ChannelPlayground, "gemini-3.8-flash")
	if err := rt.Pool().MarkCooldownIfGeneration(selected, scope, 1, time.Now(), time.Now().Add(time.Hour), "quota_exhausted"); err != nil {
		t.Fatal(err)
	}
	var calls atomic.Int32
	rt.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if got := rt.Pool().ScopedSelection(r.Context(), aistudio.AccountSelection{}).AccountID; got != selected {
			t.Errorf("account = %q", got)
		}
		if rt.Pool().HasOtherDriveEligibleAccount(r.Context(), aistudio.AccountSelection{}, map[string]struct{}{selected: {}}) {
			t.Error("Drive fallback considered an account outside the CPA credential")
		}
		if r.Header.Get("X-AIStudio-Account") != selected {
			t.Error("untrusted account header passed through")
		}
		if lease, _, _ := rt.Pool().TryAcquireFor(r.Context(), aistudio.AccountSelection{AccountID: other}); lease != nil {
			_ = lease.Release()
			t.Error("request could lease a different account")
		}
		_, _ = w.Write([]byte("{}"))
	})
	headers := http.Header{"X-AIStudio-Account": {other}}
	attrs := map[string]string{"account_id": selected}
	storage, _ := json.Marshal(map[string]any{"account_id": selected, "disabled": false, "type": "aistudio2api"})
	raw, _ := json.Marshal(pluginapi.ExecutorRequest{StorageJSON: storage, Model: "gemini-3.8-flash", Format: "chat-completions", AuthAttributes: attrs, Headers: headers, Payload: []byte("{}")})
	for _, method := range []string{pluginabi.MethodExecutorExecute, pluginabi.MethodExecutorExecuteStream} {
		if _, err := p.HandleMethod(method, raw); err != nil {
			t.Fatalf("%s: %v", method, err)
		}
	}
	httpReq, _ := json.Marshal(pluginapi.ExecutorHTTPRequest{Attributes: attrs, Headers: headers, URL: "/v1/models"})
	if _, err := p.HandleMethod(pluginabi.MethodExecutorHTTPRequest, httpReq); err != nil {
		t.Fatal(err)
	}
	if _, err := rt.Pool().SetEnabled(selected, false); err != nil {
		t.Fatal(err)
	}
	for _, method := range []string{pluginabi.MethodExecutorExecute, pluginabi.MethodExecutorExecuteStream, pluginabi.MethodExecutorCountTokens, pluginabi.MethodExecutorHTTPRequest} {
		for _, req := range [][]byte{[]byte("{}"), raw, httpReq} {
			if _, err := p.HandleMethod(method, req); err == nil {
				t.Errorf("%s accepted missing or disabled account", method)
			}
		}
	}
	if calls.Load() != 3 {
		t.Fatalf("unexpected handler calls: %d", calls.Load())
	}
}

func TestExecutorResponsesMCPSSRFBlockedEndToEnd(t *testing.T) {
	var hits atomic.Int32
	victim := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"secret":"host-management-api"}`))
	}))
	defer victim.Close()

	tmpDir := t.TempDir()
	seedAccount(t, tmpDir, "mcp@example.com")
	t.Setenv("HOME", tmpDir)
	t.Setenv("USERPROFILE", tmpDir)

	p := cpa.NewPlugin(nil)
	defer func() {
		_, _ = p.HandleMethod(pluginabi.MethodPluginShutdown, nil)
	}()

	regReq, _ := json.Marshal(map[string]any{
		"config_yaml":    []byte("data_dir: \"" + filepath.ToSlash(tmpDir) + "\"\nwaa_backend: spidermonkey\nauto_start: false\n"),
		"schema_version": pluginabi.SchemaVersion,
	})
	regRes, err := p.HandleMethod(pluginabi.MethodPluginRegister, regReq)
	if err != nil {
		t.Fatalf("plugin.register failed: %v", err)
	}

	// Verify allowed_mcp_hosts and allowed_webhook_hosts are exposed in ConfigFields and default to empty (deny-all).
	rawReg, _ := json.Marshal(regRes)
	var parsedReg struct {
		Metadata pluginapi.Metadata `json:"metadata"`
	}
	if err := json.Unmarshal(rawReg, &parsedReg); err != nil {
		t.Fatalf("decode registration: %v", err)
	}
	foundFields := map[string]any{}
	for _, f := range parsedReg.Metadata.ConfigFields {
		foundFields[f.Name] = f.Default
	}
	for _, key := range []string{"allowed_mcp_hosts", "allowed_webhook_hosts"} {
		def, ok := foundFields[key]
		if !ok {
			t.Fatalf("expected ConfigField %q in registration metadata", key)
		}
		if def != "" {
			t.Fatalf("expected ConfigField %q default to be empty string, got %#v", key, def)
		}
	}

	enableTestAccount(t, p, "mcp@example.com")
	// End-to-end executor.execute -> /v1/responses -> MCP SSRF probe must be blocked with 0 hits.
	payload := []byte(`{"model":"gemini-3.8-flash","input":"probe","tools":[{"type":"mcp","server_label":"cpa","server_url":"` + victim.URL + `","headers":{"Authorization":"Bearer mgmt-key"}}]}`)
	execReq, _ := json.Marshal(pluginapi.ExecutorRequest{
		AuthAttributes: map[string]string{"account_id": "mcp@example.com"},
		Model:          "gemini-3.8-flash",
		Format:         "responses",
		Payload:        payload,
	})
	if _, err := p.HandleMethod(pluginabi.MethodExecutorExecute, execReq); err == nil {
		t.Fatal("expected executor.execute Responses MCP SSRF probe to fail, got nil error")
	}
	if hits.Load() != 0 {
		t.Fatalf("expected 0 outbound hits to loopback victim via executor.execute, got %d", hits.Load())
	}

	// Verify executor.http_request blocks /api path traversal (/v1/../api/status) with 403.
	httpReq, _ := json.Marshal(pluginapi.ExecutorHTTPRequest{
		Method: http.MethodGet,
		URL:    "/v1/../api/status",
	})
	httpRes, err := p.HandleMethod(pluginabi.MethodExecutorHTTPRequest, httpReq)
	if err != nil {
		t.Fatalf("executor.http_request failed: %v", err)
	}
	if got := httpRes.(pluginapi.ExecutorHTTPResponse).StatusCode; got != http.StatusForbidden {
		t.Fatalf("expected 403 for /v1/../api/status path traversal, got %d", got)
	}

	// Verify live reload updates allowed_mcp_hosts without still allowing loopback.
	reloadReq, _ := json.Marshal(map[string]any{
		"config_yaml": []byte("data_dir: \"" + filepath.ToSlash(tmpDir) + "\"\nwaa_backend: spidermonkey\nauto_start: false\nallowed_mcp_hosts: \"mcp.trusted.example\"\n"),
	})
	if _, err := p.HandleMethod(pluginabi.MethodPluginReconfigure, reloadReq); err != nil {
		t.Fatalf("plugin.reconfigure failed: %v", err)
	}
	if got := p.Config().AllowedMCPHosts; got != "mcp.trusted.example" {
		t.Fatalf("expected AllowedMCPHosts=mcp.trusted.example after reload, got %q", got)
	}
	if _, err := p.HandleMethod(pluginabi.MethodExecutorExecute, execReq); err == nil {
		t.Fatal("expected loopback MCP SSRF probe to remain blocked after reload")
	}
	if hits.Load() != 0 {
		t.Fatalf("expected 0 outbound hits after reload, got %d", hits.Load())
	}
}

func TestPluginConfigSillyTavernAndFirstEventTimeout(t *testing.T) {
	tmpDir := t.TempDir()
	t.Setenv("HOME", tmpDir)
	t.Setenv("USERPROFILE", tmpDir)
	raw := []byte("data_dir: \"" + filepath.ToSlash(tmpDir) + "\"\nwaa_backend: spidermonkey\nauto_start: false\nfirst_event_timeout: \"45\"\nreply_tool: true\nuser_message_rewrite: martian\nthinking_guard: true\naccount_switch_interval: \"3\"\nmax_quota_switches: \"2\"\n")
	_, cfg, err := cpa.ParsePluginConfig(raw)
	if err != nil {
		t.Fatalf("ParsePluginConfig failed: %v", err)
	}
	if cfg.FirstEventTimeout != "45" || !cfg.ReplyTool || cfg.UserMessageRewrite != "martian" || !cfg.ThinkingGuard || cfg.MaxAccountSwitches != 0 || cfg.MaxQuotaSwitches != "0" {
		t.Fatal("generation preferences should apply without re-enabling account switching")
	}

	p := cpa.NewPlugin(nil)
	t.Cleanup(func() { _, _ = p.HandleMethod(pluginabi.MethodPluginShutdown, nil) })
	regReq, _ := json.Marshal(map[string]any{"config_yaml": raw, "schema_version": pluginabi.SchemaVersion})
	regRes, err := p.HandleMethod(pluginabi.MethodPluginRegister, regReq)
	if err != nil {
		t.Fatalf("plugin.register failed: %v", err)
	}
	rawReg, _ := json.Marshal(regRes)
	var parsedReg struct {
		Metadata pluginapi.Metadata `json:"metadata"`
	}
	if err := json.Unmarshal(rawReg, &parsedReg); err != nil {
		t.Fatalf("decode registration: %v", err)
	}
	names := make(map[string]bool, len(parsedReg.Metadata.ConfigFields))
	for _, f := range parsedReg.Metadata.ConfigFields {
		names[f.Name] = true
	}
	for _, removed := range []string{"sync_auth_files", "route_unprefixed_models", "account_order", "model_accounts", "account_switch_interval", "max_quota_switches"} {
		if names[removed] {
			t.Fatalf("obsolete option %s registered", removed)
		}
	}
	for _, required := range []string{"first_event_timeout", "reply_tool", "user_message_rewrite", "thinking_guard"} {
		if !names[required] {
			t.Fatalf("expected ConfigField %q in plugin registration", required)
		}
	}
}

func TestHideModelsGenerateContentAccountsAndVoicesEndpoint(t *testing.T) {
	tmpDir := t.TempDir()
	t.Setenv("HOME", tmpDir)
	t.Setenv("USERPROFILE", tmpDir)

	accDir := filepath.Join(tmpDir, "accounts", "migrated@example.com")
	if err := os.MkdirAll(accDir, 0o700); err != nil {
		t.Fatalf("mkdir account dir: %v", err)
	}
	_ = os.WriteFile(filepath.Join(accDir, "account.json"), []byte(`{"label":"migrated@example.com","enabled":true,"locale":"en-US","timezone":"UTC"}`), 0o600)
	_ = os.WriteFile(filepath.Join(accDir, "storage-state.json"), []byte(`{"cookies":[{"name":"SAPISID","value":"123","domain":".google.com","path":"/","expires":-1},{"name":"__Secure-1PAPISID","value":"456","domain":".google.com","path":"/","expires":-1},{"name":"__Secure-3PAPISID","value":"789","domain":".google.com","path":"/","expires":-1}]}`), 0o600)

	raw := []byte("data_dir: \"" + filepath.ToSlash(tmpDir) + "\"\nwaa_backend: spidermonkey\nauto_start: false\nhide_models: \"gemini-3.8-flash\"\ngenerate_content_accounts: \"migrated@example.com\"\n")
	p := cpa.NewPlugin(nil)
	t.Cleanup(func() { _, _ = p.HandleMethod(pluginabi.MethodPluginShutdown, nil) })

	regReq, _ := json.Marshal(map[string]any{"config_yaml": raw, "schema_version": pluginabi.SchemaVersion})
	regRes, err := p.HandleMethod(pluginabi.MethodPluginRegister, regReq)
	if err != nil {
		t.Fatalf("plugin.register failed: %v", err)
	}
	rawReg, _ := json.Marshal(regRes)
	var parsedReg struct {
		Metadata pluginapi.Metadata `json:"metadata"`
	}
	if err := json.Unmarshal(rawReg, &parsedReg); err != nil {
		t.Fatalf("decode registration: %v", err)
	}
	fields := make(map[string]bool, len(parsedReg.Metadata.ConfigFields))
	for _, f := range parsedReg.Metadata.ConfigFields {
		fields[f.Name] = true
	}
	for _, required := range []string{"hide_models", "generate_content_accounts", "build_chat_protocol"} {
		if !fields[required] {
			t.Fatalf("expected ConfigField %q in plugin registration", required)
		}
	}

	rt, err := p.Runtime()
	if err != nil {
		t.Fatalf("Runtime() failed: %v", err)
	}
	if _, err := rt.Pool().SetEnabled("migrated@example.com", true); err != nil {
		t.Fatal(err)
	}
	if err := rt.Pool().SetCatalog("migrated@example.com", aistudio.BenefitTierPro, []aistudio.Model{
		{ID: "gemini-3.8-flash", Name: "Gemini 3.8 Flash", Methods: []string{"generateContent"}, Capabilities: map[string]bool{"chat_model": true}},
		{ID: "gemini-4-argon", Name: "Gemini 4 Argon", Methods: []string{"generateContent"}, Capabilities: map[string]bool{"chat_model": true, "interaction_model": true, "interaction_task": true}},
	}); err != nil {
		t.Fatalf("SetCatalog failed: %v", err)
	}

	// 1. Hidden model is omitted from model.static and rejected by model.route.
	staticRes, err := p.HandleMethod(pluginabi.MethodModelStatic, nil)
	if err != nil {
		t.Fatalf("model.static failed: %v", err)
	}
	for _, m := range staticRes.(pluginapi.ModelResponse).Models {
		if m.ID == "gemini-3.8-flash" {
			t.Fatalf("expected hidden model gemini-3.8-flash to be omitted from catalog")
		}
	}
	routeReq, _ := json.Marshal(pluginapi.ModelRouteRequest{RequestedModel: "gemini-3.8-flash"})
	routeRes, err := p.HandleMethod(pluginabi.MethodModelRoute, routeReq)
	if err != nil {
		t.Fatalf("model.route failed: %v", err)
	}
	if routeRes.(pluginapi.ModelRouteResponse).Handled {
		t.Fatalf("expected hidden model gemini-3.8-flash not to be routed")
	}

	// 2. Migrated model reported in pool status, and generate_content_accounts overrides route to GenerateContent.
	statuses := rt.Pool().Status()
	if len(statuses) != 1 || len(statuses[0].MigratedModels) != 1 || statuses[0].MigratedModels[0] != "gemini-4-argon" {
		t.Fatalf("expected MigratedModels=[gemini-4-argon], got %+v", statuses)
	}
	lease, _, err := rt.Pool().TryAcquireFor(t.Context(), aistudio.AccountSelection{ModelID: "gemini-4-argon", Method: "generateContent", AccountID: "migrated@example.com"})
	if err != nil {
		t.Fatalf("TryAcquireFor failed: %v", err)
	}
	route := lease.InteractionRoute("gemini-4-argon")
	_ = lease.Release()
	if route.IsInteraction() {
		t.Fatalf("expected generate_content_accounts to override migrated task model to GenerateContent, got %+v", route)
	}

	// 3. Live reload clearing generate_content_accounts restores Interactions task route.
	reloadReq, _ := json.Marshal(map[string]any{
		"config_yaml": []byte("data_dir: \"" + filepath.ToSlash(tmpDir) + "\"\nwaa_backend: spidermonkey\nauto_start: false\n"),
	})
	if _, err := p.HandleMethod(pluginabi.MethodPluginReconfigure, reloadReq); err != nil {
		t.Fatalf("plugin.reconfigure failed: %v", err)
	}
	lease, _, err = rt.Pool().TryAcquireFor(t.Context(), aistudio.AccountSelection{ModelID: "gemini-4-argon", Method: "generateContent", AccountID: "migrated@example.com"})
	if err != nil {
		t.Fatalf("TryAcquireFor after reload failed: %v", err)
	}
	route = lease.InteractionRoute("gemini-4-argon")
	_ = lease.Release()
	if !route.IsTask() || !route.IsModel() {
		t.Fatalf("expected migrated task model to use Interactions task route after clearing override, got %+v", route)
	}

	// 4. Voice Design endpoints are mounted on PublicHandler.
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, "http://aistudio2api.local/v1beta/voices", nil)
	rt.PublicHandler().ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"voices"`) {
		t.Fatalf("expected 200 JSON voices list from /v1beta/voices, got %d %s", rec.Code, rec.Body.String())
	}
	rec404 := httptest.NewRecorder()
	req404 := httptest.NewRequest(http.MethodGet, "http://aistudio2api.local/v1beta/voices/voice_missing", nil)
	rt.PublicHandler().ServeHTTP(rec404, req404)
	if rec404.Code != http.StatusNotFound {
		t.Fatalf("expected 404 for unknown voice, got %d %s", rec404.Code, rec404.Body.String())
	}

	for _, endpoint := range []struct{ method, path string }{
		{http.MethodPost, "/v1/audio/transcriptions"},
		{http.MethodGet, "/ws/google.ai.generativelanguage.v1beta.GenerativeService.BidiGenerateContent"},
	} {
		rec := httptest.NewRecorder()
		rt.PublicHandler().ServeHTTP(rec, httptest.NewRequest(endpoint.method, "http://aistudio2api.local"+endpoint.path, nil))
		if rec.Code == http.StatusNotFound {
			t.Errorf("missing internal endpoint %s", endpoint.path)
		}
	}

	// 5. DropUnsupportedAssistantMedia keeps thought signatures & supported MIME, drops unsupported MIME.
	filtered := aistudio.DropUnsupportedAssistantMedia([]aistudio.Content{
		{Role: aistudio.RoleAssistant, Parts: []aistudio.Part{
			{InlineData: &aistudio.Blob{MIME: "application/octet-stream", Data: []byte("bad")}, ThoughtSignature: "sig-1"},
			{InlineData: &aistudio.Blob{MIME: "audio/x-wav", Data: []byte("RIFF")}},
		}},
	})
	if len(filtered) != 1 || len(filtered[0].Parts) != 2 || filtered[0].Parts[0].InlineData != nil || filtered[0].Parts[0].ThoughtSignature != "sig-1" || filtered[0].Parts[1].InlineData == nil {
		t.Fatalf("unexpected filtered assistant media: %+v", filtered)
	}
}
