// SPDX-License-Identifier: MITNC-1.0
// Copyright (c) 2026 dailylights — original ds2api-next contribution (MIT + NO CLAUDE).
// Upstream-derived project code in this repository remains AGPL-3.0 (see LICENSE).

package account

import (
	"testing"

	"ds2api/internal/config"
)

// 覆盖上游 Issue #502/#515：禁用账号不应参与调度（包括指定账号直取路径）。
func TestPoolSkipsDisabledAccounts(t *testing.T) {
	t.Setenv("DS2API_ACCOUNT_MAX_INFLIGHT", "2")
	t.Setenv("DS2API_ACCOUNT_MAX_QUEUE", "")
	t.Setenv("DS2API_CONFIG_JSON", `{
		"keys":["k1"],
		"accounts":[
			{"email":"acc1@example.com","token":"token1","disabled":true},
			{"email":"acc2@example.com","token":"token2"}
		]
	}`)
	store := config.LoadStore()
	pool := NewPool(store)

	acc, ok := pool.Acquire("", nil)
	if !ok {
		t.Fatalf("expected acquire of enabled account to succeed")
	}
	if acc.Identifier() != "acc2@example.com" {
		t.Fatalf("expected disabled account to be skipped, got %q", acc.Identifier())
	}

	if _, ok := pool.Acquire("acc1@example.com", nil); ok {
		t.Fatalf("expected targeted acquire of disabled account to fail")
	}
	if acc2, ok := pool.Acquire("acc2@example.com", nil); !ok || acc2.Identifier() != "acc2@example.com" {
		t.Fatalf("expected targeted acquire of enabled account to succeed")
	}
}

// 启用/禁用切换后通过 Reset 立即生效。
func TestPoolResetAppliesDisabledToggle(t *testing.T) {
	t.Setenv("DS2API_ACCOUNT_MAX_INFLIGHT", "2")
	t.Setenv("DS2API_ACCOUNT_MAX_QUEUE", "")
	t.Setenv("DS2API_CONFIG_JSON", `{
		"keys":["k1"],
		"accounts":[
			{"email":"acc1@example.com","token":"token1"},
			{"email":"acc2@example.com","token":"token2","disabled":true}
		]
	}`)
	store := config.LoadStore()
	pool := NewPool(store)

	acc, ok := pool.Acquire("", nil)
	if !ok || acc.Identifier() != "acc1@example.com" {
		t.Fatalf("expected only enabled account to be acquired, got %q ok=%v", acc.Identifier(), ok)
	}

	// 启用 acc2 后 Reset，两个账号都应可调度
	if err := store.Update(func(c *config.Config) error {
		for i := range c.Accounts {
			if c.Accounts[i].Identifier() == "acc2@example.com" {
				c.Accounts[i].Disabled = false
			}
		}
		return nil
	}); err != nil {
		t.Fatalf("store update failed: %v", err)
	}
	pool.Reset()

	seen := map[string]bool{}
	for i := 0; i < 2; i++ {
		a, ok := pool.Acquire("", nil)
		if !ok {
			t.Fatalf("expected acquire success at step %d", i+1)
		}
		seen[a.Identifier()] = true
	}
	if !seen["acc1@example.com"] || !seen["acc2@example.com"] {
		t.Fatalf("expected both accounts schedulable after enabling, got %v", seen)
	}
}
