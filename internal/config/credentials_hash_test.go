// SPDX-License-Identifier: MITNC-1.0
// Copyright (c) 2026 dailylights — original ds2api-next contribution (MIT + NO CLAUDE).
// Upstream-derived project code in this repository remains AGPL-3.0 (see LICENSE).

package config

import "testing"

// 覆盖 API key 哈希存储：明文候选应命中哈希条目，明文存储保持兼容。
func TestHashedAPIKeyVerification(t *testing.T) {
	t.Setenv("DS2API_CONFIG_JSON", `{
		"keys":["k1"],
		"api_keys":[
			{"key":"sha256:8d969eef6ecad3c29a3a629280e686cf0c3f5d5a86aff3ca12020c923adc6c92","name":"hashed"},
			{"key":"legacy-plaintext","name":"legacy"}
		]
	}`)
	store := LoadStore()

	// "123456" 的 sha256
	if !store.HasAPIKey("123456") {
		t.Fatalf("hashed key should verify against its plaintext")
	}
	if !store.HasAPIKey("legacy-plaintext") {
		t.Fatalf("legacy plaintext key should still verify")
	}
	// 既有行为：api_keys 存在时，keys 数组被归一化丢弃
	if store.HasAPIKey("k1") {
		t.Fatalf("keys array should be discarded when api_keys present")
	}
	if store.HasAPIKey("wrong") {
		t.Fatalf("wrong key must not verify")
	}
}

func TestAPIKeyMatches(t *testing.T) {
	hashed := APIKey{Key: HashAPIKey("secret-key")}
	if !APIKeyMatches(hashed, "secret-key") {
		t.Fatalf("hashed entry should match plaintext candidate")
	}
	if APIKeyMatches(hashed, "other") {
		t.Fatalf("hashed entry must not match wrong candidate")
	}
	plain := APIKey{Key: "plain-key"}
	if !APIKeyMatches(plain, "plain-key") {
		t.Fatalf("plaintext entry should match")
	}
}
