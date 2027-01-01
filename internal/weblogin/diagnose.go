// SPDX-License-Identifier: MITNC-1.0
// Copyright (c) 2026 dailylights — original ds2api-next contribution (MIT + NO CLAUDE).

package weblogin

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"ds2api/internal/config"
)

type cachedResult struct {
	at      time.Time
	payload map[string]any
}

// handleDiagnose probes the active outbound egress against chat.deepseek.com
// and reports whether a WAF block is present. A blocked exit triggers an
// automatic switch to the next configured egress.
func (h *Handler) handleDiagnose(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"detail": "GET required"})
		return
	}
	if !sameOrigin(r) {
		writeJSON(w, http.StatusForbidden, map[string]any{"detail": "cross-origin diagnose rejected"})
		return
	}
	h.diagMu.Lock()
	cached := h.diagCache
	h.diagMu.Unlock()
	if cached.payload != nil && time.Since(cached.at) < 60*time.Second {
		writeJSON(w, http.StatusOK, cached.payload)
		return
	}
	payload := h.probeEgress(r.Context())
	h.diagMu.Lock()
	h.diagCache = cachedResult{at: time.Now(), payload: payload}
	h.diagMu.Unlock()
	writeJSON(w, http.StatusOK, payload)
}

func (h *Handler) probeEgress(ctx context.Context) map[string]any {
	status, apiStatus, reason := 0, 0, ""
	for attempt := 0; attempt < 2; attempt++ {
		// 登录页 HTML 主文档与登录 API 可能被区别限流：两者都要探测，
		// 否则会出现「页面能打开、一点登录就网络异常」的假可用状态。
		status, reason = h.probeHTML(ctx)
		if reason == "" {
			apiStatus, reason = h.probeAPI(ctx)
		}
		if reason == "" {
			h.Egress.onSuccess()
			break
		}
		if !h.Egress.onWafBlock() {
			break
		}
	}
	info := h.Egress.status()
	info["ok"] = reason == ""
	info["upstream_status"] = status
	info["api_status"] = apiStatus
	info["reason"] = reason
	info["checked_at"] = time.Now().UTC().Format(time.RFC3339)
	return info
}

func (h *Handler) probeHTML(ctx context.Context) (int, string) {
	reqCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, h.upstream()+"/login", nil)
	if err != nil {
		return 0, err.Error()
	}
	req.Header.Set("User-Agent", "Mozilla/5.0 (X11; Linux x86_64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/131.0.0.0 Safari/537.36")
	req.Header.Set("Accept", "text/html,application/xhtml+xml")
	resp, err := h.client().Do(req)
	if err != nil {
		return 0, "upstream unreachable: " + err.Error()
	}
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 128<<10))
	resp.Body.Close()
	if reason := wafReason(resp.StatusCode, resp.Header, raw); reason != "" {
		return resp.StatusCode, reason
	}
	if resp.StatusCode >= 400 {
		return resp.StatusCode, "unexpected upstream status"
	}
	return resp.StatusCode, ""
}

func (h *Handler) probeAPI(ctx context.Context) (int, string) {
	reqCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, h.upstream()+"/api/v0/users/me", nil)
	if err != nil {
		return 0, err.Error()
	}
	req.Header.Set("Authorization", "Bearer invalid-diagnostic-token-00000000000000")
	req.Header.Set("Accept", "application/json")
	resp, err := h.client().Do(req)
	if err != nil {
		return 0, "api unreachable: " + err.Error()
	}
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 128<<10))
	resp.Body.Close()
	if reason := wafReason(resp.StatusCode, resp.Header, raw); reason != "" {
		return resp.StatusCode, reason
	}
	if resp.StatusCode >= 400 && !json.Valid(raw) {
		return resp.StatusCode, fmt.Sprintf("API WAF block (HTTP %d)", resp.StatusCode)
	}
	if !json.Valid(raw) {
		return resp.StatusCode, "API returned non-JSON response"
	}
	// 40003 / 401 是未登录时的正常鉴权拒绝，恰好说明 API 出口通畅。
	if resp.StatusCode >= 400 && resp.StatusCode != http.StatusUnauthorized {
		var payload struct {
			Code int `json:"code"`
			Data struct {
				BizCode int `json:"biz_code"`
			} `json:"data"`
		}
		_ = json.Unmarshal(raw, &payload)
		if payload.Code != 40003 && payload.Data.BizCode != 40003 {
			return resp.StatusCode, fmt.Sprintf("unexpected API status (HTTP %d)", resp.StatusCode)
		}
	}
	return resp.StatusCode, ""
}

// handleTokensCheck validates stored enabled accounts against upstream and
// reports which ones have expired credentials. Throttled to once a minute and
// capped at 10 accounts to avoid tripping upstream rate limits.
func (h *Handler) handleTokensCheck(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"detail": "GET required"})
		return
	}
	if !sameOrigin(r) {
		writeJSON(w, http.StatusForbidden, map[string]any{"detail": "cross-origin token check rejected"})
		return
	}
	h.tokMu.Lock()
	cached := h.tokCache
	h.tokMu.Unlock()
	if cached.payload != nil && time.Since(cached.at) < 120*time.Second {
		writeJSON(w, http.StatusOK, cached.payload)
		return
	}
	accounts := h.Store.Snapshot().Accounts
	checked, skipped := 0, 0
	expired := make([]map[string]string, 0)
	verifier := h.Verifier
	if verifier == nil {
		verifier = h.verifyWithUpstream
	}
	for _, acc := range accounts {
		if acc.Disabled || strings.TrimSpace(acc.Token) == "" {
			continue
		}
		if checked >= 10 {
			skipped++
			continue
		}
		checked++
		_, _, ok, err := verifier(r.Context(), acc.Token, acc.Cookies, h.upstream())
		if ok {
			continue
		}
		if err != nil && isHardReject(err) {
			expired = append(expired, map[string]string{
				"identifier": acc.Identifier(),
				"reason":     err.Error(),
			})
		} else {
			skipped++
		}
	}
	payload := map[string]any{
		"ok":         true,
		"checked":    checked,
		"skipped":    skipped,
		"expired":    expired,
		"expired_count": len(expired),
		"checked_at": time.Now().UTC().Format(time.RFC3339),
	}
	h.tokMu.Lock()
	h.tokCache = cachedResult{at: time.Now(), payload: payload}
	h.tokMu.Unlock()
	config.Logger.Info("[weblogin] token health check", "checked", checked, "expired", len(expired), "skipped", skipped)
	writeJSON(w, http.StatusOK, payload)
}
