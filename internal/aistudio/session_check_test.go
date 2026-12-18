package aistudio

import (
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/Mag1cFall/AIStudio2API/internal/camoufoxnative"
)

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
			if err := rt.checkSession(t.Context()); !errors.Is(err, tc.want) {
				t.Fatalf("got %v, want %v", err, tc.want)
			}
			if (calls == 2) != (tc.rpcStatus != 0) {
				t.Fatalf("unexpected request count %d", calls)
			}
		})
	}
}
