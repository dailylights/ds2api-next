package account

import (
	"testing"

	"ds2api/internal/config"
)

// 覆盖账号池健康退避：连续失败进入冷却、冷却期跳过、成功后恢复调度。
func TestPoolCooldownSkipsAndRecovers(t *testing.T) {
	t.Setenv("DS2API_ACCOUNT_COOLDOWN_BASE_SECONDS", "1")
	t.Setenv("DS2API_ACCOUNT_COOLDOWN_MAX_SECONDS", "2")
	t.Setenv("DS2API_ACCOUNT_MAX_INFLIGHT", "2")
	t.Setenv("DS2API_ACCOUNT_MAX_QUEUE", "")
	t.Setenv("DS2API_CONFIG_JSON", `{
		"keys":["k1"],
		"accounts":[
			{"email":"acc1@example.com","token":"token1"},
			{"email":"acc2@example.com","token":"token2"}
		]
	}`)
	pool := NewPool(config.LoadStore())

	pool.MarkFailure("acc1@example.com", "boom")
	pool.MarkFailure("acc1@example.com", "boom again")

	// acc1 冷却期内不应被调度到
	for i := 0; i < 4; i++ {
		acc, ok := pool.Acquire("", nil)
		if !ok {
			t.Fatalf("expected acquire success at step %d", i+1)
		}
		if acc.Identifier() == "acc1@example.com" {
			t.Fatalf("cooling-down account should be skipped by scheduling")
		}
		pool.MarkSuccess(acc.Identifier())
		pool.Release(acc.Identifier())
	}

	// 成功后恢复：健康记录清空
	if hs := pool.HealthSnapshot()["acc2@example.com"]; hs != nil {
		t.Fatalf("expected MarkSuccess to clear health record, got %v", hs)
	}
	pool.MarkSuccess("acc1@example.com")
	if hs := pool.HealthSnapshot()["acc1@example.com"]; hs != nil {
		t.Fatalf("expected recovered account health to be cleared, got %v", hs)
	}

	// 恢复后可再次调度到 acc1
	seen := map[string]bool{}
	for i := 0; i < 2; i++ {
		acc, ok := pool.Acquire("", nil)
		if !ok {
			t.Fatalf("expected acquire success at step %d", i+1)
		}
		seen[acc.Identifier()] = true
		pool.MarkSuccess(acc.Identifier())
		pool.Release(acc.Identifier())
	}
	if !seen["acc1@example.com"] {
		t.Fatalf("expected recovered account to be schedulable again, got %v", seen)
	}
}
