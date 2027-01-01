// SPDX-License-Identifier: MITNC-1.0
// Copyright (c) 2026 dailylights — original ds2api-next contribution (MIT + NO CLAUDE).

package weblogin

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"

	"ds2api/internal/account"
	"ds2api/internal/config"
)

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func staticClient(status int, headers http.Header, body string) *http.Client {
	return &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		return &http.Response{
			StatusCode: status,
			Header:     headers.Clone(),
			Body:       io.NopCloser(strings.NewReader(body)),
			Request:    r,
		}, nil
	})}
}

func newAutomationHandler(t *testing.T) (*Handler, chi.Router) {
	t.Helper()
	t.Setenv("DS2API_CONFIG_JSON", `{"accounts":[]}`)
	store := config.LoadStore()
	h := NewHandler(store, account.NewPool(store))
	h.States = newStateStore()
	r := chi.NewRouter()
	RegisterRoutes(r, h)
	return h, r
}

func TestSingleUseStateBookmarkletCapture(t *testing.T) {
	h, r := newAutomationHandler(t)

	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/login/capture-state", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("capture-state status = %d", rec.Code)
	}
	var stateResp struct {
		State       string `json:"state"`
		Bookmarklet string `json:"bookmarklet"`
		CapturePath string `json:"capture_path"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &stateResp); err != nil {
		t.Fatalf("decode state: %v", err)
	}
	if len(stateResp.State) < 16 || !strings.Contains(stateResp.Bookmarklet, "__DS2_ENDPOINT__") {
		t.Fatalf("invalid state response: %+v", stateResp)
	}
	// Same-origin status advertises new endpoints
	statusRec := httptest.NewRecorder()
	r.ServeHTTP(statusRec, httptest.NewRequest(http.MethodGet, "/login/status", nil))
	if !strings.Contains(statusRec.Body.String(), "/login/tokens/check") || !strings.Contains(statusRec.Body.String(), "/login/diagnose") {
		t.Fatalf("status missing automation endpoints: %s", statusRec.Body.String())
	}

	// Preflight must NOT consume state
	pre := httptest.NewRequest(http.MethodOptions, "/login/capture?state="+stateResp.State, nil)
	pre.Header.Set("Origin", "https://chat.deepseek.com")
	preRec := httptest.NewRecorder()
	r.ServeHTTP(preRec, pre)
	if preRec.Code != http.StatusNoContent || preRec.Header().Get("Access-Control-Allow-Origin") != "https://chat.deepseek.com" {
		t.Fatalf("preflight failed: %d %v", preRec.Code, preRec.Header())
	}
	if !h.States.exists(stateResp.State) {
		t.Fatal("preflight consumed the single-use state")
	}

	// Cross-origin bookmarklet POST with valid state succeeds
	body := `{"token":"eyJhbGciOiJIUzI1NiJ9.eyJzdWIiOiIxMjM0NTY3ODkwIn0.signature_padding_12345","cookies":"cf_clearance=bm; sid=x","name":"书签回传"}`
	post := httptest.NewRequest(http.MethodPost, "/login/capture?state="+stateResp.State, strings.NewReader(body))
	post.Header.Set("Origin", "https://chat.deepseek.com")
	post.Header.Set("Content-Type", "text/plain")
	postRec := httptest.NewRecorder()
	r.ServeHTTP(postRec, post)
	if postRec.Code != http.StatusOK || !strings.Contains(postRec.Body.String(), `"success":true`) {
		t.Fatalf("bookmarklet capture failed: %d %s", postRec.Code, postRec.Body.String())
	}
	if postRec.Header().Get("Access-Control-Allow-Origin") != "https://chat.deepseek.com" {
		t.Fatal("missing CORS header on state-authorized capture")
	}
	if len(h.Store.Snapshot().Accounts) != 1 || h.Store.Snapshot().Accounts[0].Cookies != "cf_clearance=bm; sid=x" {
		t.Fatalf("captured account not persisted: %+v", h.Store.Snapshot().Accounts)
	}

	// Replay of consumed state is rejected
	replay := httptest.NewRequest(http.MethodPost, "/login/capture?state="+stateResp.State, strings.NewReader(body))
	replayRec := httptest.NewRecorder()
	r.ServeHTTP(replayRec, replay)
	if replayRec.Code != http.StatusForbidden {
		t.Fatalf("replayed state should be 403, got %d", replayRec.Code)
	}
	// Unknown state is rejected
	bogus := httptest.NewRequest(http.MethodPost, "/login/capture?state=0123456789abcdef012345", strings.NewReader(body))
	bogusRec := httptest.NewRecorder()
	r.ServeHTTP(bogusRec, bogus)
	if bogusRec.Code != http.StatusForbidden {
		t.Fatalf("unknown state should be 403, got %d", bogusRec.Code)
	}
}

func TestEgressAutoFailoverOnWaf429(t *testing.T) {
	h, r := newAutomationHandler(t)
	wafHeaders := http.Header{"Server": []string{"CW"}, "Content-Type": []string{"text/html"}}
	okHeaders := http.Header{"Content-Type": []string{"text/html; charset=utf-8"}}
	e := &egress{
		targets:  []*url.URL{nil, nil},
		clients:  []*http.Client{staticClient(http.StatusTooManyRequests, wafHeaders, "<h1>Request Blocked</h1>"), staticClient(http.StatusOK, okHeaders, "<html><body>DeepSeek</body></html>")},
		blocked:  make(map[int]time.Time),
		cooldown: time.Minute,
	}
	h.Egress = e

	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/login", nil))
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "data-ds2api-login-capture") {
		t.Fatalf("expected automatic failover to healthy egress, got %d: %s", rec.Code, rec.Body.String()[:min(300, rec.Body.Len())])
	}
	if e.current != 1 {
		t.Fatalf("active egress should have switched to 1, got %d", e.current)
	}
}

func TestAllEgressBlockedRendersBookmarkletFallback(t *testing.T) {
	h, r := newAutomationHandler(t)
	wafHeaders := http.Header{"Server": []string{"CW"}}
	e := &egress{
		targets: []*url.URL{nil},
		clients: []*http.Client{staticClient(http.StatusTooManyRequests, wafHeaders, "Request Blocked")},
		blocked: make(map[int]time.Time),
	}
	h.Egress = e
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/login", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("fallback status = %d", rec.Code)
	}
	page := rec.Body.String()
	for _, want := range []string{"自动降级引导", "DS2API 一键回传", "/login/capture?state=", "__DS2_ENDPOINT__", "复制书签代码"} {
		if !strings.Contains(page, want) {
			t.Fatalf("fallback page missing %q", want)
		}
	}
}

func TestDiagnoseAndTokensCheck(t *testing.T) {
	h, r := newAutomationHandler(t)
	wafHeaders := http.Header{"Server": []string{"CW"}}
	okHeaders := http.Header{"Content-Type": []string{"text/html"}}
	healthyAPI := &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		body := "<html>ok</html>"
		if strings.Contains(r.URL.Path, "/api/v0/") {
			body = `{"code":40003,"msg":"","data":{"biz_code":40003,"biz_msg":"invalid token"}}`
		}
		return &http.Response{
			StatusCode: http.StatusOK,
			Header:     okHeaders.Clone(),
			Body:       io.NopCloser(strings.NewReader(body)),
			Request:    r,
		}, nil
	})}
	e := &egress{
		targets:  []*url.URL{nil, nil},
		clients:  []*http.Client{staticClient(http.StatusTooManyRequests, wafHeaders, "Request Blocked"), healthyAPI},
		blocked:  make(map[int]time.Time),
		cooldown: time.Minute,
	}
	h.Egress = e

	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/login/diagnose", nil))
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"ok":true`) || e.current != 1 {
		t.Fatalf("diagnose should auto-switch to healthy egress: %d %s current=%d", rec.Code, rec.Body.String(), e.current)
	}
	cross := httptest.NewRequest(http.MethodGet, "/login/diagnose", nil)
	cross.Header.Set("Origin", "https://evil.example")
	crossRec := httptest.NewRecorder()
	r.ServeHTTP(crossRec, cross)
	if crossRec.Code != http.StatusForbidden {
		t.Fatalf("cross-origin diagnose should be 403, got %d", crossRec.Code)
	}

	// Add one valid and one expired account
	_ = h.Store.Update(func(c *config.Config) error {
		c.Accounts = append(c.Accounts,
			config.Account{Email: "ok@example.com", Token: strings.Repeat("a", 60)},
			config.Account{Email: "expired@example.com", Token: strings.Repeat("b", 60)},
		)
		return nil
	})
	h.Verifier = func(_ context.Context, token, _, _ string) (string, string, bool, error) {
		if strings.HasPrefix(token, "b") {
			return "", "", false, &hardRejectError{msg: "expired"}
		}
		return "ok@example.com", "", true, nil
	}
	tokRec := httptest.NewRecorder()
	r.ServeHTTP(tokRec, httptest.NewRequest(http.MethodGet, "/login/tokens/check", nil))
	if tokRec.Code != http.StatusOK {
		t.Fatalf("tokens/check status = %d", tokRec.Code)
	}
	var check struct {
		Checked      int `json:"checked"`
		ExpiredCount int `json:"expired_count"`
	}
	if err := json.Unmarshal(tokRec.Body.Bytes(), &check); err != nil {
		t.Fatal(err)
	}
	if check.Checked != 2 || check.ExpiredCount != 1 || !strings.Contains(tokRec.Body.String(), "expired@example.com") {
		t.Fatalf("unexpected token check result: %s", tokRec.Body.String())
	}
}

func TestMultiProxyEnvParsing(t *testing.T) {
	t.Setenv("DS2API_LOGIN_PROXY", "http://127.0.0.1:7890, http://127.0.0.1:7891; invalid-entry")
	e := newEgress(os.Getenv("DS2API_LOGIN_PROXY"))
	st := e.status()
	if st["proxy_count"] != 2 || st["egress_count"] != 3 || st["active_proxy"] != "127.0.0.1:7890" {
		t.Fatalf("unexpected egress status: %+v", st)
	}
	if e.onWafBlock() != true || e.status()["active_proxy"] != "127.0.0.1:7891" {
		t.Fatalf("failover did not advance: %+v", e.status())
	}
}

func TestFallbackPageUsesInjectedDirectBase(t *testing.T) {
	h, r := newAutomationHandler(t)
	wafHeaders := http.Header{"Server": []string{"CW"}}
	h.Egress = &egress{
		targets: []*url.URL{nil},
		clients: []*http.Client{staticClient(http.StatusTooManyRequests, wafHeaders, "Request Blocked")},
		blocked: make(map[int]time.Time),
	}
	req := httptest.NewRequest(http.MethodGet, "/login", nil)
	req.Header.Set("X-Ds2api-Direct-Base", "http://127.0.0.1:22218")
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"http://127.0.0.1:22218"`) {
		t.Fatalf("fallback page missing injected direct base: %s", rec.Body.String()[:min(300, rec.Body.Len())])
	}
}

func TestAPIBlockedReturns429JSONInsteadOfFallbackHTML(t *testing.T) {
	h, r := newAutomationHandler(t)
	wafHeaders := http.Header{"Server": []string{"CW"}, "Content-Type": []string{"text/html"}}
	e := &egress{
		targets:  []*url.URL{nil},
		clients:  []*http.Client{staticClient(http.StatusTooManyRequests, wafHeaders, "<html><title>Error - Request Blocked</title></html>")},
		blocked:  make(map[int]time.Time),
		cooldown: time.Minute,
	}
	h.Egress = e

	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v0/users/me", nil))
	if rec.Code != http.StatusTooManyRequests {
		t.Fatalf("API block should return 429 JSON, got %d: %s", rec.Code, rec.Body.String())
	}
	if rec.Header().Get("X-Ds2api-Egress-Blocked") != "1" {
		t.Fatal("missing egress-blocked header")
	}
	var body map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("API block must be JSON, got %q", rec.Body.String())
	}
	if blocked, _ := body["egress_blocked"].(bool); !blocked {
		t.Fatalf("missing egress_blocked flag: %#v", body)
	}
}

func TestLoginFallbackRouteRendersRecoveryPage(t *testing.T) {
	h, r := newAutomationHandler(t)
	_ = h
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/login/fallback", nil))
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "自动降级引导") {
		t.Fatalf("expected forced fallback page, got %d", rec.Code)
	}
}
