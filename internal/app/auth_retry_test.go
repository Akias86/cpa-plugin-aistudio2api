package app

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Mag1cFall/AIStudio2API/internal/aistudio"
	"github.com/Mag1cFall/AIStudio2API/internal/api"
	"github.com/Mag1cFall/AIStudio2API/internal/camoufoxnative"
	"github.com/Mag1cFall/AIStudio2API/internal/config"
)

type verificationCatalog struct {
	modelCatalogService
	probe func(context.Context, string, bool) error
}

func (c verificationCatalog) RefreshAccountState(ctx context.Context, id string, wait bool) (aistudio.AccountRefresh, error) {
	return aistudio.AccountRefresh{}, c.probe(ctx, id, wait)
}

func TestAuthRefreshSharesVerificationAndKeepsInconclusiveBlock(t *testing.T) {
	cfg := config.Default()
	cfg.AuthStates, cfg.AutoStart, cfg.Proxy = t.TempDir(), false, "http://127.0.0.1:1"
	cfg.WAABackend = config.WAABackendSpiderMonkey
	const id = "verify@example.com"
	ac := aistudio.DefaultAccountConfig(id)
	ac.Locale, ac.Timezone = "en-US", "UTC"
	state, err := aistudio.ParseCookieText("SAPISID=one; __Secure-1PAPISID=two; __Secure-3PAPISID=three; __Secure-1PSID=four")
	if err != nil {
		t.Fatal(err)
	}
	_, publish, err := aistudio.NewAccountStore(cfg.AuthStates).Create(ac, state)
	if err != nil {
		t.Fatal(err)
	}
	if err := publish.Release(); err != nil {
		t.Fatal(err)
	}
	rt, err := NewPluginRuntime(t.Context(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer rt.Close()
	pool := rt.Pool()
	if _, err := pool.SetEnabled(id, true); err != nil {
		t.Fatal(err)
	}
	if err := pool.MarkRestricted(id, &camoufoxnative.AccessDenial{
		Err: camoufoxnative.ErrAccountVerification, URL: camoufoxnative.AccountVerificationURL,
	}); err != nil {
		t.Fatal(err)
	}
	var probes, logins atomic.Int32
	started, resume := make(chan struct{}), make(chan struct{})
	pool.SetSessionCheck(func(context.Context, *aistudio.Account) error { logins.Add(1); return nil })
	service := rt.Manager.current.service.(*trackedService)
	original := service.catalog
	defer func() { service.catalog = original }()
	service.catalog = verificationCatalog{original, func(ctx context.Context, got string, wait bool) error {
		if got != id || !wait {
			t.Errorf("incorrect verification scope: id=%s wait=%v", got, wait)
		}
		if probes.Add(1) == 1 {
			close(started)
		}
		select {
		case <-resume:
			return aistudio.ErrVerificationModelUnavailable
		case <-ctx.Done():
			return ctx.Err()
		}
	}}
	defer service.state.Store(service.state.Load())
	service.state.Store(serviceRunning)
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	result := make(chan error, 1)
	go func() { result <- rt.RefreshCredential(ctx, id) }()
	select {
	case <-started:
	case err := <-result:
		t.Fatalf("skipped verification: %v", err)
	case <-ctx.Done():
		t.Fatal("probe did not start")
	}
	short, stop := context.WithTimeout(ctx, 30*time.Millisecond)
	defer stop()
	err = rt.RefreshCredential(short, id)
	close(resume)
	first := <-result
	if !errors.Is(err, context.DeadlineExceeded) || first != nil || probes.Load() != 1 || logins.Load() != 1 || !pool.VerificationRequired(id) {
		t.Fatalf("first=%v second=%v probes=%d logins=%d pending=%v", first, err, probes.Load(), logins.Load(), pool.VerificationRequired(id))
	}
}

type expiredCatalog struct {
	modelCatalogService
}

func (c expiredCatalog) RefreshAccountModels(ctx context.Context, id string, reload bool) ([]aistudio.Model, error) {
	if id == "user@example.com" && reload {
		return nil, camoufoxnative.ErrAuthenticationRequired
	}
	return c.CachedModels(), nil
}

func (expiredCatalog) CachedModels() []aistudio.Model {
	return []aistudio.Model{{ID: "cached-model", Methods: []string{"generateContent"}}}
}

func TestAuthRefreshRunningServiceDoesNotTrustCachedModels(t *testing.T) {
	cfg := config.Default()
	cfg.AuthStates, cfg.AutoStart, cfg.Proxy = t.TempDir(), false, "http://127.0.0.1:1"
	cfg.WAABackend = config.WAABackendSpiderMonkey
	rt, err := NewPluginRuntime(t.Context(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer rt.Close()
	service := rt.Manager.current.service.(*trackedService)
	previous := service.catalog
	service.catalog = expiredCatalog{previous}
	defer func() { service.catalog = previous }()
	defer service.state.Store(service.state.Load())
	service.state.Store(serviceRunning)
	if err := rt.RefreshCredential(t.Context(), "user@example.com"); !errors.Is(err, camoufoxnative.ErrAuthenticationRequired) {
		t.Fatalf("cached catalog masked expired login: %v", err)
	}
}

type browserLoginResult struct{ aistudio.IsolatedLoginResult }

func (r browserLoginResult) Login(context.Context, aistudio.IsolatedLoginRequest) (aistudio.IsolatedLoginResult, error) {
	return r.IsolatedLoginResult, nil
}

func TestBrowserReloginAfterAuthRequired(t *testing.T) {
	cfg := config.Default()
	cfg.AuthStates, cfg.AutoStart, cfg.Proxy = t.TempDir(), false, "http://127.0.0.1:1"
	cfg.WAABackend = config.WAABackendSpiderMonkey
	rt, err := NewPluginRuntime(t.Context(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer rt.Close()
	const id = "user@example.com"
	admin := rt.Manager.currentAdmin().(*runtimeAdmin)
	for _, v := range []string{"old", "fresh"} {
		state, err := aistudio.ParseCookieText("SAPISID=" + v + "; __Secure-1PAPISID=two; __Secure-3PAPISID=three; __Secure-1PSID=four")
		if err != nil {
			t.Fatal(err)
		}
		admin.login = browserLoginResult{aistudio.IsolatedLoginResult{Email: id, StorageState: state}}
		if _, err := admin.CreateAccount(t.Context(), api.AccountCreateInput{Locale: "en-US", Timezone: "UTC"}, nil); err != nil {
			t.Fatal(err)
		}
		if v == "old" {
			if err := rt.Pool().MarkAuthRequired(id, "expired"); err != nil {
				t.Fatal(err)
			}
		}
	}
	_, session, status, found := rt.Pool().CredentialSnapshot(id)
	value, _ := session.CookieValue("SAPISID", "https://aistudio.google.com", time.Time{})
	if !found || status == aistudio.AccountAuthRequired || value != "fresh" || len(rt.Pool().Status()) != 1 {
		t.Fatal("login did not replace the expired session")
	}
}

// TestAuthRefreshKeepsAccountSource 验证没有 OAuth 续签材料的账户不可续签且认证状态原样保留，重新登录以新登录结果为准
func TestAuthRefreshKeepsAccountSource(t *testing.T) {
	directory := t.TempDir()
	storage := filepath.Join(directory, "storage-state.json")
	state := `{"cookies":[{"name":"SAPISID","value":"old","domain":".google.com","path":"/","secure":true,"sameSite":"Lax"}],"origins":[]}`
	if err := os.WriteFile(storage, []byte(state), 0o600); err != nil {
		t.Fatal(err)
	}
	loaded, err := aistudio.LoadStorageState(storage)
	if err != nil {
		t.Fatal(err)
	}
	account := &aistudio.Account{
		ID: "user@example.com", Directory: directory, StoragePath: storage,
		RuntimePath: filepath.Join(directory, "runtime-state.json"), StorageState: loaded,
		Config: aistudio.DefaultAccountConfig("user@example.com"),
	}
	pool := aistudio.NewAccountPool([]*aistudio.Account{account}, 1)
	lease, err := pool.AcquireAccount(t.Context(), account.ID)
	if err != nil {
		t.Fatal(err)
	}
	defer lease.Release()
	var cookies []aistudio.StateCookie
	for _, name := range []string{"SAPISID", "__Secure-1PAPISID", "__Secure-3PAPISID"} {
		cookies = append(cookies, aistudio.StateCookie{Name: name, Value: "chrome", Domain: ".google.com", Path: "/", Expires: -1, Secure: true, SameSite: "Lax"})
	}
	refresher := &authRuntimeRefresher{
		pool: pool, requests: newRequestRegistry(),
		importCurrent: func(_ context.Context, source aistudio.AuthSource, _ aistudio.ChromeOAuthMaterial, _ string) (aistudio.StorageState, error) {
			updated := aistudio.StorageState{Cookies: cookies}
			updated.SetAuthExtension(aistudio.AuthExtension{
				Source: source, OAuth: &aistudio.ChromeOAuthMaterial{GaiaID: "gaia", RefreshToken: "token"},
			})
			return updated, nil
		},
		reset: func(string) error { return nil },
	}
	ctx := aistudio.ContextWithAccountLease(t.Context(), lease)
	if refresher.Available(ctx) {
		t.Fatal("没有 OAuth 续签材料的账户被判定为可续签")
	}
	if err := refresher.Refresh(ctx, lease.AuthGeneration()); err == nil {
		t.Fatal("没有 OAuth 续签材料的账户续签成功")
	}
	if stored, err := os.ReadFile(storage); err != nil || string(stored) != state {
		t.Fatalf("续签失败后认证状态被改写: %s err=%v", stored, err)
	}

	chrome := aistudio.StorageState{Cookies: cookies}
	chrome.SetAuthExtension(aistudio.AuthExtension{
		Source: aistudio.AuthSource{Browser: "chrome", Email: account.ID},
		OAuth:  &aistudio.ChromeOAuthMaterial{GaiaID: "gaia", RefreshToken: "token"},
	})
	if err := lease.SaveStorageState(chrome); err != nil {
		t.Fatal(err)
	}
	login := aistudio.StorageState{Cookies: cookies}
	login.SetAuthExtension(aistudio.AuthExtension{Source: aistudio.AuthSource{Browser: "camoufox", Email: account.ID}})
	if err := replaceAccountState(lease, login, ""); err != nil {
		t.Fatal(err)
	}
	stored, err := aistudio.LoadStorageState(storage)
	if err != nil {
		t.Fatal(err)
	}
	if extension, _, err := stored.AuthExtension(); err != nil || extension.OAuth != nil || extension.Source.Browser != "camoufox" {
		t.Fatalf("重新登录后的认证扩展 %+v err=%v", extension, err)
	}
}
