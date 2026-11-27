package server

import (
	"fmt"
	"time"
)

// nowRFC3339 返回 UTC 的 RFC 3339 时间字符串，统一服务端时间写入格式。
func nowRFC3339() string {
	return time.Now().UTC().Format(time.RFC3339)
}

// validateTimeZone 校验 IANA 时区名。
func validateTimeZone(name string) error {
	if name == "" {
		return fmt.Errorf("时区不能为空")
	}
	if _, err := time.LoadLocation(name); err != nil {
		return fmt.Errorf("无法识别的时区 %s", name)
	}
	return nil
}
