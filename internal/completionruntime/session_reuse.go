// SPDX-License-Identifier: MITNC-1.0
// Copyright (c) 2026 dailylights — original ds2api-next contribution (MIT + NO CLAUDE).
// Upstream-derived project code in this repository remains AGPL-3.0 (see LICENSE).

package completionruntime

import (
	"strings"
	"sync"
	"time"
)

// sessionReuseEntry 记录一次可复用的上游会话及其已发送的完整 prompt。
// 借鉴 deepseek-web2api-free 的会话复用思路：同一调用方+账号+模型组合，
// 若新请求 prompt 是上次 prompt 的前缀扩展，则复用上游 session 只发送增量尾部，
// 避免每轮全量重发与二次方增长。
type sessionReuseEntry struct {
	sessionID  string
	prompt     string
	lastUsedAt time.Time
}

type sessionReuseCache struct {
	mu      sync.Mutex
	entries map[string]*sessionReuseEntry
	maxLen  int
}

const sessionReuseMaxEntries = 256

var reuseCache = &sessionReuseCache{entries: map[string]*sessionReuseEntry{}, maxLen: sessionReuseMaxEntries}

func sessionReuseKey(callerID, accountID, model string, thinking, search bool) string {
	flags := ""
	switch {
	case thinking && search:
		flags = "ts"
	case thinking:
		flags = "t"
	case search:
		flags = "s"
	}
	return strings.Join([]string{callerID, accountID, model, flags}, "\x00")
}

// get 返回未过期的复用条目。
func (c *sessionReuseCache) get(key string, ttl time.Duration) *sessionReuseEntry {
	c.mu.Lock()
	defer c.mu.Unlock()
	e, ok := c.entries[key]
	if !ok {
		return nil
	}
	if time.Since(e.lastUsedAt) > ttl {
		delete(c.entries, key)
		return nil
	}
	return e
}

// put 写入/替换条目；被替换的旧会话由调用方负责删除，此处返回旧 sessionID。
func (c *sessionReuseCache) put(key, sessionID, prompt string, ttl time.Duration) (evictedSessionID string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	now := time.Now()
	if old, ok := c.entries[key]; ok && old.sessionID != sessionID {
		evictedSessionID = old.sessionID
	}
	// 容量清理：先淘汰过期项，再按最久未使用淘汰
	if len(c.entries) >= c.maxLen {
		for k, e := range c.entries {
			if time.Since(e.lastUsedAt) > ttl {
				delete(c.entries, k)
			}
		}
	}
	for len(c.entries) >= c.maxLen {
		var oldestKey string
		var oldest time.Time
		first := true
		for k, e := range c.entries {
			if first || e.lastUsedAt.Before(oldest) {
				oldestKey, oldest, first = k, e.lastUsedAt, false
			}
		}
		delete(c.entries, oldestKey)
	}
	c.entries[key] = &sessionReuseEntry{sessionID: sessionID, prompt: prompt, lastUsedAt: now}
	return evictedSessionID
}

func (c *sessionReuseCache) remove(key string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	delete(c.entries, key)
}

// tryReuseSession 尝试复用上游会话。返回 (sessionID, 增量 prompt, 是否复用)。
func tryReuseSession(cache *sessionReuseCache, key, prompt string, enabled bool, ttl time.Duration) (string, string, bool) {
	if !enabled {
		return "", "", false
	}
	entry := cache.get(key, ttl)
	if entry == nil {
		return "", "", false
	}
	if entry.prompt == "" || len(prompt) <= len(entry.prompt) || !strings.HasPrefix(prompt, entry.prompt) {
		return "", "", false
	}
	delta := prompt[len(entry.prompt):]
	if strings.TrimSpace(delta) == "" {
		return "", "", false
	}
	return entry.sessionID, delta, true
}
