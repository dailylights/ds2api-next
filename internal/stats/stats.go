// SPDX-License-Identifier: MITNC-1.0
// Copyright (c) 2026 dailylights — original ds2api-next contribution (MIT + NO CLAUDE).
// Upstream-derived project code in this repository remains AGPL-3.0 (see LICENSE).

package stats

import (
	"sync"
	"time"
)

// Stats 进程内用量统计（借鉴 stats_history 采样快照思路）：
// 汇总 API 请求量、错误率与延迟分布，并按固定间隔采样历史时间线供前端绘制。
type routeStat struct {
	count   int64
	errors  int64
	totalMs int64
	maxMs   int64
	lastMs  int64
}

type sample struct {
	ts            int64 `json:"ts"`
	totalRequests int64 `json:"total_requests"`
	totalErrors   int64 `json:"total_errors"`
	avgLatencyMs  int64 `json:"avg_latency_ms"`
}

type Stats struct {
	mu        sync.Mutex
	startedAt time.Time
	total     int64
	errors    int64
	totalMs   int64
	maxMs     int64
	routes    map[string]*routeStat
	history   []sample
}

const (
	historyInterval = 10 * time.Second
	historyMax      = 90 // 15 分钟时间线
)

var (
	global     *Stats
	globalOnce sync.Once
	sampler    sync.Once
)

// Global 返回进程级单例。
func Global() *Stats {
	globalOnce.Do(func() {
		global = &Stats{startedAt: time.Now(), routes: map[string]*routeStat{}}
	})
	sampler.Do(func() {
		go func() {
			ticker := time.NewTicker(historyInterval)
			defer ticker.Stop()
			for range ticker.C {
				global.takeSample()
			}
		}()
	})
	return global
}

// RecordAPIRequest 记录一次 API 请求（路由分类、状态码、耗时）。
func (s *Stats) RecordAPIRequest(class string, status int, dur time.Duration) {
	s.mu.Lock()
	defer s.mu.Unlock()
	ms := dur.Milliseconds()
	s.total++
	s.totalMs += ms
	if ms > s.maxMs {
		s.maxMs = ms
	}
	rs, ok := s.routes[class]
	if !ok {
		rs = &routeStat{}
		s.routes[class] = rs
	}
	rs.count++
	rs.lastMs = ms
	if ms > rs.maxMs {
		rs.maxMs = ms
	}
	rs.totalMs += ms
	if status >= 400 {
		s.errors++
		rs.errors++
	}
}

func (s *Stats) takeSample() {
	s.mu.Lock()
	defer s.mu.Unlock()
	avg := int64(0)
	if s.total > 0 {
		avg = s.totalMs / s.total
	}
	s.history = append(s.history, sample{
		ts:            time.Now().Unix(),
		totalRequests: s.total,
		totalErrors:   s.errors,
		avgLatencyMs:  avg,
	})
	if len(s.history) > historyMax {
		s.history = s.history[len(s.history)-historyMax:]
	}
}

// Snapshot 返回当前统计快照（含最近一次窗口的增量）。
func (s *Stats) Snapshot() map[string]any {
	s.mu.Lock()
	defer s.mu.Unlock()
	avg := int64(0)
	if s.total > 0 {
		avg = s.totalMs / s.total
	}
	routes := make([]map[string]any, 0, len(s.routes))
	for class, rs := range s.routes {
		ravg := int64(0)
		if rs.count > 0 {
			ravg = rs.totalMs / rs.count
		}
		routes = append(routes, map[string]any{
			"route":   class,
			"count":   rs.count,
			"errors":  rs.errors,
			"avg_ms":  ravg,
			"max_ms":  rs.maxMs,
			"last_ms": rs.lastMs,
		})
	}
	var prev sample
	if len(s.history) > 0 {
		prev = s.history[len(s.history)-1]
	}
	delta := map[string]any{
		"requests":     s.total - prev.totalRequests,
		"errors":       s.errors - prev.totalErrors,
		"interval_sec": int(historyInterval.Seconds()),
	}
	return map[string]any{
		"started_at": s.startedAt.Unix(),
		"uptime_sec": int(time.Since(s.startedAt).Seconds()),
		"total":      s.total,
		"errors":     s.errors,
		"avg_ms":     avg,
		"max_ms":     s.maxMs,
		"routes":     routes,
		"interval":   delta,
		"history":    s.history,
	}
}
