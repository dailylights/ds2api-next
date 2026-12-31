// SPDX-License-Identifier: MITNC-1.0
// Copyright (c) 2026 dailylights — original ds2api-next contribution (MIT + NO CLAUDE).
// Upstream-derived project code in this repository remains AGPL-3.0 (see LICENSE).

package client

import (
	"context"
	"net/http"
	"sort"
	"strings"
	"sync"

	"ds2api/internal/auth"
	dsprotocol "ds2api/internal/deepseek/protocol"
)

// accountCookieStore 维护每个托管账号的动态 Cookie（来自上游 Set-Cookie 响应头）。
// 静态 Cookie 来自账号配置（浏览器提取的 cf_clearance / awswaf 等 WAF 放行凭证），
// 动态 Cookie 在进程内合并更新、优先级高于静态值，进程重启后回到静态配置。
type accountCookieStore struct {
	mu      sync.RWMutex
	dynamic map[string]map[string]string // accountID -> cookie name -> value
}

func newAccountCookieStore() *accountCookieStore {
	return &accountCookieStore{dynamic: map[string]map[string]string{}}
}

// buildHeader 合并静态与动态 Cookie，返回可直接放入 Cookie 头的字符串。
func buildCookieHeader(static string, dynamic map[string]string) string {
	order := []string{}
	values := map[string]string{}
	if static = strings.TrimSpace(static); static != "" {
		for _, part := range strings.Split(static, ";") {
			part = strings.TrimSpace(part)
			if part == "" {
				continue
			}
			name := part
			value := ""
			if idx := strings.Index(part, "="); idx >= 0 {
				name = strings.TrimSpace(part[:idx])
				value = strings.TrimSpace(part[idx+1:])
			}
			if name == "" {
				continue
			}
			if _, exists := values[name]; !exists {
				order = append(order, name)
			}
			values[name] = value
		}
	}
	for name, value := range dynamic {
		if _, exists := values[name]; !exists {
			order = append(order, name)
		}
		values[name] = value
	}
	sort.Strings(order)
	parts := make([]string, 0, len(order))
	for _, name := range order {
		if value, ok := values[name]; ok && value != "" {
			parts = append(parts, name+"="+value)
		} else if ok {
			parts = append(parts, name)
		}
	}
	return strings.Join(parts, "; ")
}

// applyAccountIdentity 在上游请求发出前注入账号身份：
// X-Device-Id（按账号派生的设备 UUID）与 Cookie（静态配置 + 动态合并）。
func (c *Client) applyAccountIdentity(ctx context.Context, req *http.Request) {
	a, ok := auth.FromContext(ctx)
	if !ok || a == nil || !a.UseConfigToken || strings.TrimSpace(a.AccountID) == "" {
		return
	}
	req.Header.Set(hifDeviceHeader, dsprotocol.DeriveDeviceUUID(a.AccountID))
	static := ""
	if a.UseConfigToken && a.AccountID != "" {
		static = a.Account.Cookies
	}
	c.cookies.mu.RLock()
	dynamic := c.cookies.dynamic[a.AccountID]
	c.cookies.mu.RUnlock()
	header := buildCookieHeader(static, dynamic)
	if header == "" {
		return
	}
	req.Header.Set("Cookie", header)
}

// captureAccountSetCookies 捕获上游响应的 Set-Cookie，合并进动态 Cookie 存储。
// Max-Age < 0（删除语义）的 cookie 会被移除。
func (c *Client) captureAccountSetCookies(ctx context.Context, resp *http.Response) {
	if resp == nil {
		return
	}
	a, ok := auth.FromContext(ctx)
	if !ok || a == nil || !a.UseConfigToken || strings.TrimSpace(a.AccountID) == "" {
		return
	}
	setCookies := resp.Cookies()
	if len(setCookies) == 0 {
		return
	}
	accountID := a.AccountID
	c.cookies.mu.Lock()
	defer c.cookies.mu.Unlock()
	bucket, exists := c.cookies.dynamic[accountID]
	if !exists {
		bucket = map[string]string{}
		c.cookies.dynamic[accountID] = bucket
	}
	for _, ck := range setCookies {
		if ck == nil || ck.Name == "" {
			continue
		}
		if ck.MaxAge < 0 {
			delete(bucket, ck.Name)
			continue
		}
		bucket[ck.Name] = ck.Value
	}
}

// clearAccountCookies 清空指定账号的动态 Cookie（例如账号被删除/禁用时）。
func (c *Client) clearAccountCookies(accountID string) {
	if strings.TrimSpace(accountID) == "" {
		return
	}
	c.cookies.mu.Lock()
	defer c.cookies.mu.Unlock()
	delete(c.cookies.dynamic, accountID)
}
