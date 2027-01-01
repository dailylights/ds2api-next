// SPDX-License-Identifier: MITNC-1.0
// Copyright (c) 2026 dailylights — original ds2api-next contribution (MIT + NO CLAUDE).

package weblogin

import (
	"net"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"ds2api/internal/config"
)

// egress manages an ordered list of outbound proxies (plus direct connection)
// for the login reverse-proxy. When DeepSeek WAF blocks one exit IP, the next
// non-blocked exit is selected automatically on the next request.
type egress struct {
	mu       sync.Mutex
	targets  []*url.URL // nil entry means direct connection
	clients  []*http.Client
	current  int
	blocked  map[int]time.Time
	cooldown time.Duration
}

func newEgress(raw string) *egress {
	cooldown := 5 * time.Minute
	if v := strings.TrimSpace(os.Getenv("DS2API_LOGIN_PROXY_COOLDOWN")); v != "" {
		if secs, err := strconv.Atoi(v); err == nil && secs >= 10 && secs <= 3600 {
			cooldown = time.Duration(secs) * time.Second
		}
	}
	e := &egress{
		blocked:  make(map[int]time.Time),
		cooldown: cooldown,
	}
	for _, part := range strings.FieldsFunc(raw, func(r rune) bool { return r == ',' || r == ';' || r == '\n' }) {
		s := strings.TrimSpace(part)
		if s == "" {
			continue
		}
		u, err := url.Parse(s)
		if err != nil || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https" && u.Scheme != "socks5" && u.Scheme != "socks5h") {
			config.Logger.Warn("[weblogin] invalid DS2API_LOGIN_PROXY entry, ignored", "entry", s)
			continue
		}
		e.targets = append(e.targets, u)
		e.clients = append(e.clients, proxyClient(u))
	}
	// Direct connection is always the fallback target.
	e.targets = append(e.targets, nil)
	e.clients = append(e.clients, directClient())
	if len(e.targets) > 1 {
		config.Logger.Info("[weblogin] outbound egress list enabled", "egress_count", len(e.targets)-1, "cooldown", cooldown.String())
	}
	return e
}

func directClient() *http.Client {
	return &http.Client{Timeout: 25 * time.Second}
}

func proxyClient(u *url.URL) *http.Client {
	return &http.Client{
		Timeout: 25 * time.Second,
		Transport: &http.Transport{
			Proxy: http.ProxyURL(u),
			DialContext: (&net.Dialer{
				Timeout:   10 * time.Second,
				KeepAlive: 30 * time.Second,
			}).DialContext,
		},
	}
}

func (e *egress) client() *http.Client {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.clients[e.current]
}

// onWafBlock marks the current exit as blocked and switches to the next healthy
// one. It returns false only when all exits are in cooldown.
func (e *egress) onWafBlock() bool {
	if e == nil {
		return false
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	now := time.Now()
	e.blocked[e.current] = now
	start := e.current
	for i := 1; i < len(e.targets); i++ {
		idx := (start + i) % len(e.targets)
		if until, ok := e.blocked[idx]; ok && now.Sub(until) < e.cooldown {
			continue
		}
		e.current = idx
		config.Logger.Info("[weblogin] WAF block detected, switched outbound egress", "egress_index", idx, "egress_total", len(e.targets))
		return true
	}
	// All exits are cooling down; advance once so the next request still probes
	// a different exit rather than hammering the same blocked IP.
	e.current = (start + 1) % len(e.targets)
	return false
}

func (e *egress) onSuccess() {
	if e == nil {
		return
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	delete(e.blocked, e.current)
}

func (e *egress) status() map[string]any {
	if e == nil {
		return map[string]any{"active_index": 0, "egress_count": 1, "proxy_count": 0, "active_proxy": "direct"}
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	now := time.Now()
	blockedCount := 0
	for idx, at := range e.blocked {
		if now.Sub(at) < e.cooldown {
			blockedCount++
		} else {
			delete(e.blocked, idx)
		}
	}
	active := "direct"
	if u := e.targets[e.current]; u != nil {
		active = u.Host
	}
	return map[string]any{
		"active_index":  e.current,
		"egress_count":  len(e.targets),
		"proxy_count":   len(e.targets) - 1,
		"active_proxy":  active,
		"blocked_count": blockedCount,
		"cooldown_sec":  int(e.cooldown.Seconds()),
	}
}
