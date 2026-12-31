// SPDX-License-Identifier: MITNC-1.0
// Copyright (c) 2026 dailylights — original ds2api-next contribution (MIT + NO CLAUDE).
// Upstream-derived project code in this repository remains AGPL-3.0 (see LICENSE).

package shared

import (
	"context"
	"time"

	"ds2api/internal/config"
	dsclient "ds2api/internal/deepseek/client"
)

// SessionDeleter 抽象远端会话删除能力（由 dsclient.Client 实现）。
type SessionDeleter interface {
	DeleteSessionForToken(ctx context.Context, token string, sessionID string) (*dsclient.DeleteSessionResult, error)
	DeleteAllSessionsForToken(ctx context.Context, token string) error
}

// AutoDeleteRemoteSession 依据 auto_delete.mode 配置删除 DeepSeek 远端会话。
// 由 openai chat / openai responses / claude 三条 HTTP surface 统一复用，
// 确保管理后台的会话删除策略对所有接入协议一致生效。
// mode: "none" 不删除; "single" 删除本次请求创建的会话; "all" 清空账号全部会话。
func AutoDeleteRemoteSession(ctx context.Context, mode string, ds SessionDeleter, accountID, token, sessionID string) {
	if mode == "" || mode == "none" || token == "" || ds == nil {
		return
	}

	// 请求结束后 ctx 可能已被取消，删除动作使用脱离生命周期的独立 ctx。
	deleteCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancel()

	switch mode {
	case "single":
		if sessionID == "" {
			config.Logger.Warn("[auto_delete_sessions] skipped single-session delete because session_id is empty", "account", accountID)
			return
		}
		if _, err := ds.DeleteSessionForToken(deleteCtx, token, sessionID); err != nil {
			config.Logger.Warn("[auto_delete_sessions] failed", "account", accountID, "mode", mode, "session_id", sessionID, "error", err)
			return
		}
		config.Logger.Debug("[auto_delete_sessions] success", "account", accountID, "mode", mode, "session_id", sessionID)
	case "all":
		if err := ds.DeleteAllSessionsForToken(deleteCtx, token); err != nil {
			config.Logger.Warn("[auto_delete_sessions] failed", "account", accountID, "mode", mode, "error", err)
			return
		}
		config.Logger.Debug("[auto_delete_sessions] success", "account", accountID, "mode", mode)
	default:
		config.Logger.Warn("[auto_delete_sessions] unknown mode", "account", accountID, "mode", mode)
	}
}
