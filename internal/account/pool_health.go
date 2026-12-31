// SPDX-License-Identifier: MITNC-1.0
// Copyright (c) 2026 dailylights — original ds2api-next contribution (MIT + NO CLAUDE).
// Upstream-derived project code in this repository remains AGPL-3.0 (see LICENSE).

package account

import (
	"os"
	"strconv"
	"time"

	"ds2api/internal/config"
)

// accountHealth 记录账号的失败退避状态（借鉴账号池 idle/busy/error 三态模型）。
// 连续失败的账号进入指数退避冷却期，冷却期内不参与调度；
// 冷却到期后自动恢复尝试，成功后计数归零。
type accountHealth struct {
	errorCount    int
	lastError     string
	lastFailedAt  time.Time
	cooldownUntil time.Time
}

func cooldownBaseDuration() time.Duration {
	if v := os.Getenv("DS2API_ACCOUNT_COOLDOWN_BASE_SECONDS"); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n > 0 {
			return time.Duration(n) * time.Second
		}
	}
	return 30 * time.Second
}

func cooldownMaxDuration() time.Duration {
	if v := os.Getenv("DS2API_ACCOUNT_COOLDOWN_MAX_SECONDS"); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n > 0 {
			return time.Duration(n) * time.Second
		}
	}
	return 30 * time.Minute
}

// MarkFailure 记录一次上游失败：errorCount 递增并进入指数退避冷却
// （30s、60s、120s、240s、480s，封顶 max）。冷却到期自动恢复尝试。
func (p *Pool) MarkFailure(accountID string, reason string) {
	if accountID == "" {
		return
	}
	now := time.Now()
	base := cooldownBaseDuration()
	maxD := cooldownMaxDuration()

	p.mu.Lock()
	h, ok := p.health[accountID]
	if !ok {
		h = &accountHealth{}
		p.health[accountID] = h
	}
	h.errorCount++
	h.lastError = reason
	h.lastFailedAt = now
	shift := h.errorCount - 1
	if shift > 4 {
		shift = 4
	}
	delay := base << uint(shift)
	if delay > maxD || delay <= 0 {
		delay = maxD
	}
	h.cooldownUntil = now.Add(delay)
	remaining := delay
	p.mu.Unlock()

	config.Logger.Warn("[account_health] failure recorded",
		"account", accountID,
		"error_count", h.errorCount,
		"cooldown_seconds", int(remaining.Seconds()),
		"reason", reason,
	)

	// 冷却到期时唤醒等待中的请求，让账号自动恢复参与调度
	time.AfterFunc(remaining, func() {
		p.mu.Lock()
		defer p.mu.Unlock()
		p.notifyWaiterLocked()
	})
}

// MarkFailureUntil 记录一次失败并指定绝对冷却截止时间（如禁言 mute_until），
// 封顶 7 天。到期自动恢复参与调度。
func (p *Pool) MarkFailureUntil(accountID string, reason string, until time.Time) {
	if accountID == "" {
		return
	}
	now := time.Now()
	maxUntil := now.Add(7 * 24 * time.Hour)
	if until.After(maxUntil) {
		until = maxUntil
	}
	if until.Before(now) {
		return
	}

	p.mu.Lock()
	h, ok := p.health[accountID]
	if !ok {
		h = &accountHealth{}
		p.health[accountID] = h
	}
	h.errorCount++
	h.lastError = reason
	h.lastFailedAt = now
	h.cooldownUntil = until
	remaining := until.Sub(now)
	p.mu.Unlock()

	config.Logger.Warn("[account_health] failure with absolute cooldown",
		"account", accountID,
		"error_count", h.errorCount,
		"cooldown_until", until.Format(time.RFC3339),
		"reason", reason,
	)

	time.AfterFunc(remaining, func() {
		p.mu.Lock()
		defer p.mu.Unlock()
		p.notifyWaiterLocked()
	})
}

// MarkSuccess 记录一次成功：失败计数归零、冷却解除。
func (p *Pool) MarkSuccess(accountID string) {
	if accountID == "" {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if h, ok := p.health[accountID]; ok && h.errorCount > 0 {
		config.Logger.Info("[account_health] recovered", "account", accountID, "previous_error_count", h.errorCount)
	}
	delete(p.health, accountID)
}

// inCooldownLocked 返回账号是否处于退避冷却期（调用方需持有 p.mu）。
func (p *Pool) inCooldownLocked(accountID string) bool {
	h, ok := p.health[accountID]
	if !ok {
		return false
	}
	return time.Now().Before(h.cooldownUntil)
}

// HealthSnapshot 返回各账号的健康状态（用于管理接口展示）。
func (p *Pool) HealthSnapshot() map[string]map[string]any {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.healthSnapshotLocked()
}

// healthSnapshotLocked 返回健康状态快照（调用方需持有 p.mu）。
func (p *Pool) healthSnapshotLocked() map[string]map[string]any {
	out := make(map[string]map[string]any, len(p.health))
	now := time.Now()
	for id, h := range p.health {
		cooling := now.Before(h.cooldownUntil)
		entry := map[string]any{
			"error_count":    h.errorCount,
			"last_error":     h.lastError,
			"last_failed_at": h.lastFailedAt.Unix(),
			"cooling":        cooling,
		}
		if cooling {
			entry["cooldown_remaining_seconds"] = int(h.cooldownUntil.Sub(now).Seconds())
		}
		out[id] = entry
	}
	return out
}

// usageSnapshotLocked 返回各账号的调度次数统计（调用方需持有 p.mu）。
func (p *Pool) usageSnapshotLocked() map[string]int64 {
	out := make(map[string]int64, len(p.usage))
	for id, count := range p.usage {
		out[id] = count
	}
	return out
}
