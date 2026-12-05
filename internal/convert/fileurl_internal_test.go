package convert

// 包内测试，专门盯 UserInstallation 的 URL 形式。
//
// 为什么值得单独立一条：这个字符串少一个斜杠不会报错，只会让 soffice
// 卡住不退出，一路挂到超时。日志里只有「转换超时」，看不出是 URL 的问题。
// 这类「错了但不吭声」的参数最难查，所以用测试钉死。

import (
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestFileURLFormat(t *testing.T) {
	got := fileURL(`C:\Users\dream\data\lo-profile`)
	if runtime.GOOS == "windows" {
		const want = "file:///C:/Users/dream/data/lo-profile"
		if got != want {
			t.Fatalf("Windows 上应为 %q，实际 %q", want, got)
		}
	} else {
		if !strings.HasPrefix(got, "file://") {
			t.Fatalf("应以 file:// 开头，实际 %q", got)
		}
	}
	// 三斜杠是硬要求：两斜杠在 Windows 上会让 soffice 卡死。
	if strings.HasPrefix(got, "file://C:") {
		t.Fatalf("不能是两斜杠形式，实际 %q", got)
	}
}

func TestFileURLNoBackslash(t *testing.T) {
	got := fileURL(filepath.Join("a", "b", "c"))
	if strings.Contains(got, `\`) {
		t.Fatalf("URL 里不应出现反斜杠，实际 %q", got)
	}
}
