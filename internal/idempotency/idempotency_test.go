// SPDX-License-Identifier: MITNC-1.0
// Copyright (c) 2026 dailylights — original ds2api-next contribution (MIT + NO CLAUDE).
// Upstream-derived project code in this repository remains AGPL-3.0 (see LICENSE).

package idempotency

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
)

func newTestServer(t *testing.T, st *Store, hits *atomic.Int64) *httptest.Server {
	t.Helper()
	return httptest.NewServer(Middleware(st)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := hits.Add(1)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"hit":` + strconv.FormatInt(n, 10) + `}`))
	})))
}

func TestIdempotencyReplaysSameResponse(t *testing.T) {
	st := NewStore(0, 0)
	var hits atomic.Int64
	srv := newTestServer(t, st, &hits)
	defer srv.Close()

	do := func(key string) *http.Response {
		req, _ := http.NewRequest(http.MethodPost, srv.URL, nil)
		req.Header.Set("Idempotency-Key", "k1")
		resp, err := srv.Client().Do(req)
		if err != nil {
			t.Fatalf("request failed: %v", err)
		}
		return resp
	}

	resp1 := do("k1")
	body1 := readAll(t, resp1)
	resp2 := do("k1")
	body2 := readAll(t, resp2)

	if hits.Load() != 1 {
		t.Fatalf("upstream should be hit exactly once, got %d", hits.Load())
	}
	if !bytes.Equal(body1, body2) {
		t.Fatalf("replay must be byte-identical:\n%s\n%s", body1, body2)
	}
	if resp2.Header.Get(replayHeader) != "true" {
		t.Fatalf("replay must be marked")
	}
	if resp1.Header.Get(replayHeader) == "true" {
		t.Fatalf("original response must not be marked")
	}
}

func TestIdempotencyConcurrentRequestsShareResponse(t *testing.T) {
	st := NewStore(0, 0)
	var hits atomic.Int64
	srv := httptest.NewServer(Middleware(st)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		_, _ = w.Write([]byte(`{"n":1}`))
	})))
	defer srv.Close()

	var wg sync.WaitGroup
	results := make([]string, 3)
	for i := 0; i < 3; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			req, _ := http.NewRequest(http.MethodPost, srv.URL, nil)
			req.Header.Set("Idempotency-Key", "conc")
			resp, err := srv.Client().Do(req)
			if err != nil {
				t.Errorf("request %d failed: %v", idx, err)
				return
			}
			results[idx] = string(readAll(t, resp))
			_ = resp.Body.Close()
		}(i)
	}
	wg.Wait()

	if hits.Load() != 1 {
		t.Fatalf("upstream should execute once under concurrency, got %d", hits.Load())
	}
	for i, r := range results {
		if r != `{"n":1}` {
			t.Fatalf("request %d got unexpected body %q", i, r)
		}
	}
}

func TestIdempotencyCallerIsolation(t *testing.T) {
	st := NewStore(0, 0)
	var hits atomic.Int64
	srv := newTestServer(t, st, &hits)
	defer srv.Close()

	do := func(key, caller string) {
		req, _ := http.NewRequest(http.MethodPost, srv.URL, nil)
		req.Header.Set("Idempotency-Key", key)
		req.Header.Set("Authorization", "Bearer "+caller)
		resp, err := srv.Client().Do(req)
		if err != nil {
			t.Fatalf("request failed: %v", err)
		}
		_ = readAll(t, resp)
		_ = resp.Body.Close()
	}
	do("same-key", "caller-a")
	do("same-key", "caller-b")
	if hits.Load() != 2 {
		t.Fatalf("different callers must not share idempotency scope, hits=%d", hits.Load())
	}
}

func TestIdempotencyNonPOSTOrMissingKeyBypasses(t *testing.T) {
	st := NewStore(0, 0)
	var hits atomic.Int64
	srv := httptest.NewServer(Middleware(st)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		_, _ = w.Write([]byte("ok"))
	})))
	defer srv.Close()

	// GET 请求即使带 key 也不拦截
	req, _ := http.NewRequest(http.MethodGet, srv.URL, nil)
	req.Header.Set("Idempotency-Key", "k")
	resp, _ := srv.Client().Do(req)
	_ = readAll(t, resp)
	_ = resp.Body.Close()
	// POST 无 key
	req2, _ := http.NewRequest(http.MethodPost, srv.URL, nil)
	resp2, _ := srv.Client().Do(req2)
	_ = readAll(t, resp2)
	_ = resp2.Body.Close()
	if hits.Load() != 2 {
		t.Fatalf("bypassed requests must hit upstream each time, got %d", hits.Load())
	}
}

func readAll(t *testing.T, resp *http.Response) []byte {
	t.Helper()
	buf := &bytes.Buffer{}
	_, _ = buf.ReadFrom(resp.Body)
	_ = resp.Body.Close()
	return buf.Bytes()
}
