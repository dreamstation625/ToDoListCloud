//go:build windows

package logging

import (
	"os"

	"golang.org/x/sys/windows"
)

// hasConsole 判断标准错误是否连着一个控制台。
// 双击 exe 或作为服务运行时没有控制台，此时只写文件，避免写 stderr 失败。
func hasConsole() bool {
	_, err := windows.GetStdHandle(windows.STD_ERROR_HANDLE)
	if err != nil {
		return false
	}
	var mode uint32
	if err := windows.GetConsoleMode(windows.STD_ERROR_HANDLE, &mode); err != nil {
		return false
	}
	return true
}

var _ = os.Stderr
