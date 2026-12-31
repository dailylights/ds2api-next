// SPDX-License-Identifier: MITNC-1.0
// Copyright (c) 2026 dailylights — original ds2api-next contribution (MIT + NO CLAUDE).
// Upstream-derived project code in this repository remains AGPL-3.0 (see LICENSE).

package completionruntime

import (
	"strings"
	"testing"
	"time"
)

func TestSessionReuseCacheTTLAndEviction(t *testing.T) {
	c := &sessionReuseCache{entries: map[string]*sessionReuseEntry{}, maxLen: 4}
	ttl := time.Minute
	c.put("k1", "sess-1", "hello world", ttl)
	if c.put("k1", "sess-1", "hello world again", ttl) != "" {
		t.Fatalf("same session should not evict")
	}
	e := c.get("k1", ttl)
	if e == nil || e.prompt != "hello world again" {
		t.Fatalf("entry should be updated in place")
	}

	// TTL 过期后取不到
	c.entries["k1"].lastUsedAt = time.Now().Add(-2 * ttl)
	if c.get("k1", ttl) != nil {
		t.Fatalf("expired entry should be dropped")
	}
}

func TestSessionReusePrefixMatch(t *testing.T) {
	c := &sessionReuseCache{entries: map[string]*sessionReuseEntry{}, maxLen: 8}
	ttl := time.Minute
	c.put("k", "sess-9", "turn1: hi\n", ttl)

	// 前缀扩展 → 复用
	sid, delta, ok := tryReuseSession(c, "k", "turn1: hi\nturn2: more", true, ttl)
	if !ok || sid != "sess-9" || delta != "turn2: more" {
		t.Fatalf("expected reuse, got sid=%q delta=%q ok=%v", sid, delta, ok)
	}

	// 完全相同 prompt（无增量）→ 不复用
	if _, _, ok := tryReuseSession(c, "k", "turn1: hi\n", true, ttl); ok {
		t.Fatalf("identical prompt should not reuse")
	}

	// 前缀不匹配 → 不复用
	if _, _, ok := tryReuseSession(c, "k", "totally different prompt", true, ttl); ok {
		t.Fatalf("non-prefix prompt should not reuse")
	}

	// 关闭开关 → 不复用
	if _, _, ok := tryReuseSession(c, "k", "turn1: hi\nnew", false, ttl); ok {
		t.Fatalf("disabled reuse should never match")
	}
}

func TestSessionReuseReplacementEvictsOldSession(t *testing.T) {
	c := &sessionReuseCache{entries: map[string]*sessionReuseEntry{}, maxLen: 8}
	ttl := time.Minute
	c.put("k", "sess-old", "p1", ttl)
	evicted := c.put("k", "sess-new", "p2", ttl)
	if evicted != "sess-old" {
		t.Fatalf("replacing entry should return old session id, got %q", evicted)
	}
}

func TestSessionReuseCacheCapacity(t *testing.T) {
	c := &sessionReuseCache{entries: map[string]*sessionReuseEntry{}, maxLen: 2}
	ttl := time.Hour
	c.put("a", "s-a", strings.Repeat("a", 10), ttl)
	c.put("b", "s-b", strings.Repeat("b", 10), ttl)
	c.put("c", "s-c", strings.Repeat("c", 10), ttl)
	c.put("d", "s-d", strings.Repeat("d", 10), ttl)
	if len(c.entries) > 2 {
		t.Fatalf("cache should respect capacity, got %d", len(c.entries))
	}
}
