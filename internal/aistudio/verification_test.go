package aistudio

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/Mag1cFall/AIStudio2API/internal/camoufoxnative"
)

func TestVerificationGenerationRequiresOneCompleteGemmaResponse(t *testing.T) {
	for _, tc := range []struct {
		name      string
		err       error
		wantError bool
	}{
		{name: "success"},
		{name: "still blocked", err: &RPCError{StatusCode: 403, Code: 7, Message: "Your account must be verified before it can continue using the Gemini API."}},
		{name: "generic forbidden", err: &RPCError{StatusCode: 403, Code: 7}, wantError: true},
		{name: "rate limit", err: &RPCError{StatusCode: 429, Code: 8}, wantError: true},
		{name: "interrupted", err: io.ErrUnexpectedEOF, wantError: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			store := NewAccountStore(t.TempDir())
			cfg := DefaultAccountConfig("test@example.com")
			cfg.Locale, cfg.Timezone = "en-US", "UTC"
			acc, publish, err := store.Create(cfg, StorageState{Cookies: testValidSigningCookies("test")})
			if err != nil {
				t.Fatal(err)
			}
			if err := publish.Release(); err != nil {
				t.Fatal(err)
			}
			model := Model{ID: "gemma-4-26b-a4b-it", Methods: []string{"generateContent"},
				Capabilities: map[string]bool{"chat_model": true, "capability_code_64": true}, InputTokenLimit: 8192, OutputTokenLimit: 8192}
			acc.Models = []Model{model}
			pool := NewAccountPool([]*Account{acc}, 1)
			if err := pool.MarkRestricted(acc.ID, &camoufoxnative.AccessDenial{
				Err: camoufoxnative.ErrAccountVerification, URL: camoufoxnative.AccountVerificationURL,
			}); err != nil {
				t.Fatal(err)
			}
			if err := pool.MarkReady(acc.ID); err != nil || acc.State != AccountRestricted {
				t.Fatalf("re-login cleared generation restriction: %v %s", err, acc.State)
			}
			lease, err := pool.AcquireFor(t.Context(), AccountSelection{AccountID: acc.ID, anyState: true})
			if err != nil {
				t.Fatal(err)
			}
			defer lease.Release()
			transport := &scriptedProtectedTransport{}
			transport.attempts = append(transport.attempts, func(_ context.Context, req GenerateRequest, rpc RPCRequest) (*RPCResponse, error) {
				if req.AccountID != acc.ID || req.Model != model.ID || len(req.Contents) != 1 ||
					len(req.Contents[0].Parts) != 1 || req.Contents[0].Parts[0].Text != "Hi" ||
					req.Config.MaxOutputTokens == nil || *req.Config.MaxOutputTokens != 1 ||
					req.MaxRegenerations == nil || *req.MaxRegenerations != 0 {
					t.Errorf("unexpected verification request: %+v", req)
				}
				if errors.Is(tc.err, io.ErrUnexpectedEOF) {
					return &RPCResponse{StatusCode: 200, Body: io.NopCloser(strings.NewReader("[["))}, nil
				}
				if tc.err != nil {
					return nil, tc.err
				}
				return &RPCResponse{StatusCode: 200, Header: http.Header{"Content-Type": {JSONProtobufContentType}},
					Body: makeGenerateStreamBody(t, makeWireFrame([][]any{makeWirePart("Hi", false, "")}, 2))}, nil
			})
			client := NewClient(ClientOptions{Protected: transport})
			client.setModelCatalog(acc.ID, modelCatalog{
				models: acc.Models,
				entries: map[string]modelEntry{model.ID: {model: model, defaults: GenerationDefaults{
					MaxOutputTokens: 8192, MaxOutputTokensSupported: true,
				}}},
			})
			err = NewPooledService(pool, client).checkAccountVerification(t.Context(), lease)
			if (err != nil) != tc.wantError || transport.calls != 1 {
				t.Fatalf("calls=%d err=%v", transport.calls, err)
			}
			if pool.VerificationRequired(acc.ID) != (tc.err != nil) || (acc.State == AccountReady) != (tc.err == nil) {
				t.Fatalf("unexpected state %s after %s", acc.State, tc.name)
			}
		})
	}
}
