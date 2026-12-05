package convert_test

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/dreamstation625/ToDoListCloud/internal/convert"
)

// TestMain 拦截「本进程被当成 soffice 调用」的情况。
//
// 假转换器是测试二进制的一份副本，运行时靠 os.Args[0] 里含 "soffice"
// 来判断自己扮演转换器。真实测试逻辑走 RunTests 分支。
func TestMain(m *testing.M) {
	if strings.Contains(strings.ToLower(os.Args[0]), "soffice") {
		os.Exit(runFakeSoffice())
	}
	os.Exit(m.Run())
}

// runFakeSoffice 模拟 soffice 的调用协议：
//
//	soffice --version            → 打印版本并退出 0
//	soffice ... --outdir D ...   → 视二进制同目录下有无 write-pdf 标记文件，
//	                               决定是否在 D 里写出一个 PDF
func runFakeSoffice() int {
	for _, a := range os.Args[1:] {
		if a == "--version" {
			fmt.Println("LibreOffice 24.8.1.2")
			return 0
		}
	}

	// 找 --outdir 的值。
	var outDir string
	for i, a := range os.Args[1:] {
		if a == "--outdir" && i+2 <= len(os.Args)-1 {
			outDir = os.Args[i+2]
			break
		}
	}

	self, err := os.Executable()
	if err != nil {
		return 1
	}
	if _, err := os.Stat(filepath.Join(filepath.Dir(self), "write-pdf")); err != nil {
		// 标记不存在 → 故意不产出，用于验证「没产物判失败」。
		return 0
	}
	if outDir == "" {
		return 0
	}
	if err := os.MkdirAll(outDir, 0o755); err != nil {
		return 1
	}
	if err := os.WriteFile(filepath.Join(outDir, "out.pdf"), []byte("%PDF-1.4\n"), 0o644); err != nil {
		return 1
	}
	return 0
}

// TestNopIsUnavailable 确认默认实现安静降级。
//
// 这是整个设计的兜底：没装转换器时，附件功能必须照常可用，
// 只是预览状态落到 unsupported。如果这里改成 panic 或返回别的错误，
// 一个可选组件的缺失就会拖死整个附件功能。
func TestNopIsUnavailable(t *testing.T) {
	var c convert.Converter = convert.Nop{}
	if c.Available() {
		t.Fatal("Nop 不应报告可用")
	}
	if _, err := c.Convert(context.Background(), convert.Job{}); !errors.Is(err, convert.ErrUnavailable) {
		t.Fatalf("应返回 ErrUnavailable，得到 %v", err)
	}
}

// TestKindOf 确认只认三种 Office 格式。
func TestKindOf(t *testing.T) {
	cases := map[string]convert.Kind{
		"报告.docx":  convert.KindDocx,
		"表格.XLSX":  convert.KindXlsx,
		"演示.pptx":  convert.KindPptx,
		"图片.png":   "",
		"无扩展名":     "",
		"a.b.docx": convert.KindDocx,
		"old.doc":  "", // 老格式不在范围内
	}
	for name, want := range cases {
		if got := convert.KindOf(name); got != want {
			t.Errorf("KindOf(%q) = %q，期望 %q", name, got, want)
		}
	}
}

// TestBrowserRenderable 钉住「哪些格式能靠前端渲染」。
//
// 这条判据决定没有 LibreOffice 时附件的最终状态：
// 返回 true 的落 ready（前端解析），false 的落 unsupported（只能下载）。
// 判错的后果是不对称的——
//   - 把 xlsx/pptx 误判成 true：界面显示「预览」按钮，点开却渲染不出来，
//     比老实说「不支持」更糟；
//   - 把 docx 误判成 false：白白丢掉一个本来能做出来的预览。
//
// 所以这里把三种 Office 格式都列上，而不是只测 docx 能通过。
func TestBrowserRenderable(t *testing.T) {
	cases := []struct {
		name string
		want bool
	}{
		{"报告.docx", true},
		{"REPORT.DOCX", true},   // 扩展名大小写不影响
		{"a.b.docx", true},      // 多点文件名
		{"表格.xlsx", false},     // 表格在浏览器里还原度差，不做
		{"演示.pptx", false},     // 幻灯片母版与动画保不住，不做
		{"old.doc", false},      // 老格式连 KindOf 都不认
		{"图片.png", false},
		{"无扩展名", false},
		{"", false},
	}
	for _, c := range cases {
		got := convert.BrowserRenderable(convert.KindOf(c.name))
		if got != c.want {
			t.Errorf("BrowserRenderable(KindOf(%q)) = %v，期望 %v", c.name, got, c.want)
		}
	}
}

// TestCacheKeyIncludesConverterName 确认换转换器版本后缓存失效。
//
// 同一份 docx 在不同 LibreOffice 版本下排版不同，用同一份缓存的 PDF
// 会让用户看到过期效果。键里必须带转换器名。
func TestCacheKeyIncludesConverterName(t *testing.T) {
	k1 := convert.CacheKey("abc123", "libreoffice-24.8")
	k2 := convert.CacheKey("abc123", "libreoffice-25.2")
	if k1 == k2 {
		t.Fatal("不同转换器版本应得到不同的缓存键")
	}
	if !strings.HasPrefix(k1, "abc123") {
		t.Fatalf("键应以源文件哈希开头，得到 %q", k1)
	}
	// 转换器名里的点号和空格要清洗成安全字符。
	k3 := convert.CacheKey("abc123", "libre office 24.8")
	if strings.ContainsAny(k3, ` .`) {
		t.Fatalf("缓存键不应含空格和点号，得到 %q", k3)
	}
}

// TestLibreOfficeWithoutBinary 确认找不到二进制时优雅报告不可用。
func TestLibreOfficeWithoutBinary(t *testing.T) {
	c := convert.NewLibreOffice(convert.CIOptions{
		// 指向一个必然不存在的路径，同时屏蔽 PATH 探测。
		Binary: "/nonexistent/definitely/not/soffice",
	})
	if c.Available() {
		t.Fatal("二进制不存在时不应报告可用")
	}
	_, err := c.Convert(context.Background(), convert.Job{Kind: convert.KindDocx})
	if !errors.Is(err, convert.ErrUnavailable) {
		t.Fatalf("应返回 ErrUnavailable，得到 %v", err)
	}
}

// TestLibreOfficeRejectsUnknownKind 确认非 Office 格式被拒。
func TestLibreOfficeRejectsUnknownKind(t *testing.T) {
	c := convert.NewLibreOffice(convert.CIOptions{Binary: fakeBinary(t, true)})
	if !c.Available() {
		t.Fatal("假转换器应报告可用")
	}
	_, err := c.Convert(context.Background(), convert.Job{Kind: ""})
	if !errors.Is(err, convert.ErrUnsupported) {
		t.Fatalf("应返回 ErrUnsupported，得到 %v", err)
	}
}

// TestLibreOfficeHonoursCancel 确认取消能及时返回。
func TestLibreOfficeHonoursCancel(t *testing.T) {
	c := convert.NewLibreOffice(convert.CIOptions{
		Binary:  fakeBinary(t, true),
		Timeout: 30 * time.Second,
	})
	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	_, err := c.Convert(ctx, convert.Job{
		Kind:    convert.KindDocx,
		SrcPath: "x.docx",
		DstDir:  t.TempDir(),
	})
	if err == nil {
		t.Fatal("已取消的 ctx 应返回错误")
	}
}

// TestLibreOfficeFailsWithoutOutput 确认转换"成功"但没产物时判失败。
//
// 假转换器退出码是 0 但不写 PDF。这种情况必须当失败处理：
// 否则会把一个空的预览当成 ready 缓存起来，用户点开是白屏。
func TestLibreOfficeFailsWithoutOutput(t *testing.T) {
	dir := t.TempDir()
	c := convert.NewLibreOffice(convert.CIOptions{
		Binary:  fakeBinary(t, false),
		Timeout: 10 * time.Second,
	})
	_, err := c.Convert(context.Background(), convert.Job{
		Kind:    convert.KindDocx,
		SrcPath: filepath.Join(dir, "报告.docx"),
		DstDir:  filepath.Join(dir, "out"),
	})
	if err == nil {
		t.Fatal("没有产出 PDF 时应判失败")
	}
	if !strings.Contains(err.Error(), "未产出") {
		t.Fatalf("错误信息应说明没有产出，得到 %v", err)
	}
}

// TestEnsureDir 确认目录创建。
func TestEnsureDir(t *testing.T) {
	p := filepath.Join(t.TempDir(), "a", "b", "c")
	if err := convert.EnsureDir(p); err != nil {
		t.Fatalf("EnsureDir: %v", err)
	}
	if fi, err := os.Stat(p); err != nil || !fi.IsDir() {
		t.Fatalf("目录未创建: %v", err)
	}
}

// fakeBinary 生成一个假的 soffice，用于在不装 LibreOffice 的机器上
// 验证调用协议。writePDF 决定它是否产出文件。
//
// 实现方式是把测试二进制自己复制一份当可执行文件，靠环境变量分流
// 到辅助进程分支（TestMain 里判断）。这比写 shell 或批处理稳妥：
// 跨平台行为一致，不受编码、换行符和 PATH 的影响。
func fakeBinary(t *testing.T, writePDF bool) string {
	t.Helper()
	dir := t.TempDir()
	name := "soffice"
	if os.PathSeparator == '\\' {
		name += ".exe"
	}
	p := filepath.Join(dir, name)

	self, err := os.Executable()
	if err != nil {
		t.Fatalf("取测试可执行文件: %v", err)
	}
	src, err := os.ReadFile(self)
	if err != nil {
		t.Fatalf("读取测试可执行文件: %v", err)
	}
	if err := os.WriteFile(p, src, 0o755); err != nil {
		t.Fatalf("写出假转换器: %v", err)
	}

	// 通过环境变量告诉子进程它是假 soffice、以及要不要产出文件。
	// 注意 Convert 用的是 exec.CommandContext，不继承当前进程环境里
	// 我们临时设的值——所以在 LibreOffice 里改用可执行文件同目录的
	// 一个标记文件来传递，最省事且不依赖环境继承。
	marker := filepath.Join(dir, "write-pdf")
	if writePDF {
		if err := os.WriteFile(marker, []byte("1"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return p
}
