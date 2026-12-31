// SPDX-License-Identifier: MITNC-1.0
// Copyright (c) 2026 dailylights — original ds2api-next contribution (MIT + NO CLAUDE).
// Upstream-derived project code in this repository remains AGPL-3.0 (see LICENSE).

package idempotency

import (
	"crypto/sha256"
	"encoding/hex"
	"net"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"
)

// 幂等重试层（借鉴 ds-free-api：Stripe / OpenAI 约定的 Idempotency-Key）：
// 客户端超时重试不会重复打到上游——命中时字节级回放同一响应并标记
// idempotent-replayed: true；同 key 并发请求等待原请求完成后回放。

const (
	defaultMaxEntries = 512
	defaultTTL        = 24 * time.Hour
	replayHeader      = "Idempotent-Replayed"
	// 单条缓存响应体上限，超出则不缓存（回放方降级为直接执行）
	maxBodyBytes = 10 << 20
	waitTimeout  = 5 * time.Minute
)

type entry struct {
	done   chan struct{}
	status int
	header http.Header
	body   []byte
	// cached=false 表示响应过大等原因未缓存，回放方降级为直接执行
	cached bool
}

// Store 幂等键存储。
type Store struct {
	mu       sync.Mutex
	entries  map[string]*entry
	order    []string
	present  map[string]bool
	maxEntry int
	ttl      time.Duration
	created  map[string]time.Time
}

// NewStore 创建幂等存储。
func NewStore(maxEntries int, ttl time.Duration) *Store {
	if maxEntries <= 0 {
		maxEntries = defaultMaxEntries
	}
	if ttl <= 0 {
		ttl = defaultTTL
	}
	return &Store{
		entries:  map[string]*entry{},
		present:  map[string]bool{},
		maxEntry: maxEntries,
		ttl:      ttl,
		created:  map[string]time.Time{},
	}
}

// ScopeKey 将调用方身份与幂等键组合，避免跨调用方冲突。
func ScopeKey(callerID, key string) string {
	sum := sha256.Sum256([]byte(callerID))
	return hex.EncodeToString(sum[:8]) + ":" + key
}

// CallerIdentityFromRequest 提取调用方标识（API key 优先，退化为客户端 IP）。
func CallerIdentityFromRequest(r *http.Request) string {
	if h := strings.TrimSpace(r.Header.Get("Authorization")); len(h) > 7 && strings.EqualFold(h[:7], "Bearer ") {
		return strings.TrimSpace(h[7:])
	}
	if v := strings.TrimSpace(r.Header.Get("x-api-key")); v != "" {
		return v
	}
	// 匿名调用方按客户端 IP 归组（剥离端口，避免同一客户端每条连接端口不同）
	host := r.RemoteAddr
	if h, _, err := net.SplitHostPort(r.RemoteAddr); err == nil {
		host = h
	}
	return "ip:" + host
}

func (s *Store) pruneLocked(now time.Time) {
	for k, created := range s.created {
		if now.Sub(created) > s.ttl {
			delete(s.entries, k)
			delete(s.created, k)
			delete(s.present, k)
		}
	}
	for len(s.order) > 0 {
		k := s.order[0]
		if _, ok := s.entries[k]; !ok {
			s.order = s.order[1:]
			continue
		}
		if len(s.entries) < s.maxEntry {
			break
		}
		s.order = s.order[1:]
		delete(s.entries, k)
		delete(s.created, k)
		delete(s.present, k)
	}
}

// GetOrCreate 返回同 key 的条目；isNew=true 表示由调用方执行请求并稍后 Finish。
func (s *Store) GetOrCreate(key string) (*entry, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := time.Now()
	s.pruneLocked(now)
	if e, ok := s.entries[key]; ok {
		return e, false
	}
	e := &entry{done: make(chan struct{}), cached: true}
	s.entries[key] = e
	s.created[key] = now
	s.order = append(s.order, key)
	s.present[key] = true
	return e, true
}

// Finish 完成条目记录；响应体超限时标记为未缓存。
func (s *Store) Finish(e *entry, status int, header http.Header, body []byte) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(body) > maxBodyBytes {
		e.cached = false
	} else {
		e.status = status
		e.header = header
		e.body = body
		e.cached = true
	}
	close(e.done)
}

// Abort 标记条目不可缓存（执行中途出错时使用），等待者降级为直接执行。
func (s *Store) Abort(e *entry) {
	s.mu.Lock()
	e.cached = false
	s.mu.Unlock()
	close(e.done)
}

// Middleware 返回幂等中间件；仅作用于携带 Idempotency-Key 的 POST 请求。
func Middleware(st *Store) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			key := strings.TrimSpace(r.Header.Get("Idempotency-Key"))
			if key == "" || r.Method != http.MethodPost {
				next.ServeHTTP(w, r)
				return
			}
			scoped := ScopeKey(CallerIdentityFromRequest(r), key)
			e, fresh := st.GetOrCreate(scoped)
			if !fresh {
				select {
				case <-e.done:
				case <-time.After(waitTimeout):
					w.Header().Set("Content-Type", "application/json")
					w.WriteHeader(http.StatusConflict)
					_, _ = w.Write([]byte(`{"error":{"message":"original request with this Idempotency-Key is still in progress","type":"idempotency_error"}}`))
					return
				}
				if !e.cached {
					// 原响应未缓存（过大/失败），降级为直接执行
					next.ServeHTTP(w, r)
					return
				}
				for k, vv := range e.header {
					for _, v := range vv {
						w.Header().Add(k, v)
					}
				}
				w.Header().Set(replayHeader, "true")
				w.Header().Set("Content-Length", strconv.Itoa(len(e.body)))
				w.WriteHeader(e.status)
				_, _ = w.Write(e.body)
				return
			}

			rec := &captureWriter{ResponseWriter: w, status: http.StatusOK, header: http.Header{}}
			defer func() {
				if rec.finished {
					st.Finish(e, rec.status, rec.header, rec.buf)
				} else {
					st.Abort(e)
				}
			}()
			next.ServeHTTP(rec, r)
		})
	}
}

// captureWriter 记录响应状态、头与字节流，同时原样透传给真实客户端。
type captureWriter struct {
	http.ResponseWriter
	status   int
	header   http.Header
	buf      []byte
	overflow bool
	finished bool
}

func (w *captureWriter) WriteHeader(code int) {
	if w.finished {
		return
	}
	w.status = code
	for k, vv := range w.Header() {
		w.header[k] = vv
	}
	w.ResponseWriter.WriteHeader(code)
}

func (w *captureWriter) Write(b []byte) (int, error) {
	if !w.finished {
		w.finished = true
		if w.header == nil || len(w.header) == 0 {
			for k, vv := range w.Header() {
				w.header[k] = vv
			}
		}
	}
	if !w.overflow {
		if len(w.buf)+len(b) > maxBodyBytes {
			w.overflow = true
			w.buf = nil
		} else {
			w.buf = append(w.buf, b...)
		}
	}
	return w.ResponseWriter.Write(b)
}

func (w *captureWriter) Flush() {
	if f, ok := w.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}
