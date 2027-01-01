// SPDX-License-Identifier: MITNC-1.0
// Copyright (c) 2026 dailylights — original ds2api-next contribution (MIT + NO CLAUDE).

package weblogin

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/go-chi/chi/v5"

	"ds2api/internal/account"
	"ds2api/internal/config"
)

func newTestRouter(t *testing.T, rawConfig string) (*Handler, http.Handler) {
	t.Helper()
	t.Setenv("DS2API_CONFIG_JSON", rawConfig)
	store := config.LoadStore()
	h := NewHandler(store, account.NewPool(store))
	h.Verifier = func(context.Context, string, string, string) (string, string, bool, error) {
		return "", "", true, nil
	}
	r := chi.NewRouter()
	RegisterRoutes(r, h)
	return h, r
}

func captureReq(method, path string, body []byte, origin string) *http.Request {
	req := httptest.NewRequest(method, path, bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	if origin != "" {
		req.Header.Set("Origin", origin)
	}
	return req
}

func TestRewriteHTMLInjectsCaptureAndRewritesAssets(t *testing.T) {
	html := `<!doctype html><html><head><script src="https://fe-static.deepseek.com/chat/app.js" integrity="sha256-abc"></script></head>` +
		`<body><div>hi</div><a href="https://chat.deepseek.com/sign_in">login</a></body></html>`
	out := rewriteHTML(html, "https://chat.deepseek.com", "https://fe-static.deepseek.com/chat")
	if !strings.Contains(out, `src="/cd/app.js"`) {
		t.Fatalf("static assets not rewritten: %s", out[:300])
	}
	if !strings.Contains(out, `<script data-ds2api-login-capture>`) || !strings.Contains(out, "fetch('/login/capture'") {
		t.Fatal("capture helper not injected")
	}
	if strings.Contains(out, "https://chat.deepseek.com") || strings.Contains(out, "https://fe-static.deepseek.com") {
		t.Fatal("upstream absolute URLs remain")
	}
	twice := rewriteHTML(out, "https://chat.deepseek.com", "https://fe-static.deepseek.com/chat")
	if strings.Count(twice, "data-ds2api-login-capture") != 1 {
		t.Fatal("capture helper injected twice")
	}
}

func TestDropCookieAttributes(t *testing.T) {
	got := dropCookieAttributes("cf_clearance=abc; Domain=.deepseek.com; Path=/; Secure; HttpOnly; SameSite=None")
	if got != "cf_clearance=abc; Path=/; SameSite=Lax" {
		t.Fatalf("unexpected cookie rewrite: %q", got)
	}
	if dropCookieAttributes(" ; Path=/") != "" {
		t.Fatal("empty cookie should be dropped")
	}
}

func TestSameOriginGuard(t *testing.T) {
	req := captureReq(http.MethodPost, "/login/capture", nil, "https://evil.example")
	if sameOrigin(req) {
		t.Fatal("foreign origin must be rejected")
	}
	req = captureReq(http.MethodPost, "/login/capture", nil, "http://127.0.0.1:3080")
	req.Host = "127.0.0.1:3080"
	if !sameOrigin(req) {
		t.Fatal("same origin should be accepted")
	}
	req = captureReq(http.MethodPost, "/login/capture", nil, "")
	if !sameOrigin(req) {
		t.Fatal("missing origin should be accepted for local clients")
	}
}

func TestCaptureCreatesAndUpdatesAccount(t *testing.T) {
	h, router := newTestRouter(t, `{"accounts":[]}`)
	payload, _ := json.Marshal(map[string]any{
		"token":      "eyJhbGciOiJIUzI1NiJ9.eyJzdWIiOiIxMjM0NTY3ODkwIn0.signature_padding_12345",
		"cookies":    "cf_clearance=tok1; session=abc",
		"device_id":  "11111111-2222-4333-8444-555555555555",
		"user_agent": "Mozilla/5.0",
		"email":      "user@example.com",
	})
	rec := httptest.NewRecorder()
	router.ServeHTTP(rec, captureReq(http.MethodPost, "/login/capture", payload, "http://127.0.0.1:3080"))
	if rec.Code != http.StatusOK {
		t.Fatalf("capture failed: %d %s", rec.Code, rec.Body.String())
	}
	var resp map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &resp)
	if resp["success"] != true || resp["identifier"] != "user@example.com" || resp["has_cookies"] != true {
		t.Fatalf("unexpected capture result: %v", resp)
	}
	if strings.Contains(rec.Body.String(), "eyJhbGci") {
		t.Fatal("capture response must not echo raw token")
	}
	snap := h.Store.Snapshot()
	if len(snap.Accounts) != 1 || snap.Accounts[0].Cookies != "cf_clearance=tok1; session=abc" {
		t.Fatalf("account not persisted with cookies: %+v", snap.Accounts)
	}
	if !strings.Contains(snap.Accounts[0].Remark, "device=11111111-2222-4333-8444-555555555555") {
		t.Fatalf("device id not recorded: %+v", snap.Accounts[0])
	}

	// Re-capture with the same email updates token/cookies instead of duplicating.
	payload, _ = json.Marshal(map[string]any{
		"token":   "eyJhbGciOiJIUzI1NiJ9.eyJzdWIiOiI5OTk5OTk5OTk5In0.signature_padding_67890",
		"cookies": "cf_clearance=tok2",
		"email":   "user@example.com",
	})
	rec = httptest.NewRecorder()
	router.ServeHTTP(rec, captureReq(http.MethodPost, "/login/capture", payload, ""))
	if rec.Code != http.StatusOK {
		t.Fatalf("update capture failed: %d %s", rec.Code, rec.Body.String())
	}
	snap = h.Store.Snapshot()
	if len(snap.Accounts) != 1 || snap.Accounts[0].Cookies != "cf_clearance=tok2" {
		t.Fatalf("expected in-place update: %+v", snap.Accounts)
	}
}

func TestCaptureRejections(t *testing.T) {
	_, router := newTestRouter(t, `{"accounts":[]}`)
	cases := []struct {
		name   string
		body   map[string]any
		origin string
		status int
	}{
		{"missing token", map[string]any{"email": "a@b.com"}, "", http.StatusBadRequest},
		{"short token", map[string]any{"token": "abc"}, "", http.StatusBadRequest},
		{"foreign origin", map[string]any{"token": "eyJhbGciOiJIUzI1NiJ9.eyJzdWIiOiIxMjM0NTY3ODkwIn0.signature_padding_12345"}, "https://evil.example", http.StatusForbidden},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			body, _ := json.Marshal(tc.body)
			rec := httptest.NewRecorder()
			router.ServeHTTP(rec, captureReq(http.MethodPost, "/login/capture", body, tc.origin))
			if rec.Code != tc.status {
				t.Fatalf("expected %d, got %d %s", tc.status, rec.Code, rec.Body.String())
			}
		})
	}
	if len(config.LoadStore().Snapshot().Accounts) != 0 {
		t.Fatal("rejected captures must not alter account pool")
	}
}

func TestCaptureHardRejectOnInvalidToken(t *testing.T) {
	t.Setenv("DS2API_CONFIG_JSON", `{"accounts":[]}`)
	// Replace verifier via a fresh handler with a hard reject.
	store := config.LoadStore()
	h := NewHandler(store, account.NewPool(store))
	h.Verifier = func(context.Context, string, string, string) (string, string, bool, error) {
		return "", "", false, &hardRejectError{msg: "upstream auth code=40003"}
	}
	r := chi.NewRouter()
	RegisterRoutes(r, h)
	body, _ := json.Marshal(map[string]any{"token": "eyJhbGciOiJIUzI1NiJ9.eyJzdWIiOiIxMjM0NTY3ODkwIn0.signature_padding_12345"})
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, captureReq(http.MethodPost, "/login/capture", body, ""))
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401, got %d %s", rec.Code, rec.Body.String())
	}
}

func TestLoginProxyInjectsCaptureIntoUpstreamHTML(t *testing.T) {
	var staticOrigin string
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/":
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			w.Header().Set("Set-Cookie", "cf_clearance=xyz; Domain=.deepseek.com; Secure")
			w.Header().Del("Content-Security-Policy")
			_, _ = w.Write([]byte(`<html><head><script src="` + staticOrigin + `/main.js"></script></head><body>DeepSeek</body></html>`))
		case "/api/v0/users/me":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"code":0,"data":{"biz_code":0,"biz_data":{"user":{"email":"web@example.com"}}}}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer upstream.Close()
	static := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/javascript")
		_, _ = w.Write([]byte("console.log('ok')"))
	}))
	defer static.Close()
	staticOrigin = static.URL

	// Direct handler with injected test upstream/static origins.
	store := config.LoadStore()
	h := NewHandler(store, account.NewPool(store))
	h.Upstream = upstream.URL
	h.StaticOrigin = static.URL
	r := chi.NewRouter()
	RegisterRoutes(r, h)

	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/login", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("login proxy failed: %d %s", rec.Code, rec.Body.String())
	}
	html := rec.Body.String()
	if !strings.Contains(html, "data-ds2api-login-capture") || !strings.Contains(html, `src="/cd/main.js"`) {
		t.Fatalf("HTML not rewritten: %s", html)
	}
	if got := rec.Header().Get("Set-Cookie"); got != "cf_clearance=xyz; Path=/; SameSite=Lax" {
		t.Fatalf("unexpected Set-Cookie rewrite: %q", got)
	}
	if rec.Header().Get("Content-Security-Policy") != "" {
		t.Fatal("CSP should be stripped on same-origin login page")
	}

	rec = httptest.NewRecorder()
	r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/cd/main.js", nil))
	if rec.Code != http.StatusOK || rec.Body.String() != "console.log('ok')" {
		t.Fatalf("static proxy failed: %d %s", rec.Code, rec.Body.String())
	}

	// Default verifier accepts a token accepted by the injected upstream.
	t.Setenv("DS2API_CONFIG_JSON", `{"accounts":[]}`)
	body, _ := json.Marshal(map[string]any{"token": "eyJhbGciOiJIUzI1NiJ9.eyJzdWIiOiIxMjM0NTY3ODkwIn0.signature_padding_12345"})
	rec = httptest.NewRecorder()
	r.ServeHTTP(rec, captureReq(http.MethodPost, "/login/capture", body, ""))
	if rec.Code != http.StatusOK {
		t.Fatalf("capture with default verifier failed: %d %s", rec.Code, rec.Body.String())
	}
	if len(h.Store.Snapshot().Accounts) != 1 || h.Store.Snapshot().Accounts[0].Email != "web@example.com" {
		t.Fatalf("verified identity not applied: %+v", h.Store.Snapshot().Accounts)
	}
}

func TestWafBlockRendersSameOriginFallbackPage(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Server", "CW")
		w.Header().Set("Block-Event-Id", "08-clou-test")
		w.WriteHeader(http.StatusTooManyRequests)
		_, _ = w.Write([]byte(`<html><body><h1>Request Blocked</h1>Huawei Cloud WAF</body></html>`))
	}))
	defer upstream.Close()

	t.Setenv("DS2API_CONFIG_JSON", `{"accounts":[]}`)
	store := config.LoadStore()
	h := NewHandler(store, account.NewPool(store))
	h.Upstream = upstream.URL
	r := chi.NewRouter()
	RegisterRoutes(r, h)

	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/login", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("fallback page should render with 200, got %d", rec.Code)
	}
	page := rec.Body.String()
	for _, want := range []string{"自动降级引导", "自动解析并导入账号", "/login/capture", "chat.deepseek.com/sign_in", "DS2API_LOGIN_PROXY"} {
		if !strings.Contains(page, want) {
			t.Fatalf("fallback page missing %q", want)
		}
	}
	if strings.Contains(page, "Huawei Cloud WAF") || strings.Contains(page, "data-ds2api-login-capture") {
		t.Fatal("raw WAF block page or capture script must not be returned")
	}
}

func TestBareProxyPathsDoNotReturn404(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/v0" {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"code":0}`))
			return
		}
		http.NotFound(w, r)
	}))
	defer upstream.Close()

	t.Setenv("DS2API_CONFIG_JSON", `{"accounts":[]}`)
	store := config.LoadStore()
	h := NewHandler(store, account.NewPool(store))
	h.Upstream = upstream.URL
	r := chi.NewRouter()
	RegisterRoutes(r, h)

	for _, p := range []string{"/cd", "/cd/"} {
		rec := httptest.NewRecorder()
		r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, p, nil))
		if rec.Code != http.StatusFound || rec.Header().Get("Location") != "/login" {
			t.Fatalf("bare %s expected 302 /login, got %d %q", p, rec.Code, rec.Header().Get("Location"))
		}
	}
	rec := httptest.NewRecorder()
	r.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v0", nil))
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"code":0`) {
		t.Fatalf("bare /api/v0 should proxy upstream, got %d %s", rec.Code, rec.Body.String())
	}
}
