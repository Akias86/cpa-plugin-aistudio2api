package cpa_test

import (
	"bytes"
	"encoding/json"
	"slices"
	"testing"
	"testing/synctest"
	"time"

	"github.com/Mag1cFall/AIStudio2API/internal/aistudio"
	"github.com/Mag1cFall/AIStudio2API/internal/cpa"
	"github.com/Mag1cFall/AIStudio2API/internal/pluginabi"
	"github.com/Mag1cFall/AIStudio2API/internal/pluginapi"
)

const discoveryID = "catalog@example.com"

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
		models = append(models, aistudio.Model{ID: "hidden-model"}, aistudio.Model{ID: "future-model"})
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
