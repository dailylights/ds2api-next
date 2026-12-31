// SPDX-License-Identifier: MITNC-1.0
// Copyright (c) 2026 dailylights — original ds2api-next contribution (MIT + NO CLAUDE).
// Upstream-derived project code in this repository remains AGPL-3.0 (see LICENSE).

package ratelimit

import (
	"sync"
	"time"
)

// Limiter 实现进程内滑动窗口限流（借鉴按调用方维度限流的实践）。
// 以 key（API key 或客户端 IP）为粒度统计窗口内的请求数。
type Limiter struct {
	mu      sync.Mutex
	rate    int
	window  time.Duration
	entries map[string][]time.Time
}

// New 创建限流器；rate 为每个时间窗口允许的最大请求数，rate <= 0 表示不限流。
func New(rate int, window time.Duration) *Limiter {
	return &Limiter{
		rate:    rate,
		window:  window,
		entries: map[string][]time.Time{},
	}
}

// Allow 判断 key 在当前窗口是否放行。
// 返回值：是否放行、窗口剩余配额、窗口最早请求过期时间（Reset 时刻）。
func (l *Limiter) Allow(key string, now time.Time) (bool, int, time.Time) {
	if l == nil || l.rate <= 0 {
		return true, -1, time.Time{}
	}
	l.mu.Lock()
	defer l.mu.Unlock()

	cutoff := now.Add(-l.window)
	ts, ok := l.entries[key]
	if !ok {
		ts = nil
	}
	pruned := ts[:0]
	for _, t := range ts {
		if t.After(cutoff) {
			pruned = append(pruned, t)
		}
	}
	ts = pruned

	if len(ts) >= l.rate {
		resetAt := ts[0].Add(l.window)
		l.entries[key] = ts
		return false, 0, resetAt
	}
	ts = append(ts, now)
	l.entries[key] = ts
	resetAt := ts[0].Add(l.window)
	return true, l.rate - len(ts), resetAt
}
