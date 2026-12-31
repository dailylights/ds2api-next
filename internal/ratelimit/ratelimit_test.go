// SPDX-License-Identifier: MITNC-1.0
// Copyright (c) 2026 dailylights — original ds2api-next contribution (MIT + NO CLAUDE).
// Upstream-derived project code in this repository remains AGPL-3.0 (see LICENSE).

package ratelimit

import (
	"testing"
	"time"
)

func TestSlidingWindowAllowsWithinRate(t *testing.T) {
	l := New(3, time.Minute)
	now := time.Now()
	for i := 0; i < 3; i++ {
		allowed, remaining, _ := l.Allow("k", now)
		if !allowed {
			t.Fatalf("request %d should be allowed", i+1)
		}
		if remaining != 3-(i+1) {
			t.Fatalf("unexpected remaining %d at request %d", remaining, i+1)
		}
	}
	allowed, _, resetAt := l.Allow("k", now.Add(time.Second))
	if allowed {
		t.Fatalf("4th request should be rejected")
	}
	if resetAt.Before(now) {
		t.Fatalf("resetAt should be in the future")
	}
}

func TestSlidingWindowRecoversAfterWindow(t *testing.T) {
	l := New(2, time.Minute)
	start := time.Now()
	for i := 0; i < 2; i++ {
		if ok, _, _ := l.Allow("k", start); !ok {
			t.Fatalf("request %d should be allowed", i+1)
		}
	}
	if ok, _, _ := l.Allow("k", start.Add(time.Second)); ok {
		t.Fatalf("request beyond rate should be rejected")
	}
	// 窗口滑出后配额恢复
	if ok, _, _ := l.Allow("k", start.Add(2*time.Minute)); !ok {
		t.Fatalf("request after window should be allowed")
	}
}

func TestSlidingWindowKeyIsolation(t *testing.T) {
	l := New(1, time.Minute)
	now := time.Now()
	if ok, _, _ := l.Allow("a", now); !ok {
		t.Fatalf("key a should be allowed")
	}
	if ok, _, _ := l.Allow("b", now); !ok {
		t.Fatalf("key b should be allowed independently")
	}
	if ok, _, _ := l.Allow("a", now); ok {
		t.Fatalf("key a should be limited")
	}
}
