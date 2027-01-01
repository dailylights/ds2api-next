// SPDX-License-Identifier: MITNC-1.0
// Copyright (c) 2026 dailylights — original ds2api-next contribution (MIT + NO CLAUDE).

// Package weblogin implements a same-origin login proxy for DeepSeek Web.
//
// The user opens /login (proxied from chat.deepseek.com under this service's
// origin), completes the normal DeepSeek login — including any SMS / captcha /
// WAF second-factor — and an injected capture helper recovers the resulting
// token and cookies from localStorage/document.cookie and upserts them into the
// existing account pool. The password never passes through this service.
package weblogin

import (
	"bytes"
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/go-chi/chi/v5"

	"ds2api/internal/account"
	"ds2api/internal/config"
	"ds2api/internal/httpapi/admin/shared"
)

const (
	DefaultUpstreamOrigin = "https://chat.deepseek.com"
	DefaultStaticOrigin   = "https://fe-static.deepseek.com/chat"
	maxProxyBody          = 12 << 20
)

//go:embed capture.js
var captureScript string

// Handler serves the same-origin login proxy and its credential capture endpoint.
type Handler struct {
	Store        *config.Store
	Pool         *account.Pool
	Upstream     string // injectable for tests; defaults to DefaultUpstreamOrigin
	StaticOrigin string // injectable for tests; defaults to DefaultStaticOrigin
	Client       *http.Client
	Egress       *egress // optional multi-exit proxy rotator; nil means direct only
	States       *stateStore
	diagMu       sync.Mutex
	diagCache    cachedResult
	tokMu        sync.Mutex
	tokCache     cachedResult
	// Verifier optionally validates a captured token against upstream. If nil,
	// a default lightweight check against /api/v0/users/me is used.
	Verifier func(ctx context.Context, token, cookies, upstream string) (email, mobile string, verified bool, err error)
}

func NewHandler(store *config.Store, pool *account.Pool) *Handler {
	h := &Handler{
		Store:        store,
		Pool:         pool,
		Upstream:     DefaultUpstreamOrigin,
		StaticOrigin: DefaultStaticOrigin,
		Egress:       newEgress(os.Getenv("DS2API_LOGIN_PROXY")),
		States:       newStateStore(),
	}
	return h
}

func (h *Handler) upstream() string {
	if s := strings.TrimSpace(h.Upstream); s != "" {
		return strings.TrimRight(s, "/")
	}
	return DefaultUpstreamOrigin
}

func (h *Handler) staticOrigin() string {
	if s := strings.TrimSpace(h.StaticOrigin); s != "" {
		return strings.TrimRight(s, "/")
	}
	return DefaultStaticOrigin
}

func (h *Handler) client() *http.Client {
	if h.Client != nil {
		return h.Client
	}
	if h.Egress != nil {
		return h.Egress.client()
	}
	return directClient()
}

// RegisterRoutes mounts the same-origin browser login surface.
func RegisterRoutes(r chi.Router, h *Handler) {
	r.HandleFunc("/login", h.handleLogin)
	r.Get("/login/capture-state", h.handleCaptureState)
	r.Get("/login/fallback", h.handleLoginFallback)
	r.Get("/login/diagnose", h.handleDiagnose)
	r.Get("/login/tokens/check", h.handleTokensCheck)
	r.HandleFunc("/login/*", h.handleLogin)
	// DeepSeek 登录 SPA 会把地址栏推进 /sign_in；刷新该地址也需在同源下可用
	r.HandleFunc("/sign_in", h.handleSignIn)
	r.Get("/cd", h.handleCDRoot)
	r.Get("/cd/", h.handleCDRoot)
	r.HandleFunc("/cd/*", h.handleStatic)
	r.HandleFunc("/api/v0", h.handleUpstreamPassthrough)
	r.HandleFunc("/api/v0/*", h.handleUpstreamPassthrough)
	r.HandleFunc("/static/*", h.handleUpstreamPassthrough)
	r.Get("/manifest.json", h.handleUpstreamPassthrough)
	r.Get("/favicon.ico", h.handleUpstreamPassthrough)
}

// handleCDRoot avoids a bare 404 on /cd and /cd/ (static asset proxy root).
func (h *Handler) handleCDRoot(w http.ResponseWriter, r *http.Request) {
	http.Redirect(w, r, "/login", http.StatusFound)
}

type captureRequest struct {
	Token     string `json:"token"`
	Cookies   string `json:"cookies"`
	DeviceID  string `json:"device_id"`
	UserAgent string `json:"user_agent"`
	Name      string `json:"name"`
	Email     string `json:"email"`
	Mobile    string `json:"mobile"`
	State     string `json:"state"`
}

func (h *Handler) handleLogin(w http.ResponseWriter, r *http.Request) {
	switch r.URL.Path {
	case "/login/capture":
		if r.Method != http.MethodPost && r.Method != http.MethodOptions {
			writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"detail": "POST required"})
			return
		}
		h.handleCapture(w, r)
		return
	case "/login/debug":
		if r.Method == http.MethodPost {
			_, _ = io.Copy(io.Discard, io.LimitReader(r.Body, 4096))
			writeJSON(w, http.StatusOK, map[string]any{"ok": true})
			return
		}
	case "/login/status":
		if r.Method == http.MethodGet {
			writeJSON(w, http.StatusOK, map[string]any{
				"ok":                true,
				"capture_path":      "/login/capture",
				"state_path":        "/login/capture-state",
				"diagnose_path":     "/login/diagnose",
				"tokens_check_path": "/login/tokens/check",
				"account_count":     len(h.Store.Snapshot().Accounts),
				"egress":            h.Egress.status(),
				"direct_base":       strings.TrimSpace(r.Header.Get("X-Ds2api-Direct-Base")),
			})
			return
		}
	}
	// Everything else under /login is proxied to chat.deepseek.com with HTML injection.
	rest := strings.TrimPrefix(r.URL.Path, "/login")
	if rest == "" {
		rest = "/"
	}
	h.proxy(w, r, h.upstream()+rest+r.URL.RawQuery, true)
}

// handleLoginFallback forces the same-origin recovery page even when the
// upstream HTML sign-in page itself is reachable but its API endpoints are
// WAF-blocked (the official page then shows a generic "network error" toast).
func (h *Handler) handleLoginFallback(w http.ResponseWriter, r *http.Request) {
	h.renderFallback(w, r, "官方登录 API 出口受限（HTTP 429 / WAF）")
}

func (h *Handler) handleSignIn(w http.ResponseWriter, r *http.Request) {
	h.proxy(w, r, h.upstream()+"/sign_in"+r.URL.RawQuery, true)
}

func (h *Handler) handleStatic(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"detail": "GET required"})
		return
	}
	rest := strings.TrimPrefix(r.URL.Path, "/cd")
	h.proxy(w, r, h.staticOrigin()+rest+r.URL.RawQuery, false)
}

func (h *Handler) handleUpstreamPassthrough(w http.ResponseWriter, r *http.Request) {
	h.proxy(w, r, h.upstream()+r.URL.RequestURI(), false)
}

func allowBookmarkletCORS(w http.ResponseWriter, r *http.Request) {
	if origin := strings.TrimSpace(r.Header.Get("Origin")); origin != "" {
		w.Header().Set("Access-Control-Allow-Origin", origin)
		w.Header().Set("Vary", "Origin")
		w.Header().Set("Access-Control-Allow-Credentials", "true")
	}
	w.Header().Set("Access-Control-Allow-Methods", "POST, OPTIONS")
	w.Header().Set("Access-Control-Allow-Headers", "Content-Type")
	w.Header().Set("Access-Control-Max-Age", "600")
}

func (h *Handler) handleCapture(w http.ResponseWriter, r *http.Request) {
	queryState := strings.TrimSpace(r.URL.Query().Get("state"))
	if r.Method == http.MethodOptions {
		if h.States.exists(queryState) {
			allowBookmarkletCORS(w, r)
			w.WriteHeader(http.StatusNoContent)
			return
		}
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"detail": "POST required"})
		return
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, 64<<10))
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"detail": "invalid body"})
		return
	}
	var req captureRequest
	if err := json.Unmarshal(body, &req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"detail": "invalid json"})
		return
	}
	state := queryState
	if state == "" {
		state = strings.TrimSpace(req.State)
	}
	if state != "" {
		// Single-use state authorizes cross-origin bookmarklet capture.
		if !h.States.consume(state) {
			writeJSON(w, http.StatusForbidden, map[string]any{"detail": "capture state expired or already used"})
			return
		}
		allowBookmarkletCORS(w, r)
	} else if !sameOrigin(r) {
		writeJSON(w, http.StatusForbidden, map[string]any{"detail": "cross-origin capture rejected"})
		return
	}
	req.Token = strings.TrimSpace(req.Token)
	if !isPlausibleToken(req.Token) {
		writeJSON(w, http.StatusBadRequest, map[string]any{"detail": "missing or invalid token"})
		return
	}
	req.Cookies = strings.TrimSpace(req.Cookies)
	req.Email = strings.TrimSpace(req.Email)
	req.Mobile = config.NormalizeMobileForStorage(strings.TrimSpace(req.Mobile))
	req.DeviceID = strings.TrimSpace(req.DeviceID)
	req.Name = strings.TrimSpace(req.Name)
	if req.Name == "" {
		req.Name = "网页登录"
	}

	verified := false
	verifier := h.Verifier
	if verifier == nil {
		verifier = h.verifyWithUpstream
	}
	vEmail, vMobile, ok, verifyErr := verifier(r.Context(), req.Token, req.Cookies, h.upstream())
	if ok {
		verified = true
		if req.Email == "" {
			req.Email = vEmail
		}
		if req.Mobile == "" {
			req.Mobile = config.NormalizeMobileForStorage(vMobile)
		}
	} else if verifyErr != nil && isHardReject(verifyErr) {
		config.Logger.Warn("[weblogin] captured token rejected by upstream", "error", verifyErr)
		writeJSON(w, http.StatusUnauthorized, map[string]any{"detail": "上游拒绝该登录态，请重新登录"})
		return
	}

	remark := "browser-login"
	if req.DeviceID != "" {
		remark += " device=" + req.DeviceID
	}
	newAcc := shared.NormalizeAccountForStorage(config.Account{
		Name:    req.Name,
		Remark:  remark,
		Email:   req.Email,
		Mobile:  req.Mobile,
		Token:   req.Token,
		Cookies: req.Cookies,
	})
	if newAcc.Identifier() == "" {
		newAcc.Email = "web-" + tokenFingerprint(req.Token) + "@deepseek.local"
		newAcc = shared.NormalizeAccountForStorage(newAcc)
	}

	identifier := ""
	err = h.Store.Update(func(c *config.Config) error {
		// 1) Update an existing account with the same email/mobile.
		for i := range c.Accounts {
			acc := c.Accounts[i]
			if newAcc.Email != "" && strings.EqualFold(acc.Email, newAcc.Email) {
				c.Accounts[i].Token = newAcc.Token
				if newAcc.Cookies != "" {
					c.Accounts[i].Cookies = newAcc.Cookies
				}
				if newAcc.Mobile != "" {
					c.Accounts[i].Mobile = newAcc.Mobile
				}
				c.Accounts[i].Disabled = false
				identifier = c.Accounts[i].Identifier()
				return nil
			}
			if newAcc.Mobile != "" && config.CanonicalMobileKey(acc.Mobile) == config.CanonicalMobileKey(newAcc.Mobile) {
				c.Accounts[i].Token = newAcc.Token
				if newAcc.Cookies != "" {
					c.Accounts[i].Cookies = newAcc.Cookies
				}
				if newAcc.Email != "" {
					c.Accounts[i].Email = newAcc.Email
				}
				c.Accounts[i].Disabled = false
				identifier = c.Accounts[i].Identifier()
				return nil
			}
			// 2) Same token already stored (e.g. re-capture from same browser).
			if acc.Token != "" && acc.Token == newAcc.Token {
				if newAcc.Cookies != "" {
					c.Accounts[i].Cookies = newAcc.Cookies
				}
				identifier = acc.Identifier()
				return nil
			}
		}
		c.Accounts = append(c.Accounts, newAcc)
		identifier = newAcc.Identifier()
		return nil
	})
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"detail": err.Error()})
		return
	}
	h.Pool.Reset()
	config.Logger.Info("[weblogin] captured credentials", "identifier", identifier, "verified", verified, "has_cookies", newAcc.Cookies != "")
	respBody := map[string]any{"success": true, "identifier": identifier, "verified": verified, "has_cookies": newAcc.Cookies != ""}
	if !verified && !strings.EqualFold(strings.TrimSpace(os.Getenv("DS2API_LOGIN_VERIFY")), "false") {
		// 校验通道不可用（常见于服务器出口被 WAF 限流）：token 已入库但真伪未知，
		// 提示用户对话若报 token invalid 需重新网页登录抓取。
		respBody["warning"] = "未能在线校验登录态（出口受限），已入库；若对话报 token invalid，请重新网页登录抓取"
	}
	writeJSON(w, http.StatusOK, respBody)
}

func isPlausibleToken(s string) bool {
	if len(s) < 24 {
		return false
	}
	for _, r := range s {
		if !((r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') || strings.ContainsRune("._~+/=-:", r)) {
			return false
		}
	}
	return true
}

func tokenFingerprint(s string) string {
	if len(s) > 12 {
		return s[:12]
	}
	return s
}

// hardRejectError marks definite credential rejection (as opposed to transient network failure).
type hardRejectError struct{ msg string }

func (e *hardRejectError) Error() string { return e.msg }
func isHardReject(err error) bool {
	var target *hardRejectError
	return errors.As(err, &target)
}

// verifyWithUpstream checks the captured token against /api/v0/users/me (non-fatal
// on network/CSP hiccups; fatal when upstream explicitly reports invalid auth).
func (h *Handler) verifyWithUpstream(ctx context.Context, token, cookies, upstream string) (string, string, bool, error) {
	if strings.EqualFold(strings.TrimSpace(os.Getenv("DS2API_LOGIN_VERIFY")), "false") {
		return "", "", false, nil
	}
	reqCtx, cancel := context.WithTimeout(ctx, 6*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, upstream+"/api/v0/users/me", nil)
	if err != nil {
		return "", "", false, err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	if cookies != "" {
		req.Header.Set("Cookie", cookies)
	}
	req.Header.Set("Accept", "application/json")
	resp, err := h.client().Do(req)
	if err != nil {
		return "", "", false, err
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden {
		return "", "", false, &hardRejectError{msg: "upstream unauthorized"}
	}
	var payload struct {
		Code int `json:"code"`
		Msg  string `json:"msg"`
		Data struct {
			BizCode int `json:"biz_code"`
			BizMsg  string `json:"biz_msg"`
			BizData struct {
				User struct {
					Email  string `json:"email"`
					Mobile string `json:"mobile"`
				} `json:"user"`
			} `json:"biz_data"`
		} `json:"data"`
	}
	if err := json.Unmarshal(raw, &payload); err != nil {
		return "", "", false, err
	}
	if payload.Code == 40003 || payload.Data.BizCode == 40003 || (payload.Code != 0 && payload.Code != 200) {
		return "", "", false, &hardRejectError{msg: fmt.Sprintf("upstream auth code=%d msg=%s", payload.Code, payload.Msg)}
	}
	if payload.Data.BizCode != 0 {
		return "", "", false, &hardRejectError{msg: fmt.Sprintf("upstream biz_code=%d msg=%s", payload.Data.BizCode, payload.Data.BizMsg)}
	}
	return payload.Data.BizData.User.Email, payload.Data.BizData.User.Mobile, true, nil
}

var hopByHopHeaders = map[string]bool{
	"connection": true, "keep-alive": true, "proxy-authenticate": true,
	"proxy-authorization": true, "te": true, "trailer": true,
	"transfer-encoding": true, "upgrade": true,
	"content-encoding": true, "content-length": true,
	"content-security-policy": true, "content-security-policy-report-only": true,
	"x-frame-options": true, "strict-transport-security": true,
	"set-cookie": true,
}

func wafReason(status int, headers http.Header, body []byte) string {
	if !isWafBlock(status, headers, body) {
		return ""
	}
	reason := fmt.Sprintf("HTTP %d", status)
	if srv := headers.Get("Server"); srv != "" {
		reason += " · server: " + srv
	}
	if ev := headers.Get("Block-Event-Id"); ev != "" {
		reason += " · block: " + ev
	}
	return reason
}

func (h *Handler) renderFallback(w http.ResponseWriter, r *http.Request, reason string) {
	state := ""
	if h.States != nil {
		state = h.States.issue()
	}
	directBase := ""
	if r != nil {
		directBase = strings.TrimSpace(r.Header.Get("X-Ds2api-Direct-Base"))
	}
	renderFallbackHTML(w, reason, state, bookmarkletScript, directBase)
}

// proxy forwards a request upstream. If the active outbound egress hits a WAF
// block (or network error), it switches to the next configured egress and
// retries before falling back to the same-origin recovery page.
func (h *Handler) proxy(w http.ResponseWriter, r *http.Request, target string, injectHTML bool) {
	if r.Method != http.MethodGet && r.Method != http.MethodHead && r.Method != http.MethodPost {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"detail": "method not allowed"})
		return
	}
	parsed, err := url.Parse(target)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]any{"detail": "invalid target"})
		return
	}
	attempts := 1
	if h.Client == nil && h.Egress != nil {
		attempts = len(h.Egress.targets)
		if attempts > 6 {
			attempts = 6
		}
	}
	var lastReason string
	for i := 0; i < attempts; i++ {
		lastReason = h.proxyOnce(w, r, parsed, injectHTML)
		if lastReason == "" {
			return
		}
		if i+1 < attempts && h.Egress.onWafBlock() {
			continue
		}
		break
	}
	// 官方登录页的 /api/v0/* XHR 不能拿 HTML 降级页（会导致前端 JSON 解析失败，
	// 只弹出「网络异常，请检查你的网络状况」）。返回明确 429 JSON 并标记出口受限，
	// 前端与诊断可据此引导用户换出口或走书签回传。
	if strings.HasPrefix(r.URL.Path, "/api/v0") {
		w.Header().Set("X-Ds2api-Egress-Blocked", "1")
		writeJSON(w, http.StatusTooManyRequests, map[string]any{
			"code":            http.StatusTooManyRequests,
			"msg":             "upstream WAF blocked",
			"detail":          "上游出口受限，请配置 DS2API_LOGIN_PROXY 更换出口，或使用书签一键回传",
			"egress_blocked":  true,
			"reason":          lastReason,
		})
		return
	}
	h.renderFallback(w, r, lastReason)
}

// proxyOnce writes a full upstream response, or returns a non-empty reason when
// the egress was blocked/unreachable and no bytes have been written to w yet.
func (h *Handler) proxyOnce(w http.ResponseWriter, r *http.Request, parsed *url.URL, injectHTML bool) string {
	var body io.Reader
	if r.Method == http.MethodPost {
		raw, err := io.ReadAll(io.LimitReader(r.Body, maxProxyBody))
		if err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]any{"detail": "body read failed"})
			return ""
		}
		body = bytes.NewReader(raw)
	}
	upReq, err := http.NewRequestWithContext(r.Context(), r.Method, parsed.String(), body)
	if err != nil {
		writeJSON(w, http.StatusBadGateway, map[string]any{"detail": err.Error()})
		return ""
	}
	for k, values := range r.Header {
		lower := strings.ToLower(k)
		if hopByHopHeaders[lower] || lower == "host" || lower == "origin" || lower == "referer" || lower == "accept-encoding" {
			continue
		}
		for _, v := range values {
			upReq.Header.Add(k, v)
		}
	}
	upReq.Host = parsed.Host
	upReq.Header.Set("Origin", h.upstream())
	upReq.Header.Set("Referer", h.upstream()+"/")
	if upReq.Header.Get("User-Agent") == "" {
		upReq.Header.Set("User-Agent", "Mozilla/5.0 (X11; Linux x86_64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/131.0.0.0 Safari/537.36")
	}
	if upReq.Header.Get("Accept-Language") == "" {
		upReq.Header.Set("Accept-Language", "zh-CN,zh;q=0.9,en;q=0.8")
	}
	if r.Method == http.MethodPost {
		upReq.Header.Set("Content-Type", r.Header.Get("Content-Type"))
	}

	upResp, err := h.client().Do(upReq)
	if err != nil {
		return "upstream unreachable · " + err.Error()
	}
	defer upResp.Body.Close()

	ct := strings.ToLower(upResp.Header.Get("Content-Type"))
	wantHTML := injectHTML && r.Method == http.MethodGet && strings.Contains(ct, "text/html")
	isAPI := strings.HasPrefix(r.URL.Path, "/api/v0")
	var raw []byte
	if wantHTML || isAPI || upResp.StatusCode == http.StatusTooManyRequests || upResp.StatusCode == http.StatusForbidden || upResp.StatusCode == http.StatusServiceUnavailable {
		raw, err = io.ReadAll(io.LimitReader(upResp.Body, maxProxyBody))
		if err != nil {
			return "upstream read failed · " + err.Error()
		}
		if reason := wafReason(upResp.StatusCode, upResp.Header, raw); reason != "" {
			return reason
		}
		// 上游偶尔以 HTTP 200 返回 WAF 拦截 HTML；API 请求收到非 JSON 一律视为阻断，
		// 触发出口切换，避免前端解析 HTML 失败后只显示「网络异常」。
		if isAPI && !strings.Contains(ct, "text/event-stream") && !json.Valid(raw) {
			return "upstream non-JSON response (HTTP " + fmt.Sprint(upResp.StatusCode) + ")"
		}
	}
	h.Egress.onSuccess()

	for k, values := range upResp.Header {
		lower := strings.ToLower(k)
		if hopByHopHeaders[lower] || lower == "cache-control" {
			continue
		}
		for _, v := range values {
			if lower == "location" && strings.HasPrefix(v, h.upstream()) {
				v = strings.TrimPrefix(v, h.upstream())
			}
			w.Header().Add(k, v)
		}
	}
	w.Header().Set("Cache-Control", "no-store")
	for _, cookie := range upResp.Header.Values("Set-Cookie") {
		clean := dropCookieAttributes(cookie)
		if clean != "" {
			w.Header().Add("Set-Cookie", clean)
		}
	}

	if wantHTML {
		patched := rewriteHTML(string(raw), h.upstream(), h.staticOrigin())
		buf := []byte(patched)
		w.Header().Set("Content-Type", upResp.Header.Get("Content-Type"))
		w.Header().Set("Content-Length", fmt.Sprintf("%d", len(buf)))
		w.WriteHeader(upResp.StatusCode)
		if r.Method != http.MethodHead {
			_, _ = w.Write(buf)
		}
		return ""
	}

	w.WriteHeader(upResp.StatusCode)
	if r.Method != http.MethodHead {
		if raw != nil {
			_, _ = w.Write(raw)
		} else {
			_, _ = io.Copy(w, io.LimitReader(upResp.Body, maxProxyBody))
		}
	}
	return ""
}

// rewriteHTML redirects upstream absolute asset references to this origin and
// injects the token capture helper so the login page stays same-origin.
func rewriteHTML(html, upstream, staticOrigin string) string {
	html = strings.ReplaceAll(html, staticOrigin+"/", "/cd/")
	html = strings.ReplaceAll(html, staticOrigin+`"`, "/cd/\"")
	html = strings.ReplaceAll(html, upstream, "")
	if strings.Contains(html, "data-ds2api-login-capture") {
		return html
	}
	tag := "<script data-ds2api-login-capture>\n" + captureScript + "\n</script>"
	if idx := strings.Index(strings.ToLower(html), "<body"); idx >= 0 {
		gt := strings.Index(html[idx:], ">")
		if gt >= 0 {
			pos := idx + gt + 1
			return html[:pos] + tag + html[pos:]
		}
	}
	if idx := strings.Index(strings.ToLower(html), "</head>"); idx >= 0 {
		return html[:idx] + tag + html[idx:]
	}
	return tag + html
}

// dropCookieAttributes makes upstream Set-Cookie usable on the loopback/proxy origin.
func dropCookieAttributes(cookie string) string {
	parts := strings.Split(cookie, ";")
	if len(parts) == 0 || strings.TrimSpace(parts[0]) == "" {
		return ""
	}
	first := strings.TrimSpace(parts[0])
	return first + "; Path=/; SameSite=Lax"
}

// sameOrigin allows requests from this host's origin or local loopback origins
// (the plugin panel may live on another loopback port), rejecting foreign sites.
func sameOrigin(r *http.Request) bool {
	origin := strings.TrimSpace(r.Header.Get("Origin"))
	if origin == "" {
		return true
	}
	u, err := url.Parse(origin)
	if err != nil || u.Host == "" {
		return false
	}
	host := strings.TrimSpace(r.Host)
	if strings.EqualFold(u.Host, host) {
		return true
	}
	hostname := u.Hostname()
	if hostname == "127.0.0.1" || hostname == "localhost" || hostname == "::1" || hostname == "[::1]" {
		return true
	}
	return false
}

func writeJSON(w http.ResponseWriter, status int, payload any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(payload)
}
