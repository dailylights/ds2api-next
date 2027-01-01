// SPDX-License-Identifier: MITNC-1.0
// Copyright (c) 2026 dailylights — original ds2api-next contribution (MIT + NO CLAUDE).

package weblogin

import (
	"crypto/rand"
	"encoding/hex"
	_ "embed"
	"encoding/json"
	"net/http"
	"strings"
	"sync"
	"time"

)

//go:embed bookmarklet.js
var bookmarkletScript string

const (
	captureStateTTL   = 10 * time.Minute
	maxCaptureStates  = 256
	maxBookmarkletLen = 16 << 10
)

// stateStore issues single-use, short-lived tokens authorizing cross-origin
// bookmarklet capture. A state is consumed on first use, so a leaked state
// cannot be replayed.
type stateStore struct {
	mu    sync.Mutex
	items map[string]time.Time
}

func newStateStore() *stateStore {
	return &stateStore{items: make(map[string]time.Time)}
}

func (s *stateStore) issue() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := time.Now()
	for k, at := range s.items {
		if now.Sub(at) > captureStateTTL {
			delete(s.items, k)
		}
	}
	for len(s.items) >= maxCaptureStates {
		for k := range s.items {
			delete(s.items, k)
			break
		}
	}
	b := make([]byte, 18)
	_, _ = rand.Read(b)
	state := hex.EncodeToString(b)
	s.items[state] = now
	return state
}

func (s *stateStore) exists(state string) bool {
	state = strings.TrimSpace(state)
	if len(state) < 16 || s == nil {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	at, ok := s.items[state]
	return ok && time.Since(at) <= captureStateTTL
}

func (s *stateStore) consume(state string) bool {
	state = strings.TrimSpace(state)
	if len(state) < 16 || s == nil {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	at, ok := s.items[state]
	if !ok {
		return false
	}
	delete(s.items, state)
	return time.Since(at) <= captureStateTTL
}

// handleCaptureState issues a single-use state and the bookmarklet source for
// the fallback page. The page composes the absolute callback URL from its own
// location.origin, so it works behind any host/protocol/port.
func (h *Handler) handleCaptureState(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodGet {
		writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"detail": "GET required"})
		return
	}
	if !sameOrigin(r) {
		writeJSON(w, http.StatusForbidden, map[string]any{"detail": "cross-origin state request rejected"})
		return
	}
	encoded, err := json.Marshal(bookmarkletScript)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]any{"detail": "bookmarklet encode failed"})
		return
	}
	var script string
	_ = json.Unmarshal(encoded, &script)
	writeJSON(w, http.StatusOK, map[string]any{
		"ok":            true,
		"state":         h.States.issue(),
		"capture_path":  "/login/capture",
		"bookmarklet":   script,
		"ttl_seconds":   int(captureStateTTL.Seconds()),
	})
}
