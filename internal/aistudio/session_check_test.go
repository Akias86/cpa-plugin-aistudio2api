package aistudio

import (
	"errors"
	"io"
	"net/http"
	"strings"
	"sync"
	"testing"

	"github.com/Mag1cFall/AIStudio2API/internal/camoufoxnative"
)

func TestQuotaProbeReadsOnlyLoginTierAndModels(t *testing.T) {
	state, err := ParseCookieText("SAPISID=a; __Secure-1PAPISID=b; __Secure-3PAPISID=c; __Secure-1PSID=d")
	if err != nil {
		t.Fatal(err)
	}
	rt := &goWAARuntime{session: &sessionCookies{state: state}, pageURL: aiStudioOrigin + "/prompts/new_chat"}
	replies := map[string]string{
		rt.pageURL:        `<html><script>{"WIu0Nc":"test-key"}</script></html>`,
		loggingContextURL: `[1,"B"]`,
		makerSuiteRPCURL + "GetAiStudioBenefitTier": `[1]`,
		makerSuiteRPCURL + "ListModels":             `[[["models/basic",null,null,"Basic",null,1024,256,["generateContent"]]]]`,
	}
	var mu sync.Mutex
	calls := map[string]int{}
	rt.client = &http.Client{Transport: pageModelRoundTripFunc(func(req *http.Request) (*http.Response, error) {
		url := req.URL.String()
		mu.Lock()
		calls[url]++
		mu.Unlock()
		body, ok := replies[url]
		if !ok {
			t.Errorf("unexpected request %s", url)
			return nil, errors.New("unexpected request")
		}
		if url == rt.pageURL {
			if req.Method != http.MethodGet {
				t.Error("expected page navigation")
			}
		} else if req.Method != http.MethodPost || req.Header.Get("Authorization") == "" {
			t.Error("RPC did not use the selected session")
		} else if url != loggingContextURL {
			b, err := io.ReadAll(req.Body)
			if err != nil || string(b) != "[]" || req.Header.Get("X-Goog-Ext-519733851-Bin") == "" {
				t.Errorf("unexpected catalog request %s", url)
			}
		}
		return &http.Response{Request: req, StatusCode: http.StatusOK, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(body))}, nil
	})}
	var page camoufoxnative.PageCatalog
	if err := rt.checkSession(t.Context(), &page); err != nil {
		t.Fatal(err)
	}
	for url := range replies {
		if calls[url] != 1 {
			t.Errorf("%s requested %d times", url, calls[url])
		}
	}
	tier, catalog, err := decodePageCatalog(page)
	if err != nil || tier != BenefitTierPro || len(catalog.models) != 1 || catalog.models[0].ID != "basic" {
		t.Fatalf("tier=%v models=%d err=%v", tier, len(catalog.models), err)
	}
}

func TestCheckSessionRequiresAuthenticatedResponse(t *testing.T) {
	for _, tc := range []struct {
		name       string
		pageStatus int
		redirect   string
		rpcStatus  int
		rpcBody    string
		want       error
	}{
		{"login redirect", 302, "https://accounts.google.com/signin", 0, "", camoufoxnative.ErrAuthenticationRequired},
		{"service denied", 302, "https://accounts.google.com/info/servicerestricted", 0, "", camoufoxnative.ErrServiceRestricted},
		{"unauthorized page", 401, "", 0, "", camoufoxnative.ErrAuthenticationRequired},
		{"revoked after page load", 200, "", 401, `[16,"Unauthenticated"]`, camoufoxnative.ErrAuthenticationRequired},
		{"login redirect during RPC", 200, "https://accounts.google.com/signin?continue=secret", 302, "", camoufoxnative.ErrAuthenticationRequired},
		{"restricted during RPC", 200, "https://accounts.google.com/info/servicerestricted", 302, "", camoufoxnative.ErrServiceRestricted},
		{"workspace disabled", 200, "", 403, `[7,"AI Studio app is disabled."]`, camoufoxnative.ErrWorkspaceDisabled},
		{"region", 200, "", 403, `[7,"Region not supported."]`, camoufoxnative.ErrRegionNotSupported},
		{"verified", 200, "", 200, `[1,"B"]`, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			state, err := ParseCookieText("SAPISID=a; __Secure-1PAPISID=b; __Secure-3PAPISID=c; __Secure-1PSID=d")
			if err != nil {
				t.Fatal(err)
			}
			rt := &goWAARuntime{session: &sessionCookies{state: state}, pageURL: aiStudioOrigin + "/prompts/new_chat"}
			calls := 0
			rt.client = &http.Client{
				CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
				Transport: pageModelRoundTripFunc(func(req *http.Request) (*http.Response, error) {
					calls++
					resp := &http.Response{Request: req, Header: make(http.Header)}
					switch {
					case calls == 1 && req.URL.String() == rt.pageURL && req.Method == http.MethodGet:
						resp.StatusCode = tc.pageStatus
						resp.Header.Set("Location", tc.redirect)
						resp.Body = io.NopCloser(strings.NewReader(`<html><script>{"WIu0Nc":"test-key"}</script></html>`))
					case calls == 2 && req.URL.String() == loggingContextURL && req.Method == http.MethodPost:
						if req.Header.Get("Authorization") == "" {
							t.Error("missing authenticated session check")
						}
						resp.StatusCode = tc.rpcStatus
						resp.Header.Set("Location", tc.redirect)
						resp.Body = io.NopCloser(strings.NewReader(tc.rpcBody))
					default:
						t.Fatalf("unexpected request %s %s", req.Method, req.URL)
					}
					return resp, nil
				}),
			}
			if err := rt.checkSession(t.Context(), nil); !errors.Is(err, tc.want) {
				t.Fatalf("got %v, want %v", err, tc.want)
			}
			if (calls == 2) != (tc.rpcStatus != 0) {
				t.Fatalf("unexpected request count %d", calls)
			}
		})
	}
}
