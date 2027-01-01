// SPDX-License-Identifier: MITNC-1.0
// Copyright (c) 2026 dailylights — original ds2api-next contribution (MIT + NO CLAUDE).
// Upstream-derived project code in this repository remains AGPL-3.0 (see LICENSE).

package client

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"ds2api/internal/auth"
	"ds2api/internal/config"
	dsprotocol "ds2api/internal/deepseek/protocol"
)

func TestDeriveDeviceUUID(t *testing.T) {
	u1 := dsprotocol.DeriveDeviceUUID("acc1@example.com")
	u2 := dsprotocol.DeriveDeviceUUID("acc2@example.com")
	u1again := dsprotocol.DeriveDeviceUUID("acc1@example.com")

	// 8-4-4-4-12 hex 格式
	parts := strings.Split(u1, "-")
	if len(parts) != 5 || len(parts[0]) != 8 || len(parts[1]) != 4 || len(parts[2]) != 4 || len(parts[3]) != 4 || len(parts[4]) != 12 {
		t.Fatalf("unexpected uuid format: %q", u1)
	}
	if u1 == u2 {
		t.Fatalf("different accounts must derive distinct device ids")
	}
	if u1 != u1again {
		t.Fatalf("derivation must be deterministic")
	}
	if strings.Contains(u1, "deepseek_to_api") {
		t.Fatalf("legacy hardcoded device id leaked")
	}
}

func TestParseHifValue(t *testing.T) {
	body := []byte(`{"code":0,"msg":"","data":{"biz_code":0,"biz_msg":"","biz_data":{"value":"tok-abc"}}}`)
	v, err := parseHifValue(body)
	if err != nil || v != "tok-abc" {
		t.Fatalf("unexpected parse result v=%q err=%v", v, err)
	}
	if _, err = parseHifValue([]byte(`{"code":1,"msg":"bad"}`)); err == nil {
		t.Fatalf("non-zero envelope code should fail")
	}
}

func TestHifEndpointFetchTTLAndBackoff(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		if r.Header.Get("X-Device-Id") == "" {
			t.Errorf("hif query should carry X-Device-Id")
		}
		w.Header().Set("X-Hif-Ttl", "1200")
		_, _ = w.Write([]byte(`{"code":0,"data":{"biz_code":0,"biz_data":{"value":"tok-1"}}}`))
	}))
	defer srv.Close()

	e := &hifEndpoint{kind: hifKind{name: "leim", header: hifHeaderLeim, url: srv.URL}}
	v := e.value(srv.Client(), "dev-1")
	if v != "tok-1" {
		t.Fatalf("expected token, got %q", v)
	}
	// TTL 1200s - 30s 提前刷新余量
	if time.Until(e.cached.expiresAt) < 1100*time.Second {
		t.Fatalf("refresh margin not applied: %v", e.cached.expiresAt)
	}

	// 失败进入退避：第二次失败后第三次调用不应再打上游
	failSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		hits.Add(1)
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer failSrv.Close()
	e2 := &hifEndpoint{kind: hifKind{name: "leim", header: hifHeaderLeim, url: failSrv.URL}}
	_ = e2.value(failSrv.Client(), "dev-1")
	before := hits.Load()
	_ = e2.value(failSrv.Client(), "dev-1")
	if hits.Load() != before {
		t.Fatalf("backoff window should suppress retry")
	}
}

func TestApplyDeviceIdentityAndHifTokens(t *testing.T) {
	c := NewClient(nil, nil)
	a := &auth.RequestAuth{
		UseConfigToken: true,
		AccountID:      "acc@example.com",
		Account:        config.Account{Cookies: "k=v"},
	}
	ctx := auth.WithAuth(context.Background(), a)

	// 预置 leim 令牌（dliq 无令牌 → 只带 leim，与官方 && 行为一致）
	dev := c.hif.device(dsprotocol.DeriveDeviceUUID(a.AccountID))
	dev.leim.cached = hifCached{value: "leim-token", expiresAt: time.Now().Add(time.Minute)}
	// dliq 处于退避期且无旧值 → 跳过该头且不触网
	dev.dliq.cached = hifCached{nextAttemptAt: time.Now().Add(time.Minute)}

	req, _ := http.NewRequestWithContext(ctx, http.MethodPost, "https://chat.deepseek.com/api/v0/chat/completion", nil)
	c.applyAccountIdentity(ctx, req)
	c.applyHifTokens(ctx, req)

	if got := req.Header.Get("X-Device-Id"); got != dsprotocol.DeriveDeviceUUID(a.AccountID) {
		t.Fatalf("device id header missing or wrong: %q", got)
	}
	if got := req.Header.Get("X-Hif-Leim"); got != "leim-token" {
		t.Fatalf("leim header missing: %q", got)
	}
	if got := req.Header.Get("X-Hif-Dliq"); got != "" {
		t.Fatalf("dliq header should be skipped when unavailable, got %q", got)
	}

	// 直连模式（无账号上下文）不应带设备/HIF 头
	plainReq, _ := http.NewRequestWithContext(context.Background(), http.MethodPost, "https://chat.deepseek.com/x", nil)
	c.applyAccountIdentity(context.Background(), plainReq)
	c.applyHifTokens(context.Background(), plainReq)
	if plainReq.Header.Get("X-Device-Id") != "" || plainReq.Header.Get("X-Hif-Leim") != "" {
		t.Fatalf("unauthenticated context must not carry device/hif headers")
	}
}

func TestLoginMuteEarlyCheck(t *testing.T) {
	origURL := loginURL
	defer func() { loginURL = origURL }()
	c := NewClient(nil, nil)
	muteUntil := time.Now().Add(72 * time.Hour).Unix()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"code":0,"data":{"biz_code":0,"biz_data":{"user":{"token":"tok","chat":{"is_muted":1,"mute_until":` +
			strconv.FormatInt(muteUntil, 10) + `}}}}}`))
	}))
	defer srv.Close()
	loginURL = srv.URL
	defer func() { loginURL = origURL }()
	c.testClientsOverride = &requestClients{regular: srv.Client(), fallback: srv.Client()}
	_, err := c.Login(context.Background(), config.Account{Email: "a@b.com", Password: "p"})
	var muteErr *dsprotocol.MutedError
	if !errors.As(err, &muteErr) {
		t.Fatalf("expected MutedError, got %v", err)
	}
	if muteErr.Until.Unix() != muteUntil {
		t.Fatalf("unexpected mute until: %v", muteErr.Until)
	}
}

func TestLoginRiskDeviceGuidance(t *testing.T) {
	origURL := loginURL
	defer func() { loginURL = origURL }()
	c := NewClient(nil, nil)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"code":0,"msg":"","data":{"biz_code":40012,"biz_msg":"RISK_DEVICE_DETECTED"}}`))
	}))
	defer srv.Close()
	loginURL = srv.URL
	c.testClientsOverride = &requestClients{regular: srv.Client(), fallback: srv.Client()}
	_, err := c.Login(context.Background(), config.Account{Email: "a@b.com", Password: "p"})
	if err == nil || !strings.Contains(err.Error(), "/login") || !strings.Contains(err.Error(), "do not change your password") {
		t.Fatalf("expected actionable browser-login guidance, got %v", err)
	}
}
