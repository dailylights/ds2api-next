// SPDX-License-Identifier: MITNC-1.0
// Copyright (c) 2026 dailylights — original ds2api-next contribution (MIT + NO CLAUDE).

package weblogin

import (
	"context"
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
	status, reason := 0, ""
	for attempt := 0; attempt < 2; attempt++ {
		reqCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
		req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, h.upstream()+"/login", nil)
		if err != nil {
			cancel()
			reason = err.Error()
			break
		}
		req.Header.Set("User-Agent", "Mozilla/5.0 (X11; Linux x86_64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/131.0.0.0 Safari/537.36")
		req.Header.Set("Accept", "text/html,application/xhtml+xml")
		resp, err := h.client().Do(req)
		if err != nil {
			cancel()
			reason = "upstream unreachable: " + err.Error()
			if h.Egress.onWafBlock() {
				continue
			}
			break
		}
		raw, _ := io.ReadAll(io.LimitReader(resp.Body, 128<<10))
		resp.Body.Close()
		cancel()
		status = resp.StatusCode
		reason = wafReason(resp.StatusCode, resp.Header, raw)
		if reason == "" {
			if status < 400 {
				h.Egress.onSuccess()
				reason = "ok"
			} else {
				reason = "unexpected upstream status"
			}
			break
		}
		// Current egress is WAF-blocked: switch and retry once immediately.
		if !h.Egress.onWafBlock() {
			break
		}
	}
	info := h.Egress.status()
	info["ok"] = reason == "ok"
	info["upstream_status"] = status
	info["reason"] = reason
	info["checked_at"] = time.Now().UTC().Format(time.RFC3339)
	return info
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
