// SPDX-License-Identifier: MITNC-1.0
// Copyright (c) 2026 dailylights — original ds2api-next contribution (MIT + NO CLAUDE).
// Upstream-derived project code in this repository remains AGPL-3.0 (see LICENSE).

package account

import (
	"os"
	"strconv"
	"time"
)

// 单账号小时级滑动窗口配额（借鉴 ds-free-api 的单账号配额窗口）：
// 免费上游存在 session 级速率限制，单账号短时间高频调用会触发限速/禁言。
// 超出配额的账号临时退出调度，窗口滑出后自动恢复。
// DS2API_ACCOUNT_HOURLY_QUOTA=0（默认）表示关闭。

const quotaWindow = time.Hour

func hourlyQuotaFromEnv() int {
	v := os.Getenv("DS2API_ACCOUNT_HOURLY_QUOTA")
	if v == "" {
		return 0
	}
	n, err := strconv.Atoi(v)
	if err != nil || n < 0 {
		return 0
	}
	return n
}

// inQuotaLocked 返回账号是否仍有小时配额（调用方需持有 p.mu）。
// 有配额时记录本次调度时间戳并返回 true。
func (p *Pool) inQuotaLocked(accountID string) bool {
	if p.hourlyQuota <= 0 {
		return true
	}
	now := time.Now()
	cutoff := now.Add(-quotaWindow)
	ts, ok := p.quota[accountID]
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
	if len(ts) >= p.hourlyQuota {
		p.quota[accountID] = ts
		return false
	}
	p.quota[accountID] = append(ts, now)
	return true
}

// quotaSnapshotLocked 返回各账号当前窗口内的调度次数（调用方需持有 p.mu）。
func (p *Pool) quotaSnapshotLocked() map[string]any {
	now := time.Now()
	cutoff := now.Add(-quotaWindow)
	out := map[string]any{
		"limit":           p.hourlyQuota,
		"window_seconds":  int(quotaWindow.Seconds()),
		"per_account":     map[string]int{},
		"quota_exhausted": []string{},
	}
	exhausted := []string{}
	if p.hourlyQuota > 0 {
		for id, ts := range p.quota {
			count := 0
			for _, t := range ts {
				if t.After(cutoff) {
					count++
				}
			}
			out["per_account"].(map[string]int)[id] = count
			if count >= p.hourlyQuota {
				exhausted = append(exhausted, id)
			}
		}
		out["quota_exhausted"] = exhausted
	}
	return out
}
