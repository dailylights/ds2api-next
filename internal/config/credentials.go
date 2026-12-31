package config

import (
	"crypto/sha256"
	"encoding/hex"
	"slices"
	"strings"
)

func (c *Config) ReconcileCredentials(base Config) {
	if c == nil {
		return
	}
	currKeys := normalizeKeys(c.Keys)
	currAPIKeys := normalizeAPIKeys(c.APIKeys)
	baseKeys := normalizeKeys(base.Keys)
	baseAPIKeys := normalizeAPIKeys(base.APIKeys)

	keysChanged := !slices.Equal(currKeys, baseKeys)
	apiKeysChanged := !equalAPIKeys(currAPIKeys, baseAPIKeys)

	if keysChanged && !apiKeysChanged {
		c.APIKeys = apiKeysFromStrings(currKeys, apiKeyMap(baseAPIKeys))
	} else {
		c.APIKeys = currAPIKeys
	}
	c.Keys = apiKeysToStrings(c.APIKeys)
}

func normalizeKeys(keys []string) []string {
	if len(keys) == 0 {
		return nil
	}
	out := make([]string, 0, len(keys))
	seen := make(map[string]struct{}, len(keys))
	for _, key := range keys {
		key = strings.TrimSpace(key)
		if key == "" {
			continue
		}
		if _, ok := seen[key]; ok {
			continue
		}
		seen[key] = struct{}{}
		out = append(out, key)
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

func normalizeAPIKeys(items []APIKey) []APIKey {
	if len(items) == 0 {
		return nil
	}
	out := make([]APIKey, 0, len(items))
	seen := make(map[string]struct{}, len(items))
	for _, item := range items {
		key := strings.TrimSpace(item.Key)
		if key == "" {
			continue
		}
		if _, ok := seen[key]; ok {
			continue
		}
		seen[key] = struct{}{}
		out = append(out, APIKey{
			Key:    key,
			Name:   strings.TrimSpace(item.Name),
			Remark: strings.TrimSpace(item.Remark),
		})
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

func apiKeysFromStrings(keys []string, meta map[string]APIKey) []APIKey {
	if len(keys) == 0 {
		return nil
	}
	// 哈希兼容：明文条目的元数据同时登记其哈希形式，
	// 使哈希化后的 keys 列表仍能回查 Name/Remark 等结构化元数据。
	lookup := make(map[string]APIKey, len(meta)*2)
	for k, item := range meta {
		lookup[k] = item
		if k != "" && !IsHashedAPIKey(k) {
			lookup[HashAPIKey(k)] = item
		}
	}
	out := make([]APIKey, 0, len(keys))
	seen := make(map[string]struct{}, len(keys))
	for _, key := range keys {
		key = strings.TrimSpace(key)
		if key == "" {
			continue
		}
		if _, ok := seen[key]; ok {
			continue
		}
		seen[key] = struct{}{}
		if item, ok := lookup[key]; ok {
			out = append(out, APIKey{
				Key:    key,
				Name:   strings.TrimSpace(item.Name),
				Remark: strings.TrimSpace(item.Remark),
			})
			continue
		}
		out = append(out, APIKey{Key: key})
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

func apiKeysToStrings(items []APIKey) []string {
	if len(items) == 0 {
		return nil
	}
	keys := make([]string, 0, len(items))
	for _, item := range items {
		key := strings.TrimSpace(item.Key)
		if key == "" {
			continue
		}
		keys = append(keys, key)
	}
	if len(keys) == 0 {
		return nil
	}
	return keys
}

func apiKeyMap(items []APIKey) map[string]APIKey {
	if len(items) == 0 {
		return nil
	}
	out := make(map[string]APIKey, len(items))
	for _, item := range items {
		key := strings.TrimSpace(item.Key)
		if key == "" {
			continue
		}
		if _, ok := out[key]; ok {
			continue
		}
		out[key] = APIKey{
			Key:    key,
			Name:   strings.TrimSpace(item.Name),
			Remark: strings.TrimSpace(item.Remark),
		}
	}
	return out
}

func equalAPIKeys(a, b []APIKey) bool {
	if len(a) != len(b) {
		return false
	}
	return slices.EqualFunc(a, b, func(x, y APIKey) bool {
		return strings.TrimSpace(x.Key) == strings.TrimSpace(y.Key) &&
			strings.TrimSpace(x.Name) == strings.TrimSpace(y.Name) &&
			strings.TrimSpace(x.Remark) == strings.TrimSpace(y.Remark)
	})
}

// APIKeyHashPrefix 标识 SHA-256 哈希存储的 API key（借鉴仅存哈希的密钥管理方式）。
// 存储格式为 "sha256:<hex>"，明文仅在创建/配置时存在。
const APIKeyHashPrefix = "sha256:"

// IsHashedAPIKey 判断存储的 key 是否为哈希形式。
func IsHashedAPIKey(k string) bool {
	return strings.HasPrefix(strings.TrimSpace(k), APIKeyHashPrefix)
}

// HashAPIKey 将明文 key 转为哈希存储形式。
func HashAPIKey(plain string) string {
	sum := sha256.Sum256([]byte(strings.TrimSpace(plain)))
	return APIKeyHashPrefix + hex.EncodeToString(sum[:])
}

// HashedAPIKeyHex 返回哈希条目的 hex 部分（非哈希条目返回空串）。
func HashedAPIKeyHex(k string) string {
	k = strings.TrimSpace(k)
	if !IsHashedAPIKey(k) {
		return ""
	}
	return strings.TrimPrefix(k, APIKeyHashPrefix)
}

// APIKeyMatches 判断候选明文 key 是否命中存储条目（支持明文与哈希两种存储）。
func APIKeyMatches(item APIKey, candidate string) bool {
	candidate = strings.TrimSpace(candidate)
	if candidate == "" || strings.TrimSpace(item.Key) == "" {
		return false
	}
	if strings.TrimSpace(item.Key) == candidate {
		return true
	}
	if hexPart := HashedAPIKeyHex(item.Key); hexPart != "" {
		sum := sha256.Sum256([]byte(candidate))
		return hex.EncodeToString(sum[:]) == hexPart
	}
	return false
}
