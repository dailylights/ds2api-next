// SPDX-License-Identifier: MITNC-1.0
// Copyright (c) 2026 dailylights — original ds2api-next contribution (MIT + NO CLAUDE).
// Upstream-derived project code in this repository remains AGPL-3.0 (see LICENSE).

package protocol

import (
	"encoding/binary"
	"fmt"
)

// DeriveDeviceUUID 按账号种子确定性派生设备 UUID（FNV-1a 双通道，借鉴
// ds-free-api 的按账号派生设备身份做法）。
//
// 背景：登录 payload 与上游请求头中的 device_id 是风控关联账号的关键信号。
// 所有账号共用同一个设备标识（如固定字符串）等于告诉风控"同一台设备登录了
// 几十个账号"。此函数从账号标识派生稳定且互不相同的设备 UUID，
// 重启后保持一致（无需持久化）。
func DeriveDeviceUUID(seed string) string {
	fnv1a := func(data []byte, offset uint64) uint64 {
		h := uint64(0xcbf29ce484222325) ^ offset
		for _, b := range data {
			h ^= uint64(b)
			h *= uint64(0x100000001b3)
		}
		return h
	}
	hi := fnv1a([]byte(seed), 0)
	lo := fnv1a([]byte(seed), 0x9e3779b97f4a7c15)
	var b [16]byte
	binary.BigEndian.PutUint64(b[:8], hi)
	binary.BigEndian.PutUint64(b[8:], lo)
	// 置 UUID v4 版本/变体位，贴近真实设备标识形态
	b[6] = (b[6] & 0x0f) | 0x40
	b[8] = (b[8] & 0x3f) | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:16])
}
