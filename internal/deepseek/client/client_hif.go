// SPDX-License-Identifier: MITNC-1.0
// Copyright (c) 2026 dailylights — original ds2api-next contribution (MIT + NO CLAUDE).
// Upstream-derived project code in this repository remains AGPL-3.0 (see LICENSE).

package client

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"ds2api/internal/auth"
	"ds2api/internal/config"
	dsprotocol "ds2api/internal/deepseek/protocol"
)

// HIF 风控令牌 —— 对齐真实客户端的 x-hif-leim + x-hif-dliq（借鉴 ds-free-api 的取证结论）。
//
// 真实 Web 客户端启动后轮询 https://hif-leim.deepseek.com/query 与
// hif-dliq.deepseek.com/query（无鉴权 GET，带 X-Device-Id），把响应
// data.biz_data.value 缓存（有效期取响应头 x-hif-ttl，默认 600s），
// 并在 completion（SSE）请求上以 x-hif-leim / x-hif-dliq 头回传。
// 缺失这两个头，上游无需任何行为统计即可判定请求非官方客户端。
//
// 令牌与「设备 + 出口 IP」绑定，因此按设备（即按账号派生的 device id）
// 分别缓存：多账号共用同一个令牌会把它们关联成同一台设备。
// 取令牌失败不阻断业务请求：本次请求不带该头，按指数退避稍后重试。

const (
	hifDefaultTTLSecs    = 600
	hifFetchTimeout      = 3 * time.Second
	hifRefreshMargin     = 30 * time.Second
	hifInitialBackoff    = 30 * time.Second
	hifMaxBackoff        = 10 * time.Minute
	hifHeaderLeim        = "X-Hif-Leim"
	hifHeaderDliq        = "X-Hif-Dliq"
	hifDeviceHeader      = "X-Device-Id"
	hifTTLResponseHeader = "X-Hif-Ttl"
)

// HifEnabled 是否启用 HIF 风控令牌（默认开启，DS2API_HIF_ENABLED=false 关闭）。
func HifEnabled() bool {
	return os.Getenv("DS2API_HIF_ENABLED") != "false"
}

type hifKind struct {
	name   string
	header string
	url    string
}

var (
	hifLeim = hifKind{name: "leim", header: hifHeaderLeim, url: dsprotocol.DeepSeekHifLeimURL}
	hifDliq = hifKind{name: "dliq", header: hifHeaderDliq, url: dsprotocol.DeepSeekHifDliqURL}
	hifAll  = []hifKind{hifLeim, hifDliq}
)

type hifCached struct {
	value     string
	expiresAt time.Time
	// nextAttemptAt 退避期内不再发起新请求（沿用旧值，与真实客户端轮询失败行为一致）
	nextAttemptAt time.Time
	failures      int
}

// hifEndpoint 单个端点（leim / dliq）的取值与缓存。
type hifEndpoint struct {
	kind   hifKind
	mu     sync.Mutex
	cached hifCached
}

func hifFailureBackoff(failures int) time.Duration {
	shift := failures - 1
	if shift < 0 {
		shift = 0
	}
	if shift > 10 {
		shift = 10
	}
	d := hifInitialBackoff << uint(shift)
	if d > hifMaxBackoff || d <= 0 {
		return hifMaxBackoff
	}
	return d
}

// value 返回当前可用令牌；取不到时返回空串（调用方跳过该头）。
func (e *hifEndpoint) value(doer interface {
	Do(req *http.Request) (*http.Response, error)
}, deviceID string) string {
	e.mu.Lock()
	defer e.mu.Unlock()
	now := time.Now()
	if e.cached.value != "" && now.Before(e.cached.expiresAt) {
		return e.cached.value
	}
	if now.Before(e.cached.nextAttemptAt) {
		return e.cached.value // 退避期内沿用旧值
	}
	value, ttl, err := e.fetch(doer, deviceID)
	if err != nil {
		e.cached.failures++
		e.cached.nextAttemptAt = now.Add(hifFailureBackoff(e.cached.failures))
		config.Logger.Warn("[hif] token fetch failed",
			"endpoint", e.kind.name,
			"failures", e.cached.failures,
			"backoff_seconds", int(hifFailureBackoff(e.cached.failures).Seconds()),
			"error", err,
		)
		return e.cached.value
	}
	e.cached.value = value
	e.cached.expiresAt = now.Add(ttl)
	e.cached.nextAttemptAt = time.Time{}
	e.cached.failures = 0
	return e.cached.value
}

// fetch 请求端点并解析信封与 TTL；ttl 已扣除提前刷新余量（至少保留 1s）。
func (e *hifEndpoint) fetch(doer interface {
	Do(req *http.Request) (*http.Response, error)
}, deviceID string) (string, time.Duration, error) {
	ctx, cancel := context.WithTimeout(context.Background(), hifFetchTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, e.kind.url, nil)
	if err != nil {
		return "", 0, err
	}
	req.Header.Set(hifDeviceHeader, deviceID)
	resp, err := doer.Do(req)
	if err != nil {
		return "", 0, err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return "", 0, fmt.Errorf("hif endpoint status %s", strconv.Itoa(resp.StatusCode))
	}
	ttl := time.Duration(hifDefaultTTLSecs) * time.Second
	if v := strings.TrimSpace(resp.Header.Get(hifTTLResponseHeader)); v != "" {
		if n, perr := strconv.Atoi(v); perr == nil && n > 0 {
			ttl = time.Duration(n) * time.Second
		}
	}
	payload, perr := readResponseBody(resp)
	if perr != nil {
		return "", 0, perr
	}
	value, verr := parseHifValue(payload)
	if verr != nil {
		return "", 0, verr
	}
	ttl -= hifRefreshMargin
	if ttl < time.Second {
		ttl = time.Second
	}
	return value, ttl, nil
}

// hifDevice 一个设备身份下的两个令牌。
type hifDevice struct {
	leim hifEndpoint
	dliq hifEndpoint
}

// values 依次取两个令牌；取不到的跳过（与官方客户端 && 短路行为一致）。
func (d *hifDevice) values(doer interface {
	Do(req *http.Request) (*http.Response, error)
}, deviceID string) map[string]string {
	out := map[string]string{}
	if v := d.leim.value(doer, deviceID); v != "" {
		out[hifHeaderLeim] = v
	}
	if v := d.dliq.value(doer, deviceID); v != "" {
		out[hifHeaderDliq] = v
	}
	return out
}

// hifRegistry 按设备身份分发令牌缓存。
type hifRegistry struct {
	mu      sync.Mutex
	devices map[string]*hifDevice
}

func newHifRegistry() *hifRegistry {
	return &hifRegistry{devices: map[string]*hifDevice{}}
}

func (r *hifRegistry) device(deviceID string) *hifDevice {
	r.mu.Lock()
	defer r.mu.Unlock()
	d, ok := r.devices[deviceID]
	if !ok {
		d = &hifDevice{
			leim: hifEndpoint{kind: hifLeim},
			dliq: hifEndpoint{kind: hifDliq},
		}
		r.devices[deviceID] = d
	}
	return d
}

// deviceIDForAccount 返回账号对应的设备 UUID（无账号上下文返回空）。
func deviceIDForAccount(a *auth.RequestAuth) string {
	if a == nil || !a.UseConfigToken || strings.TrimSpace(a.AccountID) == "" {
		return ""
	}
	return dsprotocol.DeriveDeviceUUID(a.AccountID)
}

// applyDeviceIdentity 在上游请求上注入账号设备身份（X-Device-Id）。
func (c *Client) applyDeviceIdentity(ctx context.Context, req *http.Request) {
	a, _ := auth.FromContext(ctx)
	deviceID := deviceIDForAccount(a)
	if deviceID == "" {
		return
	}
	req.Header.Set(hifDeviceHeader, deviceID)
}

// applyHifTokens 在 completion（SSE）请求上附加风控令牌头。
// 取不到令牌时跳过对应头，不阻断业务请求。
func (c *Client) applyHifTokens(ctx context.Context, req *http.Request) {
	if !c.hifEnabled {
		return
	}
	a, _ := auth.FromContext(ctx)
	deviceID := deviceIDForAccount(a)
	if deviceID == "" {
		return
	}
	values := c.hif.device(deviceID).values(c.regular, deviceID)
	for header, value := range values {
		req.Header.Set(header, value)
	}
}

// parseHifValue 解析 {"code":0,"data":{"biz_code":0,"biz_data":{"value":"..."}}} 信封。
func parseHifValue(payload []byte) (string, error) {
	out := map[string]any{}
	if len(payload) == 0 {
		return "", fmt.Errorf("empty hif response")
	}
	if err := json.Unmarshal(payload, &out); err != nil {
		return "", err
	}
	code := intFromAny(out["code"])
	if code != 0 {
		msg, _ := out["msg"].(string)
		return "", fmt.Errorf("hif envelope code %d: %s", code, msg)
	}
	data, _ := out["data"].(map[string]any)
	if data == nil {
		return "", fmt.Errorf("hif missing data")
	}
	if intFromAny(data["biz_code"]) != 0 {
		msg, _ := data["biz_msg"].(string)
		return "", fmt.Errorf("hif biz_code %d: %s", intFromAny(data["biz_code"]), msg)
	}
	bizData, _ := data["biz_data"].(map[string]any)
	if bizData == nil {
		return "", fmt.Errorf("hif missing biz_data")
	}
	value, _ := bizData["value"].(string)
	if strings.TrimSpace(value) == "" {
		return "", fmt.Errorf("empty hif value")
	}
	return value, nil
}

func intFromAny(v any) int {
	switch x := v.(type) {
	case float64:
		return int(x)
	case int:
		return x
	case int64:
		return int(x)
	case string:
		n, _ := strconv.Atoi(strings.TrimSpace(x))
		return n
	default:
		return 0
	}
}
