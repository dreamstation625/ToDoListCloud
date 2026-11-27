package convert_test

// 真实 LibreOffice 的端到端转换测试。
//
// 与 convert_test.go 里的假转换器测试互补：那批验证的是**调用协议**
//（参数拼得对不对、没产物怎么判失败、超时怎么算），这批验证的是
// **真能转出可用的 PDF**——只有装了 LibreOffice 才有意义。
//
// 没装时整批 t.Skip，不给 CI 制造红叉：转换器是可选组件，
// 缺了它应用照常跑（Office 落到 unsupported，可下载）。

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/dreamstation625/ToDoListCloud/internal/convert"
)

// sofficeBin 找本机的 soffice，找不到返回空。
func sofficeBin(t *testing.T) string {
	t.Helper()
	if p := os.Getenv("TODOLIST_LIBREOFFICE"); p != "" {
		if _, err := os.Stat(p); err == nil {
			return p
		}
	}
	cands := []string{"soffice", "libreoffice"}
	if os.PathSeparator == '\\' {
		cands = append([]string{
			`C:\Program Files\LibreOffice\program\soffice.exe`,
			`C:\Program Files (x86)\LibreOffice\program\soffice.exe`,
		}, cands...)
	}
	for _, c := range cands {
		if p, err := exec.LookPath(c); err == nil {
			return p
		}
		if _, err := os.Stat(c); err == nil {
			return c
		}
	}
	return ""
}

// newReal 构造一个用真实 soffice 的转换器。
//
// maxConc 决定并发闸门宽度。并发测试必须放开到 >1，否则 sem 会把作业
// 串行化，"并发不互相踩" 根本测不到。
func newReal(t *testing.T, maxConc int) *convert.LibreOffice {
	t.Helper()
	bin := sofficeBin(t)
	if bin == "" {
		t.Skip("本机未安装 LibreOffice，跳过真实转换测试")
	}
	lo := convert.NewLibreOffice(convert.CIOptions{
		Binary:        bin,
		ProfileDir:    t.TempDir(),
		Timeout:       120 * time.Second,
		MaxConcurrent: maxConc,
	})
	if !lo.Available() {
		t.Skipf("LibreOffice 不可用：%s", bin)
	}
	return lo
}

// TestRealConvertThreeFormats 三类 Office 样本各转一次，断言真的出了 PDF。
//
// 断言 PDF 的方式：文件非空 + 以 %PDF- 开头。不解析内容——PDF 里的
// 文字通常是压缩过的流，直接 grep 中文命中不了，硬要解压又得引依赖。
// "能出合法的 PDF 文件"已经是这个功能需要证明的东西。
func TestRealConvertThreeFormats(t *testing.T) {
	lo := newReal(t, 1)

	samples := []struct {
		name string
		kind convert.Kind
	}{
		{"样本.docx", convert.KindDocx},
		{"样本.xlsx", convert.KindXlsx},
		{"样本.pptx", convert.KindPptx},
	}

	for _, s := range samples {
		t.Run(s.name, func(t *testing.T) {
			src := filepath.Join("..", "..", "scripts", "testdata", s.name)
			if _, err := os.Stat(src); err != nil {
				t.Fatalf("缺样本 %s：%v（先跑 scripts/make-office-samples.py）", src, err)
			}

			dst := t.TempDir()
			ctx, cancel := context.WithTimeout(context.Background(), 150*time.Second)
			defer cancel()

			res, err := lo.Convert(ctx, convert.Job{
				SrcPath: src,
				DstDir:  dst,
				Kind:    s.kind,
			})
			if err != nil {
				t.Fatalf("转换失败: %v", err)
			}
			if res.MediaType != "application/pdf" {
				t.Fatalf("媒体类型应为 application/pdf，得到 %q", res.MediaType)
			}

			data, err := os.ReadFile(res.Path)
			if err != nil {
				t.Fatalf("读取产物: %v", err)
			}
			if len(data) < 400 {
				t.Fatalf("PDF 太小（%d 字节），大概率是空文档", len(data))
			}
			// 上面已经断言过 len >= 400，这里直接取前 5 字节。
			if !strings.HasPrefix(string(data[:5]), "%PDF-") {
				t.Fatalf("产物不是合法 PDF，前 5 字节：%q", data[:5])
			}
		})
	}
}

// TestRealConverterNameHasVersion 确认 Vditor 缓存键拿到的名字带版本号。
//
// 缓存键必须含转换器版本：同一份 docx 在不同 LibreOffice 版本下排版
// 不同，用旧缓存会看到过期效果。Name() 返回空版本会让所有版本共用
// 一份缓存，升级后不刷新。
func TestRealConverterNameHasVersion(t *testing.T) {
	lo := newReal(t, 1)
	name := lo.Name()
	if !strings.HasPrefix(name, "libreoffice-") {
		t.Fatalf("名字应以 libreoffice- 开头，得到 %q", name)
	}
	ver := strings.TrimPrefix(name, "libreoffice-")
	if ver == "" || ver == "unknown" {
		t.Fatalf("未取到版本号：%q", name)
	}
	// 版本号应该形如 26.8.3.1，至少含一个点。
	if !strings.Contains(ver, ".") {
		t.Fatalf("版本号看起来不对：%q", ver)
	}
	t.Logf("LibreOffice 版本：%s", ver)
}

// TestRealConvertConcurrent 并发转换不互相踩。
//
// 这是 -env:UserInstallation 隔离的回归：不隔离时多个实例抢同一份
// 用户配置目录，表现为随机失败或挂住。并发跑 3 个，要求全部成功。
func TestRealConvertConcurrent(t *testing.T) {
	// 闸门放开到 3，和并发数一致，才真的同时在跑。
	lo := newReal(t, 3)

	src := filepath.Join("..", "..", "scripts", "testdata", "样本.docx")
	if _, err := os.Stat(src); err != nil {
		t.Skipf("缺样本：%v", err)
	}

	const n = 3
	type outcome struct {
		err  error
		size int
	}
	ch := make(chan outcome, n)
	for i := 0; i < n; i++ {
		go func() {
			dst, err := os.MkdirTemp("", "tdc-conv-")
			if err != nil {
				ch <- outcome{err: err}
				return
			}
			defer os.RemoveAll(dst)
			ctx, cancel := context.WithTimeout(context.Background(), 150*time.Second)
			defer cancel()
			res, err := lo.Convert(ctx, convert.Job{SrcPath: src, DstDir: dst, Kind: convert.KindDocx})
			if err != nil {
				ch <- outcome{err: err}
				return
			}
			fi, err := os.Stat(res.Path)
			if err != nil {
				ch <- outcome{err: err}
				return
			}
			ch <- outcome{size: int(fi.Size())}
		}()
	}

	for i := 0; i < n; i++ {
		o := <-ch
		if o.err != nil {
			t.Fatalf("并发转换第 %d 个失败: %v", i+1, o.err)
		}
		if o.size < 400 {
			t.Fatalf("并发转换第 %d 个产物太小：%d 字节", i+1, o.size)
		}
	}
}
