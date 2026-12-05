package convert

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"
)

// DefaultTimeout 是单次转换的默认超时。
//
// 取 120 秒：一份几十页带图的 pptx 在慢机器上要几十秒，但正常不会超过两分钟。
// 超过说明转换器卡住了，继续等只会占着并发位拖累其它作业。
const DefaultTimeout = 120 * time.Second

// CIOptions 是 LibreOffice 转换器的配置。
type CIOptions struct {
	// Binary 是 soffice / libreoffice 可执行文件路径。
	// 为空时自动探测常见安装位置。
	Binary string
	// ProfileDir 是转换进程的独立用户配置目录。
	//
	// 必须隔离：LibreOffice 用固定路径的用户配置，同一用户并发跑多个实例
	// 会互相抢锁，表现为随机失败或直接挂住。给每个作业一个独立的
	// -env:UserInstallation 才稳。
	ProfileDir string
	// Timeout 是单次转换超时，0 表示用 DefaultTimeout。
	Timeout time.Duration
	// MaxConcurrent 是并发上限。LibreOffice 启动本身就不便宜，
	// 个人实例上并发 2 够用，也能避免同时起一堆进程把内存打满。
	MaxConcurrent int
}

// LibreOffice 是基于 soffice 的转换器实现。
//
// 它把 docx/xlsx/pptx 转成 PDF。选 PDF 而不是 HTML：PDF 能保留字体、
// 分页、图表和幻灯片排版，浏览器又能原生渲染、支持 Range 请求，
// 不必再引入一套前端渲染器。
type LibreOffice struct {
	bin      string
	profile  string
	timeout  time.Duration
	sem      chan struct{}
	version  string
	detected bool
	detErr   error

	mu sync.Mutex
}

// NewLibreOffice 构造转换器。它不在这里探测二进制，避免启动时阻塞；
// 探测推迟到第一次 Available() 调用，并且结果缓存。
func NewLibreOffice(opt CIOptions) *LibreOffice {
	timeout := opt.Timeout
	if timeout <= 0 {
		timeout = DefaultTimeout
	}
	n := opt.MaxConcurrent
	if n <= 0 {
		n = 2
	}
	return &LibreOffice{
		bin:     opt.Binary,
		profile: opt.ProfileDir,
		timeout: timeout,
		sem:     make(chan struct{}, n),
	}
}

// Name 返回含版本号的标识，用于预览缓存定位。
func (l *LibreOffice) Name() string {
	l.detect()
	if l.version == "" {
		return "libreoffice-unknown"
	}
	// 版本号里可能带空格和括号，CacheKey 会清洗，这里只取主版本段落。
	return "libreoffice-" + firstField(l.version)
}

// firstField 取版本字符串的第一段，例如 "24.8.1.2 (build 1)" → "24.8.1.2"。
func firstField(s string) string {
	if i := strings.IndexAny(s, " ("); i > 0 {
		return s[:i]
	}
	return s
}

// Available 报告能否执行转换。
func (l *LibreOffice) Available() bool {
	l.detect()
	return l.detErr == nil && l.bin != ""
}

// detect 探测可执行文件并取版本，只做一次。
func (l *LibreOffice) detect() {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.detected {
		return
	}
	l.detected = true

	bin := l.bin
	if bin == "" {
		bin = findBinary()
	}
	if bin == "" {
		l.detErr = fmt.Errorf("%w: 未找到 soffice/libreoffice", ErrUnavailable)
		return
	}
	l.bin = bin

	// 先确认这个文件真的存在，再做版本探测。
	//
	// 顺序不能反：`exec.Command` 对不存在的二进制返回的是 exec.Error
	// 而不是 *os.PathError，靠错误类型去分辨「找不到」很不可靠
	// （早先的写法就在这里漏判，把不存在的路径也当成可用）。
	// 显式 Stat 一次最直白。
	if fi, err := os.Stat(bin); err != nil || fi.IsDir() {
		l.detErr = fmt.Errorf("%w: %s 不可用: %v", ErrUnavailable, bin, err)
		return
	}

	// 取版本号只作展示，**不能拿它当可用性判据**。
	//
	// Windows 上 `soffice.exe --version` 的表现很特殊：进程退出码是 1，
	// stdout 与 stderr 都是空的（它走 GUI 子系统，输出不进控制台管道）。
	// 早先的判定是「有输出才算可用」，结果装了 LibreOffice 的 Windows 实例
	// 被误判成没装，meta.officePreview 一直是 false，Office 文件永远
	// 落到 unsupported——而实际 `--convert-to pdf` 完全正常。
	//
	// 现在：文件存在就算可用，版本号拿不到留空，Name() 回落到
	// "libreoffice-unknown"。真正的可用性交给第一次 Convert 去证伪。
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	out, _ := exec.CommandContext(ctx, bin, "--version").CombinedOutput()
	l.version = strings.TrimSpace(string(out))
}

// findBinary 按平台探测常见安装位置。
func findBinary() string {
	candidates := []string{"soffice", "libreoffice"}
	if runtime.GOOS == "windows" {
		candidates = append([]string{
			`C:\Program Files\LibreOffice\program\soffice.exe`,
			`C:\Program Files (x86)\LibreOffice\program\soffice.exe`,
		}, candidates...)
	}
	for _, c := range candidates {
		if p, err := exec.LookPath(c); err == nil {
			return p
		}
	}
	return ""
}

// Convert 把 Office 文档转成 PDF。
func (l *LibreOffice) Convert(ctx context.Context, job Job) (Result, error) {
	if !l.Available() {
		return Result{}, l.detErr
	}
	if job.Kind == "" {
		return Result{}, ErrUnsupported
	}
	if err := EnsureDir(job.DstDir); err != nil {
		return Result{}, fmt.Errorf("创建转换输出目录: %w", err)
	}

	// 并发闸门。阻塞时也要响应 ctx 取消，否则用户取消后请求仍挂在这里。
	select {
	case l.sem <- struct{}{}:
		defer func() { <-l.sem }()
	case <-ctx.Done():
		return Result{}, ctx.Err()
	}

	ctx, cancel := context.WithTimeout(ctx, l.timeout)
	defer cancel()

	// 每个作业一个独立配置目录。
	profile := l.profile
	if profile == "" {
		profile = filepath.Join(os.TempDir(), "tdc-lo-profile")
	}
	profile = filepath.Join(profile, fmt.Sprintf("job-%d", time.Now().UnixNano()))
	if err := EnsureDir(profile); err != nil {
		return Result{}, fmt.Errorf("创建转换配置目录: %w", err)
	}
	// 配置目录可能是几百 KB 的一堆文件，作业结束就删，
	// 否则长期运行会积累成大量垃圾。
	defer os.RemoveAll(profile)

	args := []string{
		"--headless",
		"--norestore",
		"--nolockcheck",
		"--nodefault",
		"--nofirststartwizard",
		"-env:UserInstallation=" + fileURL(profile),
		"--convert-to", "pdf",
		"--outdir", job.DstDir,
		job.SrcPath,
	}

	cmd := exec.CommandContext(ctx, l.bin, args...)
	// 不用 CombinedOutput 拼一大坨：转换失败时 soffice 会在 stderr
	// 打一两条有意义的行，但要连 stdout 一起拿。限制大小防止刷屏。
	var buf strings.Builder
	cmd.Stdout = &buf
	cmd.Stderr = &buf

	if err := cmd.Run(); err != nil {
		if errors.Is(ctx.Err(), context.DeadlineExceeded) {
			return Result{}, fmt.Errorf("转换超时（%s）", l.timeout)
		}
		if errors.Is(ctx.Err(), context.Canceled) {
			return Result{}, ctx.Err()
		}
		return Result{}, fmt.Errorf("转换失败: %v（输出：%s）", err, truncate(buf.String(), 400))
	}

	// 产出文件名由 soffice 决定：原名换扩展名为 .pdf。不假设它一定成功，
	// 直接按预期路径核对，对不上再扫目录兜底。
	base := strings.TrimSuffix(filepath.Base(job.SrcPath), filepath.Ext(job.SrcPath))
	want := filepath.Join(job.DstDir, base+".pdf")
	if fi, err := os.Stat(want); err == nil && fi.Size() > 0 {
		return Result{Path: want, MediaType: "application/pdf"}, nil
	}

	// 兜底：目录里唯一的 PDF 就当结果。文件名含特殊字符时
	// soffice 会做转义，靠名字匹配并不可靠。
	entries, _ := os.ReadDir(job.DstDir)
	for _, e := range entries {
		if e.IsDir() || !strings.EqualFold(filepath.Ext(e.Name()), ".pdf") {
			continue
		}
		p := filepath.Join(job.DstDir, e.Name())
		if fi, err := os.Stat(p); err == nil && fi.Size() > 0 {
			return Result{Path: p, MediaType: "application/pdf"}, nil
		}
	}

	return Result{}, fmt.Errorf("转换未产出 PDF（输出：%s）", truncate(buf.String(), 400))
}

func truncate(s string, n int) string {
	s = strings.TrimSpace(s)
	if len(s) <= n {
		return s
	}
	return s[:n] + "…"
}

// fileURL 把本地路径转成 file:// URL。
//
// 不要手写 `"file://" + filepath.ToSlash(p)`：那在 Windows 上得到
// `file://C:/Users/...`（两斜杠），soffice 不认这个形式，会**卡住不退出**
// 而不是报错。表现是转换一直挂到超时，日志里只有一句「转换超时」，
// 完全看不出是 URL 少了斜杠。
//
// 实测对比（Windows 10 + LibreOffice 26.8）：
//
//	file:///C:/Users/...   成功，22 秒
//	file://C:/Users/...    超时，无产物
//	C:\Users\...           超时，无产物
//
// 注意 url.URL{Scheme:"file", Path:"C:/..."} 在 Windows 上仍然输出两斜杠
// （Path 不以 / 开头时不会补出第三个），所以必须显式补前导斜杠。
// 这一步有 TestFileURLFormat 盯着，别凭直觉改。
func fileURL(path string) string {
	p := filepath.ToSlash(path)
	if !strings.HasPrefix(p, "/") {
		p = "/" + p
	}
	return (&url.URL{Scheme: "file", Path: p}).String()
}
