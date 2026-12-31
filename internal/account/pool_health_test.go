// SPDX-License-Identifier: MITNC-1.0
// Copyright (c) 2026 dailylights — original ds2api-next contribution (MIT + NO CLAUDE).
// Upstream-derived project code in this repository remains AGPL-3.0 (see LICENSE).

package account

import (
	"testing"
	"time"

	"ds2api/internal/config"
)

// 覆盖账号池健康退避：连续失败进入冷却、冷却期跳过、成功后恢复调度。
func TestPoolCooldownSkipsAndRecovers(t *testing.T) {
	t.Setenv("DS2API_ACCOUNT_COOLDOWN_BASE_SECONDS", "1")
	t.Setenv("DS2API_ACCOUNT_COOLDOWN_MAX_SECONDS", "2")
	t.Setenv("DS2API_ACCOUNT_MAX_INFLIGHT", "2")
	t.Setenv("DS2API_ACCOUNT_MAX_QUEUE", "")
	t.Setenv("DS2API_CONFIG_JSON", `{
		"keys":["k1"],
		"accounts":[
			{"email":"acc1@example.com","token":"token1"},
			{"email":"acc2@example.com","token":"token2"}
		]
	}`)
	pool := NewPool(config.LoadStore())

	pool.MarkFailure("acc1@example.com", "boom")
	pool.MarkFailure("acc1@example.com", "boom again")

	// acc1 冷却期内不应被调度到
	for i := 0; i < 4; i++ {
		acc, ok := pool.Acquire("", nil)
		if !ok {
			t.Fatalf("expected acquire success at step %d", i+1)
		}
		if acc.Identifier() == "acc1@example.com" {
			t.Fatalf("cooling-down account should be skipped by scheduling")
		}
		pool.MarkSuccess(acc.Identifier())
		pool.Release(acc.Identifier())
	}

	// 成功后恢复：健康记录清空
	if hs := pool.HealthSnapshot()["acc2@example.com"]; hs != nil {
		t.Fatalf("expected MarkSuccess to clear health record, got %v", hs)
	}
	pool.MarkSuccess("acc1@example.com")
	if hs := pool.HealthSnapshot()["acc1@example.com"]; hs != nil {
		t.Fatalf("expected recovered account health to be cleared, got %v", hs)
	}

	// 恢复后可再次调度到 acc1
	seen := map[string]bool{}
	for i := 0; i < 2; i++ {
		acc, ok := pool.Acquire("", nil)
		if !ok {
			t.Fatalf("expected acquire success at step %d", i+1)
		}
		seen[acc.Identifier()] = true
		pool.MarkSuccess(acc.Identifier())
		pool.Release(acc.Identifier())
	}
	if !seen["acc1@example.com"] {
		t.Fatalf("expected recovered account to be schedulable again, got %v", seen)
	}
}

// 禁言早检：MarkFailureUntil 按绝对时间冷却，禁言账号不参与调度。
func TestMarkFailureUntilCooldown(t *testing.T) {
	t.Setenv("DS2API_CONFIG_JSON", `{"keys":["k1"],"accounts":[{"email":"acc@example.com","token":"t"}]}`)
	pool := NewPool(config.LoadStore())
	muteUntil := time.Now().Add(2 * time.Hour)
	pool.MarkFailureUntil("acc@example.com", "muted", muteUntil)

	if _, ok := pool.Acquire("", nil); ok {
		t.Fatalf("muted account must not be scheduled")
	}
	hs := pool.HealthSnapshot()["acc@example.com"]
	if hs == nil || !hs["cooling"].(bool) {
		t.Fatalf("expected cooling state, got %v", hs)
	}
	rem, _ := hs["cooldown_remaining_seconds"].(int)
	if rem < 3600 || rem > 7200 {
		t.Fatalf("cooldown should track mute_until, got %ds", rem)
	}
	pool.MarkSuccess("acc@example.com")
	if _, ok := pool.Acquire("", nil); !ok {
		t.Fatalf("account should be schedulable after recovery")
	}
}

// 单账号小时配额：窗口内超限跳过，窗口滑出自动恢复。
func TestPoolHourlyQuota(t *testing.T) {
	t.Setenv("DS2API_ACCOUNT_HOURLY_QUOTA", "2")
	t.Setenv("DS2API_CONFIG_JSON", `{"keys":["k1"],"accounts":[{"email":"only@example.com","token":"t"}]}`)
	pool := NewPool(config.LoadStore())

	// 前两次调度成功并消耗配额
	for i := 0; i < 2; i++ {
		acc, ok := pool.Acquire("", nil)
		if !ok {
			t.Fatalf("acquire %d should succeed within quota", i+1)
		}
		pool.Release(acc.Identifier())
	}
	// 配额耗尽 → 拒绝
	if _, ok := pool.Acquire("", nil); ok {
		t.Fatalf("acquire beyond quota should be rejected")
	}
	qs := pool.Status()["quota"].(map[string]any)
	if len(qs["quota_exhausted"].([]string)) != 1 {
		t.Fatalf("expected exhausted account in quota status, got %v", qs)
	}
	if qs["per_account"].(map[string]int)["only@example.com"] != 2 {
		t.Fatalf("unexpected per-account count: %v", qs["per_account"])
	}
}
