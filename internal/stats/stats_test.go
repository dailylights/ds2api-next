// SPDX-License-Identifier: MITNC-1.0
// Copyright (c) 2026 dailylights — original ds2api-next contribution (MIT + NO CLAUDE).
// Upstream-derived project code in this repository remains AGPL-3.0 (see LICENSE).

package stats

import (
	"net/http"
	"testing"
	"time"
)

func TestStatsRecordingAndSnapshot(t *testing.T) {
	s := &Stats{startedAt: time.Now(), routes: map[string]*routeStat{}}
	s.RecordAPIRequest("v1/chat/completions", http.StatusOK, 120*time.Millisecond)
	s.RecordAPIRequest("v1/chat/completions", http.StatusInternalServerError, 30*time.Millisecond)
	s.RecordAPIRequest("v1/models", http.StatusOK, 10*time.Millisecond)

	snap := s.Snapshot()
	if snap["total"].(int64) != 3 {
		t.Fatalf("expected 3 total requests, got %v", snap["total"])
	}
	if snap["errors"].(int64) != 1 {
		t.Fatalf("expected 1 error, got %v", snap["errors"])
	}
	if snap["max_ms"].(int64) != 120 {
		t.Fatalf("expected max latency 120ms, got %v", snap["max_ms"])
	}
	routes := snap["routes"].([]map[string]any)
	if len(routes) != 2 {
		t.Fatalf("expected 2 route classes, got %d", len(routes))
	}
}

func TestHistorySampling(t *testing.T) {
	s := &Stats{startedAt: time.Now(), routes: map[string]*routeStat{}}
	for i := 0; i < 3; i++ {
		s.takeSample()
	}
	snap := s.Snapshot()
	if len(snap["history"].([]sample)) != 3 {
		t.Fatalf("expected 3 history samples")
	}
	if snap["interval"].(map[string]any)["requests"].(int64) != 0 {
		t.Fatalf("interval delta should be 0 with no traffic between samples")
	}
}
