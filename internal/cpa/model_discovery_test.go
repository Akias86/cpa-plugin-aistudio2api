package cpa_test

import (
	"bytes"
	"context"
	"encoding/json"
	"slices"
	"testing"
	"testing/synctest"
	"time"

	"github.com/Mag1cFall/AIStudio2API/internal/aistudio"
	"github.com/Mag1cFall/AIStudio2API/internal/camoufoxnative"
	"github.com/Mag1cFall/AIStudio2API/internal/cpa"
	"github.com/Mag1cFall/AIStudio2API/internal/pluginabi"
	"github.com/Mag1cFall/AIStudio2API/internal/pluginapi"
)

const discoveryID = "catalog@example.com"

func discoveredIDs(t *testing.T, p *cpa.Plugin, account string) []string {
	t.Helper()
	method := pluginabi.MethodModelStatic
	var req []byte
	if account != "" {
		method = pluginabi.MethodModelForAuth
		req, _ = json.Marshal(pluginapi.AuthModelRequest{AuthProvider: cpa.ProviderID, Attributes: map[string]string{"account_id": account}})
	}
	res, err := p.HandleMethod(method, req)
	if err != nil {
		t.Fatal(err)
	}
	var ids []string
	for _, m := range res.(pluginapi.ModelResponse).Models {
		ids = append(ids, m.ID)
	}
	slices.Sort(ids)
	return ids
}

func requireModels(t *testing.T, p *cpa.Plugin, id string, want ...string) {
	t.Helper()
	got := discoveredIDs(t, p, id)
	slices.Sort(want)
	if !slices.Equal(got, want) {
		t.Fatalf("%q: registered %v, want %v", id, got, want)
	}
}

func TestModelDiscoveryUsesEachCredentialEntitlements(t *testing.T) {
	const free, pro, ultra = "free@example.com", "pro@example.com", "ultra@example.com"
	dir := t.TempDir()
	for _, id := range []string{free, pro, ultra} {
		seedAccount(t, dir, id)
	}
	p := cpa.NewPlugin(nil)
	t.Cleanup(func() { _, _ = p.HandleMethod(pluginabi.MethodPluginShutdown, nil) })
	cfg := "data_dir: " + dir + "\nauto_start: false\nhide_models: hidden-model\n" +
		"model_mapping: smart=pro(high),quick=basic,deep=ultra-search,invisible=hidden-model,missing=absent,secret=paid-key,shadow=paid-key,shadow=basic\n"
	reg, _ := json.Marshal(map[string]any{"config_yaml": []byte(cfg)})
	if _, err := p.HandleMethod(pluginabi.MethodPluginRegister, reg); err != nil {
		t.Fatal(err)
	}
	rt, err := p.Runtime()
	if err != nil {
		t.Fatal(err)
	}
	pool := rt.Pool()
	pool.SetUpstreamChannels([]aistudio.Channel{aistudio.ChannelPlayground, aistudio.ChannelBuild})
	pool.SetSessionCheck(func(context.Context, *aistudio.Account) error {
		t.Error("existing or fully filtered catalog caused a network probe")
		return nil
	})
	model := func(id string, modes ...int64) aistudio.Model {
		return aistudio.Model{ID: id, Methods: []string{"generateContent"}, Capabilities: map[string]bool{"chat_model": true, "google_search": true}, AccessModes: modes, Paid: len(modes) > 0}
	}
	models := []aistudio.Model{model("basic"), model("pro", 1, 3), model("ultra", 1, 4), model("paid-key", 1), model("unknown", 99),
		model("hidden-model"), model("shadow"), {ID: "unclassified", Paid: true, Methods: []string{"generateContent"}}, {ID: "no-methods"}}
	for id, tier := range map[string]aistudio.BenefitTier{free: aistudio.BenefitTierFree, pro: aistudio.BenefitTierPro, ultra: aistudio.BenefitTierUltra} {
		enableTestAccount(t, p, id)
		if err := pool.SetCatalog(id, tier, models); err != nil {
			t.Fatal(err)
		}
	}
	if err := pool.SetBuildCatalog(free, []aistudio.Model{model("pro"), model("paid-key"), model("build-locked", 3), model("build-free")}); err != nil {
		t.Fatal(err)
	}
	if err := pool.SetBuildCatalog(pro, []aistudio.Model{model("build-pro", 3)}); err != nil {
		t.Fatal(err)
	}
	requireModels(t, p, free, "basic", "basic-search", "quick", "build-free", "build-free-search")
	requireModels(t, p, pro, "basic", "basic-search", "quick", "pro", "pro-search", "smart", "build-pro", "build-pro-search")
	requireModels(t, p, ultra, "basic", "basic-search", "quick", "pro", "pro-search", "smart", "ultra", "ultra-search", "deep")
	requireModels(t, p, "", "basic", "basic-search", "quick", "pro", "pro-search", "smart", "ultra", "ultra-search", "deep", "build-pro", "build-pro-search", "build-free", "build-free-search")
	if _, err := pool.SetEnabled(ultra, false); err != nil {
		t.Fatal(err)
	}
	requireModels(t, p, ultra)
	if err := pool.SetBuildCatalog(pro, nil); err != nil {
		t.Fatal(err)
	}
	if err := pool.SetCatalog(pro, aistudio.BenefitTierPlus, models[1:]); err != nil {
		t.Fatal(err)
	}
	requireModels(t, p, pro)
	requireModels(t, p, "", "basic", "basic-search", "quick", "build-free", "build-free-search")
	if err := pool.SetCatalog(pro, aistudio.BenefitTierFree, nil); err != nil {
		t.Fatal(err)
	}
	requireModels(t, p, pro)
}

func TestModelDiscoveryColdStartUsesOwnMetadata(t *testing.T) {
	dir := t.TempDir()
	seedAccount(t, dir, discoveryID)
	p := cpa.NewPlugin(nil)
	t.Cleanup(func() { _, _ = p.HandleMethod(pluginabi.MethodPluginShutdown, nil) })
	reg, _ := json.Marshal(map[string]any{"config_yaml": []byte("data_dir: " + dir + "\nauto_start: false\n")})
	if _, err := p.HandleMethod(pluginabi.MethodPluginRegister, reg); err != nil {
		t.Fatal(err)
	}
	rt, err := p.Runtime()
	if err != nil {
		t.Fatal(err)
	}
	pool := rt.Pool()
	if _, err := pool.SetEnabled(discoveryID, true); err != nil {
		t.Fatal(err)
	}
	calls := 0
	pool.SetSessionProbe(func(ctx context.Context, account *aistudio.Account, page *camoufoxnative.PageCatalog) error {
		calls++
		if _, ok := ctx.Deadline(); !ok || account.ID != discoveryID || page == nil {
			t.Error("missing account-specific catalog probe")
			return context.Canceled
		}
		*page = quotaPage(t, "[]")
		return nil
	})
	requireModels(t, p, discoveryID, "basic")
	requireModels(t, p, discoveryID, "basic")
	if calls != 1 {
		t.Fatalf("expected a single initial sync, got %d", calls)
	}
}

func discoveryFixture(t *testing.T) (*cpa.Plugin, *aistudio.AccountPool, []byte) {
	t.Helper()
	dir := t.TempDir()
	seedAccount(t, dir, discoveryID)
	p := cpa.NewPlugin(nil)
	t.Cleanup(func() { _, _ = p.HandleMethod(pluginabi.MethodPluginShutdown, nil) })
	reg, _ := json.Marshal(map[string]any{"config_yaml": []byte("data_dir: " + dir + "\nauto_start: false\nproxy: http://127.0.0.1:1\nhide_models: hidden-model\n")})
	if _, err := p.HandleMethod(pluginabi.MethodPluginRegister, reg); err != nil {
		t.Fatal(err)
	}
	rt, err := p.Runtime()
	if err != nil {
		t.Fatal(err)
	}
	enableTestAccount(t, p, discoveryID)
	req, _ := json.Marshal(pluginapi.AuthModelRequest{AuthProvider: cpa.ProviderID, Attributes: map[string]string{"account_id": discoveryID}})
	return p, rt.Pool(), req
}

func TestModelDiscoveryWaitsForAccountCatalog(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p, pool, req := discoveryFixture(t)
		pool.SetTransition(discoveryID, aistudio.AccountSyncing, "")
		row := make([]any, 72)
		row[0], row[3], row[5], row[6] = "models/gemini-helium", "Gemini Helium", 1048576, 65536
		row[7], row[64] = []string{"generateContent", "countTokens"}, []int{1, 12, 25, 48, 52}
		row[71] = []any{nil, nil, nil, 0, nil, 3, []int{4, 1, 2, 3, 5}}
		raw, _ := json.Marshal([]any{[]any{row}})
		models, errParse := aistudio.ParseModels(bytes.NewReader(raw))
		if errParse != nil {
			t.Fatal(errParse)
		}
		models = append(models, aistudio.Model{ID: "hidden-model", Methods: []string{"generateContent"}},
			aistudio.Model{ID: "future-model", Methods: []string{"generateContent"}}, aistudio.Model{ID: "no-methods"})
		// The clock advances only while discovery is blocked inside the sync wait.
		time.AfterFunc(time.Second, func() {
			if err := pool.SetCatalog(discoveryID, aistudio.BenefitTierFree, models); err != nil {
				t.Error(err)
			}
			pool.SetTransition(discoveryID, "", "")
		})
		start := time.Now()
		response, err := p.HandleMethod(pluginabi.MethodModelForAuth, req)
		if elapsed := time.Since(start); elapsed != time.Second {
			t.Fatalf("waited %s for a one-second sync", elapsed)
		}
		if err != nil {
			t.Fatal(err)
		}
		got := response.(pluginapi.ModelResponse).Models
		var ids []string
		for _, m := range got {
			ids = append(ids, m.ID)
		}
		if !slices.Equal(ids, []string{"gemini-helium", "gemini-helium-search", "future-model"}) {
			t.Fatalf("registered %v", ids)
		}
		if got[0].Thinking == nil || len(got[0].Thinking.Levels) != 5 || got[1].Name != "models/gemini-helium-search" {
			t.Fatalf("bad model metadata: %+v", got)
		}
	})
}

func TestModelDiscoveryTimeoutUsesLastCatalog(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p, pool, req := discoveryFixture(t)
		pool.SetTransition(discoveryID, aistudio.AccountSyncing, "")
		start := time.Now()
		res, err := p.HandleMethod(pluginabi.MethodModelForAuth, req)
		if err != nil {
			t.Fatal(err)
		}
		if elapsed := time.Since(start); elapsed <= 0 || elapsed > 10*time.Second {
			t.Fatalf("unexpected discovery wait %s", elapsed)
		}
		got := res.(pluginapi.ModelResponse).Models
		if len(got) != 1 || got[0].ID != "gemini-3.8-flash" {
			t.Fatalf("lost or supplemented account catalog: %+v", got)
		}
	})
}

func TestModelDiscoveryDisabledDuringSync(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		p, pool, req := discoveryFixture(t)
		pool.SetTransition(discoveryID, aistudio.AccountSyncing, "")
		time.AfterFunc(time.Second, func() {
			if _, err := pool.SetEnabled(discoveryID, false); err != nil {
				t.Error(err)
			}
		})
		res, err := p.HandleMethod(pluginabi.MethodModelForAuth, req)
		if err != nil {
			t.Fatal(err)
		}
		if models := res.(pluginapi.ModelResponse).Models; len(models) != 0 {
			t.Fatalf("published %d models for disabled account", len(models))
		}
	})
}

func TestModelDiscoveryFallbackAndSearchSetting(t *testing.T) {
	p := cpa.NewPlugin(nil)
	t.Cleanup(func() { _, _ = p.HandleMethod(pluginabi.MethodPluginShutdown, nil) })
	dir := t.TempDir()
	for _, settings := range []struct {
		yaml           string
		helium, search bool
	}{
		{"", true, true},
		{"search_model_aliases: false", true, false},
		{"hide_models: gemini-helium", false, false},
	} {
		cfg := "data_dir: " + dir + "\nauto_start: false\n" + settings.yaml
		reg, _ := json.Marshal(map[string]any{"config_yaml": []byte(cfg)})
		if _, err := p.HandleMethod(pluginabi.MethodPluginRegister, reg); err != nil {
			t.Fatal(err)
		}
		res, err := p.HandleMethod(pluginabi.MethodModelStatic, nil)
		if err != nil {
			t.Fatal(err)
		}
		ids := make(map[string]bool)
		for _, m := range res.(pluginapi.ModelResponse).Models {
			ids[m.ID] = true
		}
		if ids["gemini-helium"] != settings.helium || ids["gemini-helium-search"] != settings.search ||
			!ids["gemini-4-hydrogen"] || !ids["gemini-decision-2"] || ids["gemini-4-argon"] {
			t.Fatalf("settings %q: unexpected fallback models %v", settings.yaml, ids)
		}
	}
}
