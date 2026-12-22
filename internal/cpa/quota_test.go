package cpa_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Mag1cFall/AIStudio2API/internal/aistudio"
	"github.com/Mag1cFall/AIStudio2API/internal/camoufoxnative"
	"github.com/Mag1cFall/AIStudio2API/internal/cpa"
	"github.com/Mag1cFall/AIStudio2API/internal/pluginabi"
	"github.com/Mag1cFall/AIStudio2API/internal/pluginapi"
)

const quotaID = "quota@example.com"

func quotaPage(t *testing.T, tier string) camoufoxnative.PageCatalog {
	t.Helper()
	var rows [][]any
	for i, id := range []string{"basic", "pro", "ultra", "paid-key", "no-method"} {
		row := make([]any, 83)
		row[0], row[3], row[5], row[6] = "models/"+id, id, 1024, 256
		if i < 4 {
			row[7] = []string{"generateContent"}
		}
		if i > 0 && i < 4 {
			row[77], row[82] = 2, [][]int{nil, {1, 3}, {1, 4}, {1}}[i]
		}
		rows = append(rows, row)
	}
	raw, _ := json.Marshal([]any{rows})
	return camoufoxnative.PageCatalog{Logging: []byte(`[1,"B"]`), Tier: []byte(tier), Models: raw}
}

func TestQuotaRefreshesTierAndCatalogTogether(t *testing.T) {
	p, pool := newQuotaPlugin(t)
	var page camoufoxnative.PageCatalog
	pool.SetSessionProbe(func(ctx context.Context, acc *aistudio.Account, dst *camoufoxnative.PageCatalog) error {
		if dst == nil || acc.ID != quotaID || acc.Config.Proxy != "http://127.0.0.1:1" {
			t.Error("incorrect catalog probe")
			return context.Canceled
		}
		*dst = page
		return nil
	})
	for _, tc := range []struct {
		tier, name string
		want       []string
	}{
		{"[]", "Free", []string{"basic"}},
		{"[1]", "Pro", []string{"basic", "pro"}},
		{"[2]", "Ultra", []string{"basic", "pro", "ultra"}},
		{"[3]", "Plus", []string{"basic"}},
		{"[0]", "Free", []string{"basic"}},
	} {
		page = quotaPage(t, tc.tier)
		got := fetchQuota(t, p)
		if got.Subscription.TierName != tc.name || len(got.Summary) != 2 || got.Summary[0].Value != float64(len(tc.want)) || got.Summary[1].Value != float64(len(tc.want)) {
			t.Fatalf("tier %s: got %+v, metrics %+v", tc.tier, got.Subscription, got.Summary)
		}
		requireModels(t, p, quotaID, tc.want...)
	}
	for _, bad := range []camoufoxnative.PageCatalog{
		quotaPage(t, "[99]"), {Logging: []byte("[1]"), Tier: []byte("[2]")}, {Logging: []byte("[1]"), Tier: []byte("[2]"), Models: []byte("invalid")},
	} {
		page = bad
		got := fetchQuota(t, p)
		if got.Subscription.TierName != "Free" || !strings.Contains(got.Summary[0].Label, "缓存") {
			t.Fatalf("partial response replaced the last valid catalog or looked fresh: %+v", got)
		}
		requireModels(t, p, quotaID, "basic")
	}
	page = quotaPage(t, "[1]")
	if err := pool.MarkRestricted(quotaID, &camoufoxnative.AccessDenial{Err: camoufoxnative.ErrAccountVerification, URL: camoufoxnative.AccountVerificationURL}); err != nil {
		t.Fatal(err)
	}
	got := fetchQuota(t, p)
	if got.Subscription.TierName != "Pro" || got.Summary[1].Value != 0 || !pool.VerificationRequired(quotaID) {
		t.Fatalf("a quota sync must not lift a verification restriction: %+v", got)
	}
}

func TestQuotaLateResponsePreservesNewerCatalog(t *testing.T) {
	p, pool := newQuotaPlugin(t)
	pool.SetSessionProbe(func(ctx context.Context, acc *aistudio.Account, dst *camoufoxnative.PageCatalog) error {
		*dst = quotaPage(t, "[2]")
		return pool.SetCatalog(quotaID, aistudio.BenefitTierFree, []aistudio.Model{{ID: "newer", Methods: []string{"generateContent"}}})
	})
	got := fetchQuota(t, p)
	if got.Subscription.TierName != "Free" {
		t.Fatalf("stale tier %+v", got.Subscription)
	}
	requireModels(t, p, quotaID, "newer")
}

func newQuotaPlugin(t *testing.T) (*cpa.Plugin, *aistudio.AccountPool) {
	t.Helper()
	dir := t.TempDir()
	seedAccount(t, dir, quotaID)
	p := cpa.NewPlugin(nil)
	t.Cleanup(func() { _, _ = p.HandleMethod(pluginabi.MethodPluginShutdown, nil) })
	config := "data_dir: " + filepath.ToSlash(dir) + "\nauto_start: false\nhide_models: hidden-model\n"
	reg, _ := json.Marshal(map[string]any{"config_yaml": []byte(config)})
	if _, err := p.HandleMethod(pluginabi.MethodPluginRegister, reg); err != nil {
		t.Fatal(err)
	}
	rt, err := p.Runtime()
	if err != nil {
		t.Fatal(err)
	}
	enableTestAccount(t, p, quotaID)
	pool := rt.Pool()
	pool.SetSessionCheck(func(ctx context.Context, account *aistudio.Account) error {
		if _, ok := ctx.Deadline(); !ok || account.ID != quotaID || account.Config.Proxy != "http://127.0.0.1:1" {
			t.Error("session check needs a deadline and the selected account's proxy")
		}
		return nil
	})
	return p, pool
}

func requireCredentialError(t *testing.T, err error, code string, status int) *pluginabi.Error {
	t.Helper()
	var rpcErr *pluginabi.Error
	if !errors.As(err, &rpcErr) || rpcErr.Code != code || rpcErr.HTTPStatus != status {
		t.Fatalf("expected %s (%d), got %#v", code, status, err)
	}
	if strings.Contains(rpcErr.Message, "secret") {
		t.Fatal("exposed sensitive upstream error")
	}
	return rpcErr
}

func fetchQuota(t *testing.T, p *cpa.Plugin) pluginapi.QuotaFetchResponse {
	t.Helper()
	got, err := p.HandleMethod(pluginabi.MethodQuotaFetch, []byte(`{"attributes":{"account_id":"QUOTA@example.com"}}`))
	if err != nil {
		t.Fatal(err)
	}
	return got.(pluginapi.QuotaFetchResponse)
}

func TestQuotaAndRefreshRevalidateSession(t *testing.T) {
	for _, method := range []string{pluginabi.MethodQuotaFetch, pluginabi.MethodAuthRefresh} {
		t.Run(method, func(t *testing.T) {
			p, pool := newQuotaPlugin(t)
			payload := []byte(`{"attributes":{"account_id":"quota@example.com"}}`)
			if _, err := p.HandleMethod(method, payload); err != nil {
				t.Fatal(err)
			}
			// Revocation while the same catalog and unexpired cookies are still present.
			checks := 0
			pool.SetSessionCheck(func(context.Context, *aistudio.Account) error {
				checks++
				return fmt.Errorf("redirect to secret: %w", camoufoxnative.ErrAuthenticationRequired)
			})
			for _, call := range []string{method, pluginabi.MethodQuotaFetch, pluginabi.MethodAuthRefresh} {
				_, err := p.HandleMethod(call, payload)
				rpcErr := requireCredentialError(t, err, "auth_required", http.StatusUnauthorized)
				if !strings.Contains(rpcErr.Message, "sign in again") || rpcErr.Retryable {
					t.Fatalf("host cannot identify login failure: %+v", rpcErr)
				}
			}
			cfg, _, state, _ := pool.CredentialSnapshot(quotaID)
			if checks != 3 || state != aistudio.AccountAuthRequired || !cfg.Enabled {
				t.Fatalf("checks=%d state=%s enabled=%v", checks, state, cfg.Enabled)
			}
			// The previous denial must not prevent a fresh check of the same login.
			pool.SetSessionCheck(func(context.Context, *aistudio.Account) error { return nil })
			if _, err := p.HandleMethod(method, payload); err != nil {
				t.Fatalf("retry after a successful login check: %v", err)
			}
			if _, _, state, _ := pool.CredentialSnapshot(quotaID); state != aistudio.AccountReady {
				t.Fatalf("new login check left account in %s", state)
			}
		})
	}
}

func TestQuotaExpiredSigningCookie(t *testing.T) {
	p, pool := newQuotaPlugin(t)
	lease, err := pool.AcquireAccount(t.Context(), quotaID)
	if err != nil {
		t.Fatal(err)
	}
	err = lease.RefreshStorageState(lease.AuthGeneration(), func(s *aistudio.StorageState) error {
		s.Cookies[1].Expires = float64(time.Now().Add(-time.Minute).Unix())
		return nil
	}, func() error { return nil })
	if err := errors.Join(err, lease.Release()); err != nil {
		t.Fatal(err)
	}
	pool.SetSessionCheck(func(context.Context, *aistudio.Account) error {
		t.Error("sent expired cookies upstream")
		return nil
	})
	_, err = p.HandleMethod(pluginabi.MethodQuotaFetch, []byte(`{"metadata":{"email":"quota@example.com"}}`))
	requireCredentialError(t, err, "auth_required", http.StatusUnauthorized)
	if _, _, state, _ := pool.CredentialSnapshot(quotaID); state != aistudio.AccountAuthRequired {
		t.Fatalf("expired cookie left runtime in %s", state)
	}
}

// A new export of the same Google login can keep all signing cookies while
// replacing the short-lived session cookies. Quota probes read the runtime file.
func TestQuotaUsesLatestImportedSession(t *testing.T) {
	for _, tc := range []struct {
		name, cookie      string
		cold, workerNewer bool
	}{
		{"reimport", "__Secure-1PSIDTS", false, false},
		{"reimport_sidcc", "__Secure-3PSIDCC", false, false},
		{"settings_after_worker_renewal", "__Secure-1PSIDTS", false, true},
		{"upgrade_with_stale_cache", "__Secure-3PSIDTS", true, false},
		{"restart_after_worker_renewal", "__Secure-1PSIDTS", true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p, pool := newQuotaPlugin(t)
			_, initial, _, _ := pool.CredentialSnapshot(quotaID)
			session := func(value string) aistudio.StorageState {
				s := initial
				s.Cookies = append(append([]aistudio.StateCookie(nil), initial.Cookies...), aistudio.StateCookie{
					Name: tc.cookie, Value: value, Domain: ".google.com", Path: "/", Expires: -1, Secure: true,
				})
				return s
			}
			runtimeValue, hostValue := "old", "fresh"
			if tc.workerNewer {
				runtimeValue, hostValue = hostValue, runtimeValue
			}
			lease, err := pool.AcquireAccount(t.Context(), quotaID)
			if err != nil {
				t.Fatal(err)
			}
			cacheFile := lease.Account().StoragePath
			if err := errors.Join(lease.SaveStorageState(session(runtimeValue)), lease.Release()); err != nil {
				t.Fatal(err)
			}
			hostFile := filepath.Join(t.TempDir(), "aistudio2api-"+quotaID+".json")
			parse := func(value string) pluginapi.AuthData {
				t.Helper()
				doc, _ := json.Marshal(map[string]any{
					"type": cpa.ProviderID, "email": quotaID, "storage_state": session(value),
					"proxy_url": "http://127.0.0.1:1", "locale": "en-US", "timezone": "UTC",
				})
				if err := os.WriteFile(hostFile, doc, 0600); err != nil {
					t.Fatal(err)
				}
				if tc.cold {
					older := cacheFile
					if tc.workerNewer {
						older = hostFile
					}
					past := time.Now().Add(-time.Hour)
					if err := os.Chtimes(older, past, past); err != nil {
						t.Fatal(err)
					}
				}
				req, _ := json.Marshal(pluginapi.AuthParseRequest{FileName: filepath.Base(hostFile), Path: hostFile, RawJSON: doc})
				result, err := p.HandleMethod(pluginabi.MethodAuthParse, req)
				if err != nil {
					t.Fatal(err)
				}
				return result.(pluginapi.AuthParseResponse).Auth
			}
			var prior pluginapi.AuthData
			if !tc.cold && tc.workerNewer {
				parse(hostValue)
				lease, err := pool.AcquireAccount(t.Context(), quotaID)
				if err != nil {
					t.Fatal(err)
				}
				if err := errors.Join(lease.SaveStorageState(session(runtimeValue)), lease.Release()); err != nil {
					t.Fatal(err)
				}
			} else if !tc.cold {
				prior = parse(runtimeValue)
				if err := pool.MarkAuthRequired(quotaID, "previous session"); err != nil {
					t.Fatal(err)
				}
			}
			auth := parse(hostValue)
			pool.SetSessionCheck(func(_ context.Context, acc *aistudio.Account) error {
				state, err := aistudio.LoadStorageState(acc.StoragePath)
				if err != nil {
					return err
				}
				if v, _ := state.CookieValue(tc.cookie, "https://aistudio.google.com/", time.Now()); v != "fresh" {
					return camoufoxnative.ErrAuthenticationRequired
				}
				return nil
			})
			req, _ := json.Marshal(pluginapi.QuotaFetchRequest{AuthID: auth.ID, StorageJSON: auth.StorageJSON})
			if _, err := p.HandleMethod(pluginabi.MethodQuotaFetch, req); err != nil {
				t.Fatalf("quota did not see the fresh session: %v", err)
			}
			if prior.StorageJSON != nil {
				old, _ := json.Marshal(pluginapi.AuthRefreshRequest{AuthID: prior.ID, StorageJSON: prior.StorageJSON})
				_, err := p.HandleMethod(pluginabi.MethodAuthRefresh, old)
				requireCredentialError(t, err, "session_check_failed", http.StatusServiceUnavailable)
			}
			_, active, status, _ := pool.CredentialSnapshot(quotaID)
			if v, _ := active.CookieValue(tc.cookie, "https://aistudio.google.com/", time.Now()); v != "fresh" || status != aistudio.AccountReady {
				t.Fatalf("incorrect runtime state after import: %s", status)
			}
		})
	}
}

func TestQuotaAndRefreshDoNotVerifyAnotherLogin(t *testing.T) {
	p, pool := newQuotaPlugin(t)
	pool.SetSessionCheck(func(context.Context, *aistudio.Account) error {
		t.Error("used a cached login for a different credential")
		return nil
	})
	_, cached, _, _ := pool.CredentialSnapshot(quotaID)
	for _, tc := range []struct {
		key     string
		expires float64
		code    string
		status  int
	}{
		{"one", 1, "auth_required", 401},
		{"", -1, "auth_required", 401},
		{"unrelated", -1, "session_check_failed", 503},
	} {
		state := cached
		state.Cookies = append([]aistudio.StateCookie(nil), cached.Cookies...)
		state.Cookies[0].Value, state.Cookies[0].Expires = tc.key, tc.expires
		doc, _ := json.Marshal(map[string]any{"email": quotaID, "storage_state": state})
		for method, request := range map[string]any{
			pluginabi.MethodQuotaFetch:  pluginapi.QuotaFetchRequest{StorageJSON: doc},
			pluginabi.MethodAuthRefresh: pluginapi.AuthRefreshRequest{StorageJSON: doc},
		} {
			payload, _ := json.Marshal(request)
			_, err := p.HandleMethod(method, payload)
			requireCredentialError(t, err, tc.code, tc.status)
		}
	}
	if _, _, state, _ := pool.CredentialSnapshot(quotaID); state != aistudio.AccountReady {
		t.Fatalf("changed the active login to %s", state)
	}
}

func TestQuotaExpiredFileWithNoLocalAccount(t *testing.T) {
	p, pool := newQuotaPlugin(t)
	const id = "not-imported@example.com"
	for _, material := range []map[string]any{
		{"storage_state": map[string]any{"cookies": []any{}}},
		{"cookie_header": "SAPISID=missing-other-cookies"},
		{"storage_state": aistudio.StorageState{Cookies: []aistudio.StateCookie{
			{Name: "SAPISID", Value: "one", Domain: ".google.com", Path: "/", Expires: 1},
			{Name: "__Secure-1PAPISID", Value: "two", Domain: ".google.com", Path: "/", Expires: -1},
			{Name: "__Secure-3PAPISID", Value: "three", Domain: ".google.com", Path: "/", Expires: -1},
		}}},
	} {
		material["email"], material["type"] = id, cpa.ProviderID
		doc, _ := json.Marshal(material)
		parse, _ := json.Marshal(pluginapi.AuthParseRequest{RawJSON: doc})
		got, err := p.HandleMethod(pluginabi.MethodAuthParse, parse)
		if err != nil {
			t.Fatal(err)
		}
		parsed := got.(pluginapi.AuthParseResponse)
		if !parsed.Handled || parsed.Auth.Disabled || parsed.Auth.NextRefreshAfter.After(time.Now()) {
			t.Fatal("expired file should remain visible and request immediate revalidation")
		}
		if _, _, _, found := pool.CredentialSnapshot(id); found {
			t.Fatal("imported an unusable session")
		}
		for method, request := range map[string]any{
			pluginabi.MethodQuotaFetch:      pluginapi.QuotaFetchRequest{StorageJSON: parsed.Auth.StorageJSON},
			pluginabi.MethodAuthRefresh:     pluginapi.AuthRefreshRequest{StorageJSON: parsed.Auth.StorageJSON},
			pluginabi.MethodExecutorExecute: pluginapi.ExecutorRequest{StorageJSON: parsed.Auth.StorageJSON},
		} {
			req, _ := json.Marshal(request)
			_, err := p.HandleMethod(method, req)
			requireCredentialError(t, err, "auth_required", 401)
		}
	}
}

func TestQuotaAndExecutionAgreeOnBlockedCredential(t *testing.T) {
	p, pool := newQuotaPlugin(t)
	pool.SetSessionCheck(func(context.Context, *aistudio.Account) error {
		return camoufoxnative.ErrAuthenticationRequired
	})
	quota, _ := json.Marshal(pluginapi.QuotaFetchRequest{Attributes: map[string]string{"account_id": quotaID}})
	execute, _ := json.Marshal(pluginapi.ExecutorRequest{AuthAttributes: map[string]string{"account_id": quotaID}})
	check := func(code string, status int) {
		t.Helper()
		_, err := p.HandleMethod(pluginabi.MethodQuotaFetch, quota)
		requireCredentialError(t, err, code, status)
		_, err = p.HandleMethod(pluginabi.MethodExecutorExecute, execute)
		requireCredentialError(t, err, code, status)
	}
	if err := pool.MarkAuthRequired(quotaID, "expired"); err != nil {
		t.Fatal(err)
	}
	check("auth_required", 401)
	if err := pool.MarkRestricted(quotaID, &camoufoxnative.AccessDenial{Err: camoufoxnative.ErrServiceRestricted}); err != nil {
		t.Fatal(err)
	}
	pool.SetSessionProbe(func(_ context.Context, _ *aistudio.Account, dst *camoufoxnative.PageCatalog) error {
		*dst = quotaPage(t, "[]")
		return nil
	})
	check("account_restricted", 403)
	if _, err := pool.SetEnabled(quotaID, false); err != nil {
		t.Fatal(err)
	}
	check("credential_disabled", 403)
}

func TestVerificationPendingIsNotAnExpiredLogin(t *testing.T) {
	p, pool := newQuotaPlugin(t)
	if err := pool.SetCatalog(quotaID, aistudio.BenefitTierFree, []aistudio.Model{
		{ID: "models/chat", Methods: []string{"generateContent"}},
	}); err != nil {
		t.Fatal(err)
	}
	denial := &camoufoxnative.AccessDenial{Err: camoufoxnative.ErrAccountVerification, URL: camoufoxnative.AccountVerificationURL}
	if err := pool.MarkRestricted(quotaID, denial); err != nil {
		t.Fatal(err)
	}
	// A successful login check cannot prove that Google now permits generation.
	var checks int
	pool.SetSessionCheck(func(_ context.Context, acc *aistudio.Account) error {
		checks++
		if acc.ID != quotaID {
			t.Error("checked the wrong account")
		}
		return nil
	})
	payload := []byte(`{"attributes":{"account_id":"quota@example.com"}}`)
	refreshed, err := p.HandleMethod(pluginabi.MethodAuthRefresh, payload)
	if err != nil {
		t.Fatalf("verified login reported to CPA as a refresh failure: %v", err)
	}
	auth := refreshed.(pluginapi.AuthRefreshResponse).Auth
	if auth.Disabled || !auth.NextRefreshAfter.After(time.Now()) || len(auth.StorageJSON) == 0 {
		t.Fatal("refresh lost the enabled credential or its next scheduled check")
	}
	parse, _ := json.Marshal(pluginapi.AuthParseRequest{FileName: auth.FileName, RawJSON: auth.StorageJSON})
	parsed, err := p.HandleMethod(pluginabi.MethodAuthParse, parse)
	if err != nil || parsed.(pluginapi.AuthParseResponse).Auth.NextRefreshAfter.Before(auth.NextRefreshAfter) {
		t.Fatalf("saving a pending verification scheduled another immediate probe: %v", err)
	}
	quota := fetchQuota(t, p)
	if quota.Subscription == nil || !strings.Contains(quota.Subscription.Plan, "验证") ||
		len(quota.Summary) != 2 || quota.Summary[1].Value != 0 || !strings.Contains(quota.Summary[1].Label, aistudio.VerificationModelID) {
		t.Fatalf("quota must identify the verification requirement: %+v", quota)
	}
	if checks != 2 || !pool.VerificationRequired(quotaID) {
		t.Fatalf("checks=%d, login checks must preserve verification", checks)
	}
	execute, _ := json.Marshal(pluginapi.ExecutorRequest{AuthAttributes: map[string]string{"account_id": quotaID}})
	_, err = p.HandleMethod(pluginabi.MethodExecutorExecute, execute)
	rpcErr := requireCredentialError(t, err, "verification_required", 403)
	if !strings.Contains(rpcErr.Message, camoufoxnative.AccountVerificationURL) {
		t.Fatal("missing verification link")
	}
}

func TestFailedRecheckKeepsBlockAndReportsCurrentError(t *testing.T) {
	p, pool := newQuotaPlugin(t)
	if err := pool.MarkAuthRequired(quotaID, "old failure"); err != nil {
		t.Fatal(err)
	}
	pool.SetSessionCheck(func(context.Context, *aistudio.Account) error { return context.DeadlineExceeded })
	for _, method := range []string{pluginabi.MethodQuotaFetch, pluginabi.MethodAuthRefresh} {
		_, err := p.HandleMethod(method, []byte(`{"attributes":{"account_id":"quota@example.com"}}`))
		if !requireCredentialError(t, err, "session_check_failed", 503).Retryable {
			t.Fatal("a timeout must be retryable")
		}
	}
	if _, _, state, _ := pool.CredentialSnapshot(quotaID); state != aistudio.AccountAuthRequired {
		t.Fatalf("timeout cleared an existing block: %s", state)
	}
}

func TestQuotaDisabledSources(t *testing.T) {
	p, pool := newQuotaPlugin(t)
	pool.SetSessionCheck(func(context.Context, *aistudio.Account) error {
		t.Error("probed a disabled credential")
		return nil
	})
	_, err := p.HandleMethod(pluginabi.MethodQuotaFetch, []byte(`{"metadata":{"email":"quota@example.com","disabled":true}}`))
	requireCredentialError(t, err, "credential_disabled", http.StatusForbidden)
	disabled := []byte(`{"metadata":{"email":"disabled@example.com","disabled":true,"storage_state":{"cookies":[]}}}`)
	_, err = p.HandleMethod(pluginabi.MethodQuotaFetch, disabled)
	requireCredentialError(t, err, "credential_disabled", http.StatusForbidden)
	refreshed, err := p.HandleMethod(pluginabi.MethodAuthRefresh, disabled)
	if err != nil || !refreshed.(pluginapi.AuthRefreshResponse).Auth.Disabled {
		t.Fatalf("disabled credential with no local account: %v", err)
	}
	p.SetHostCall(func(method string, raw []byte) ([]byte, error) {
		var req pluginapi.HostAuthGetRequest
		if method != pluginabi.MethodHostAuthGetRuntime || json.Unmarshal(raw, &req) != nil || req.AuthIndex != "q" {
			t.Errorf("unexpected host callback: %s", method)
		}
		return []byte(`{"ok":true,"result":{"auth":{"auth_index":"q","disabled":true}}}`), nil
	})
	_, err = p.HandleMethod(pluginabi.MethodQuotaFetch, []byte(`{"auth_index":"q","metadata":{"email":"quota@example.com","disabled":false}}`))
	requireCredentialError(t, err, "credential_disabled", http.StatusForbidden)
	p.SetHostCall(nil)
	if _, err := pool.SetEnabled(quotaID, false); err != nil {
		t.Fatal(err)
	}
	_, err = p.HandleMethod(pluginabi.MethodQuotaFetch, []byte(`{"metadata":{"email":"quota@example.com"}}`))
	requireCredentialError(t, err, "credential_disabled", http.StatusForbidden)
}

func TestQuotaSeparatesDenialsFromConnectionFailures(t *testing.T) {
	for _, tc := range []struct {
		code   string
		err    error
		status int
		state  aistudio.AccountState
	}{
		{"account_restricted", &camoufoxnative.AccessDenial{Err: camoufoxnative.ErrServiceRestricted, URL: "secret"}, 403, aistudio.AccountRestricted},
		{"verification_required", &camoufoxnative.AccessDenial{Err: camoufoxnative.ErrAccountVerification, URL: camoufoxnative.AccountVerificationURL}, 403, aistudio.AccountRestricted},
		{"region_not_supported", &camoufoxnative.AccessDenial{Err: camoufoxnative.ErrRegionNotSupported, URL: "secret"}, 403, aistudio.AccountReady},
		{"access_denied", &aistudio.RPCError{StatusCode: 403, Code: 7, Message: "secret"}, 403, aistudio.AccountReady},
		{"rate_limited", &aistudio.RPCError{StatusCode: 429, Code: 8, Message: "secret"}, 429, aistudio.AccountReady},
		{"session_check_failed", fmt.Errorf("proxy secret: %w", context.DeadlineExceeded), 503, aistudio.AccountReady},
		{"session_check_failed", errors.New("proxy secret"), 503, aistudio.AccountReady},
	} {
		t.Run(tc.code, func(t *testing.T) {
			p, pool := newQuotaPlugin(t)
			pool.SetSessionCheck(func(context.Context, *aistudio.Account) error { return tc.err })
			for _, method := range []string{pluginabi.MethodQuotaFetch, pluginabi.MethodAuthRefresh} {
				_, err := p.HandleMethod(method, []byte(`{"attributes":{"account_id":"quota@example.com"}}`))
				rpcErr := requireCredentialError(t, err, tc.code, tc.status)
				if rpcErr.Retryable != (tc.status == 503 || tc.status == 429) || strings.Contains(rpcErr.Message, "sign in again") {
					t.Fatalf("wrong recovery action: %+v", rpcErr)
				}
			}
			if cfg, _, state, _ := pool.CredentialSnapshot(quotaID); !cfg.Enabled || state != tc.state {
				t.Fatalf("got state=%s enabled=%v", state, cfg.Enabled)
			}
			if tc.state == aistudio.AccountReady {
				pool.SetSessionCheck(func(context.Context, *aistudio.Account) error { return nil })
				fetchQuota(t, p)
			}
		})
	}
}

func TestQuotaDoesNotGuessBalanceOrCountUnrelatedCooldowns(t *testing.T) {
	p, pool := newQuotaPlugin(t)
	models := []aistudio.Model{
		{ID: "model-one", Methods: []string{"generateContent"}},
		{ID: "model-two", Methods: []string{"generateContent"}},
		{ID: "hidden-model", Methods: []string{"generateContent"}},
	}
	if err := pool.SetCatalog(quotaID, aistudio.BenefitTierPro, models); err != nil {
		t.Fatal(err)
	}
	pool.SetUpstreamChannels([]aistudio.Channel{aistudio.ChannelPlayground, aistudio.ChannelBuild})
	if err := pool.SetBuildCatalog(quotaID, models[:1]); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC().Truncate(time.Second)
	mark := func(scope string, minutes int) {
		t.Helper()
		if err := pool.MarkCooldownIfGeneration(quotaID, scope, pool.ModelAccessGeneration(quotaID), time.Now(),
			now.Add(time.Duration(minutes)*time.Minute), "upstream secret"); err != nil {
			t.Fatal(err)
		}
	}
	mark("model-one", 15)
	mark("hidden-model", 4)
	mark("count-tokens:model-two", 3)
	mark("unlisted-model", 2)
	check := func(wantAvailable int, wantBuckets ...string) {
		t.Helper()
		got := fetchQuota(t, p)
		if len(got.Summary) != 2 || got.Summary[0].Value != 2 || got.Summary[1].Value != float64(wantAvailable) {
			t.Fatalf("expected %d/2 available models, got %+v", wantAvailable, got.Summary)
		}
		if len(wantBuckets) == 0 && len(got.Groups) != 0 {
			t.Fatalf("fabricated a remaining percentage: %+v", got.Groups)
		}
		var buckets []string
		for _, g := range got.Groups {
			for _, b := range g.Buckets {
				if b.RemainingFraction != 0 || strings.Contains(b.Description, "secret") {
					t.Errorf("unexpected cooldown details: %+v", b)
				}
				buckets = append(buckets, b.Window+"@"+b.ResetTime)
			}
		}
		if strings.Join(buckets, ",") != strings.Join(wantBuckets, ",") {
			t.Fatalf("expected %v, got %v", wantBuckets, buckets)
		}
	}
	check(2) // Build can still serve model-one.
	mark("build:model-one", 10)
	check(1, "model-one@"+now.Add(10*time.Minute).Format(time.RFC3339))
	mark("", 5)
	check(0, "全部模型@"+now.Add(5*time.Minute).Format(time.RFC3339), "model-one@"+now.Add(10*time.Minute).Format(time.RFC3339))
	if got, _ := pool.AdminAccountStatus(quotaID); len(got.Cooldowns) != 6 || got.LastUsed != nil {
		t.Fatalf("status query changed runtime: cooldowns=%d lastUsed=%v", len(got.Cooldowns), got.LastUsed)
	}
	res, err := p.HandleMethod(pluginabi.MethodQuotaReset, []byte(`{"metadata":{"email":"quota@example.com"}}`))
	if err != nil || !res.(pluginapi.QuotaResetResponse).Success {
		t.Fatalf("reset: %v %v", res, err)
	}
	check(2)
}

func TestQuotaEmptyCatalogIsNotFull(t *testing.T) {
	p, pool := newQuotaPlugin(t)
	if err := pool.SetCatalog(quotaID, aistudio.BenefitTierFree, nil); err != nil {
		t.Fatal(err)
	}
	got := fetchQuota(t, p)
	if len(got.Groups) != 0 || len(got.Summary) == 0 || got.Summary[0].Value != 0 || !strings.Contains(got.Summary[0].Label, "目录为空") {
		t.Fatalf("empty catalog misreported: %+v", got)
	}
}

func TestQuotaIncludesBuildOnlyModelsOnce(t *testing.T) {
	p, pool := newQuotaPlugin(t)
	pool.SetUpstreamChannels([]aistudio.Channel{aistudio.ChannelPlayground, aistudio.ChannelBuild})
	if err := pool.SetBuildCatalog(quotaID, []aistudio.Model{
		{ID: "gemini-3.8-flash", Methods: []string{"generateContent"}},
		{ID: "build-exclusive", Methods: []string{"generateContent"}},
		{ID: "hidden-model", Methods: []string{"generateContent"}},
	}); err != nil {
		t.Fatal(err)
	}
	got := fetchQuota(t, p)
	if len(got.Summary) != 2 || got.Summary[0].Value != 2 || got.Summary[1].Value != 2 {
		t.Fatalf("inconsistent Build and Playground model counts: %+v", got.Summary)
	}
}

func TestQuotaOldCheckCannotInvalidateRenewedSession(t *testing.T) {
	p, pool := newQuotaPlugin(t)
	started, finish := make(chan struct{}), make(chan struct{})
	pool.SetSessionCheck(func(ctx context.Context, _ *aistudio.Account) error {
		close(started)
		select {
		case <-finish:
			return camoufoxnative.ErrAuthenticationRequired
		case <-ctx.Done():
			return ctx.Err()
		}
	})
	result := make(chan error, 1)
	go func() {
		_, err := p.HandleMethod(pluginabi.MethodQuotaFetch, []byte(`{"metadata":{"email":"quota@example.com"}}`))
		result <- err
	}()
	select {
	case <-started:
	case err := <-result:
		t.Fatalf("session check skipped: %v", err)
	case <-time.After(3 * time.Second):
		t.Fatal("session check did not start")
	}
	lease, err := pool.AcquireAccount(t.Context(), quotaID)
	if err != nil {
		t.Fatal(err)
	}
	err = lease.RefreshStorageState(lease.AuthGeneration(), func(s *aistudio.StorageState) error {
		s.Cookies[0].Value = "new-session"
		return nil
	}, func() error { return nil })
	if err := errors.Join(err, lease.Release()); err != nil {
		t.Fatal(err)
	}
	close(finish)
	requireCredentialError(t, <-result, "session_check_failed", 503)
	if _, _, state, _ := pool.CredentialSnapshot(quotaID); state != aistudio.AccountReady {
		t.Fatalf("old check invalidated new session: %s", state)
	}
}

func TestQuotaConcurrentCheckRespectsEachDeadline(t *testing.T) {
	_, pool := newQuotaPlugin(t)
	var calls atomic.Int32
	started, finish := make(chan struct{}), make(chan struct{})
	pool.SetSessionCheck(func(ctx context.Context, _ *aistudio.Account) error {
		if calls.Add(1) == 1 {
			close(started)
		}
		select {
		case <-finish:
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	})
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	defer cancel()
	result := make(chan error, 1)
	go func() { result <- pool.CheckAccountSession(ctx, quotaID) }()
	select {
	case <-started:
	case <-ctx.Done():
		t.Fatal("first check never started")
	}
	short, stop := context.WithTimeout(ctx, 30*time.Millisecond)
	defer stop()
	err := pool.CheckAccountSession(short, quotaID)
	close(finish)
	first := <-result
	if !errors.Is(err, context.DeadlineExceeded) || first != nil || calls.Load() != 1 {
		t.Fatalf("shared probe: first=%v second=%v calls=%d", first, err, calls.Load())
	}
}
