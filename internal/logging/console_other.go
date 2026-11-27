//go:build !windows

package logging

// hasConsole 在非 Windows 平台恒为真。
func hasConsole() bool { return true }
