// SPDX-License-Identifier: MITNC-1.0
// Copyright (c) 2026 dailylights — original ds2api-next contribution (MIT + NO CLAUDE).
// Upstream-derived project code in this repository remains AGPL-3.0 (see LICENSE).

package client

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"ds2api/internal/auth"
	"ds2api/internal/config"
)

func TestBuildCookieHeader(t *testing.T) {
	got := buildCookieHeader("a=1; b=2", map[string]string{"b": "9", "c": "3"})
	if got != "a=1; b=9; c=3" {
		t.Fatalf("unexpected merged cookie header: %q", got)
	}
	if got := buildCookieHeader("", nil); got != "" {
		t.Fatalf("expected empty header, got %q", got)
	}
}

func TestApplyAndCaptureAccountCookies(t *testing.T) {
	var received atomic.Value
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		received.Store(r.Header.Get("Cookie"))
		w.Header().Add("Set-Cookie", "dynamic=42")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"code":0}`))
	}))
	defer srv.Close()

	c := NewClient(nil, nil)
	a := &auth.RequestAuth{
		UseConfigToken: true,
		AccountID:      "acc-test",
		Account:        config.Account{Cookies: "static=1"},
	}
	ctx := auth.WithAuth(context.Background(), a)

	if _, _, err := c.postJSONWithStatus(ctx, srv.Client(), srv.Client(), srv.URL, nil, map[string]any{}); err != nil {
		t.Fatalf("first request failed: %v", err)
	}
	if got := received.Load().(string); got != "static=1" {
		t.Fatalf("expected static cookie on first request, got %q", got)
	}

	if _, _, err := c.postJSONWithStatus(ctx, srv.Client(), srv.Client(), srv.URL, nil, map[string]any{}); err != nil {
		t.Fatalf("second request failed: %v", err)
	}
	if got := received.Load().(string); got != "dynamic=42; static=1" {
		t.Fatalf("expected merged cookie on second request, got %q", got)
	}

	// 无账号上下文的请求不应携带 Cookie
	received.Store("")
	plainCtx := context.Background()
	if _, _, err := c.postJSONWithStatus(plainCtx, srv.Client(), srv.Client(), srv.URL, nil, map[string]any{}); err != nil {
		t.Fatalf("plain request failed: %v", err)
	}
	if got := received.Load().(string); got != "" {
		t.Fatalf("expected no cookie for unauthenticated context, got %q", got)
	}
}
