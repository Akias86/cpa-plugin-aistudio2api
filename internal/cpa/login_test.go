package cpa

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Mag1cFall/AIStudio2API/internal/api"
	"github.com/Mag1cFall/AIStudio2API/internal/pluginapi"
)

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
	account := api.AdminAccount{ID: id}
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
