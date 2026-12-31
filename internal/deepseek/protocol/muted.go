package protocol

import "time"

// MutedError 表示账号处于禁言状态（上游 biz_code=5 user is muted 的等价信号，
// 登录响应 chat.is_muted/mute_until 早检触发）。
type MutedError struct {
	Until time.Time
}

func (e *MutedError) Error() string {
	return "account muted until " + e.Until.Format(time.RFC3339)
}
