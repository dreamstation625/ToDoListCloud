// Package convert 定义 Office 文档到可预览格式的转换。
//
// 这一层的存在理由是把「必须有外部程序」这件事关在一个接口后面：
// Office 预览依赖 LibreOffice 这类重量级组件，它不是 Go 能内联进去的，
// 而且多数部署环境根本没有。因此：
//
//   - 没有转换器时，Office 附件照样能上传、下载、进回收站，
//     只是预览状态停在 unsupported，界面提示「下载后查看」。
//     基础功能不能被一个可选的转换组件拖死。
//   - 有转换器时，作业在受控条件下执行：独立临时目录、独立用户配置、
//     超时、并发上限，转换结果校验通过才进缓存。
//
// 缓存以「源文件哈希 + 转换环境标识」定位。后者包含转换器版本，
// 换个 LibreOffice 版本就可能产出不同的 PDF，用旧缓存会看到过期排版。
package convert

import (
	"context"
	"errors"
	"os"
	"path/filepath"
)

// Kind 是附件的大类，决定走哪条转换路径。
type Kind string

const (
	KindDocx Kind = "docx"
	KindXlsx Kind = "xlsx"
	KindPptx Kind = "pptx"
)

// KindOf 按扩展名判断类型，无法识别时返回空串。
func KindOf(name string) Kind {
	switch extName(name) {
	case ".docx":
		return KindDocx
	case ".xlsx":
		return KindXlsx
	case ".pptx":
		return KindPptx
	}
	return ""
}

// BrowserRenderable 报告这种格式能否由前端直接渲染，从而在没有
// 服务端转换器时依然提供预览。
//
// 目前只有 docx：web 端用 docx-preview 在浏览器里解析 OOXML 并排版，
// 服务端零依赖、镜像不增重。取舍是**只保内容不保版式**——分栏、文本框、
// 图表、嵌入对象会走样。这是刻意的降级：看得清大意，胜过只能下载。
//
// 为什么不把 xlsx/pptx 一起放进来：这两个在浏览器里的还原度明显更差
// （表格的公式结果、条件格式、图表基本会丢；幻灯片的母版与动画也保不住），
// 与其做得难看，不如继续走 LibreOffice 或在没有时老实说「不支持」。
func BrowserRenderable(kind Kind) bool {
	return kind == KindDocx
}

func extName(name string) string {
	return lower(filepath.Ext(name))
}

// lower 只处理 ASCII，文件扩展名不会出现需要 Unicode 折叠的情况。
func lower(s string) string {
	b := []byte(s)
	for i := range b {
		if b[i] >= 'A' && b[i] <= 'Z' {
			b[i] += 'a' - 'A'
		}
	}
	return string(b)
}

// Job 是一次转换请求。
type Job struct {
	// SrcPath 是原始文件路径。
	SrcPath string
	// DstDir 是输出目录，转换器把结果写在这里。
	DstDir string
	Kind   Kind
}

// Result 是转换结果。
type Result struct {
	// Path 是产出的文件路径（通常是 PDF）。
	Path string
	// MediaType 是产出文件的媒体类型。
	MediaType string
}

// Converter 把 Office 文档转换成可预览格式。
type Converter interface {
	// Name 用于缓存定位与日志。必须稳定，且能反映转换环境
	// （例如 "libreoffice-24.8"）。换版本时缓存自然失效。
	Name() string
	// Available 报告当前环境能否执行转换。
	Available() bool
	// Convert 执行一次转换。ctx 取消时必须尽快返回，且不留下半成品。
	Convert(ctx context.Context, job Job) (Result, error)
}

// ErrUnavailable 表示当前环境没有可用的转换器。
//
// 单独一个哨兵错误，是为了让上层区分「转换失败」与「压根没装」：
// 前者值得给用户报错，后者只该安静降级成「下载后查看」。
var ErrUnavailable = errors.New("没有可用的 Office 转换器")

// ErrUnsupported 表示这类文件不在转换范围内。
var ErrUnsupported = errors.New("该格式不支持转换")

// Nop 是一个永远不可用的转换器。
//
// 作为默认实现：没配置转换器时，Office 附件预览状态直接落到
// unsupported，界面显示下载入口，而不是报 500。
type Nop struct{}

func (Nop) Name() string    { return "none" }
func (Nop) Available() bool { return false }
func (Nop) Convert(context.Context, Job) (Result, error) {
	return Result{}, ErrUnavailable
}

// CacheKey 算出预览缓存的键。
//
// 只用源文件哈希不够：同一份 docx 在不同 LibreOffice 版本下排版不同，
// 升级后用旧缓存会看到过期效果。把转换器名（含版本）一起编进键里。
func CacheKey(sha256Hex, converterName string) string {
	return sha256Hex + "-" + sanitizeForPath(converterName)
}

// sanitizeForPath 把转换器名变成安全的路径片段。
func sanitizeForPath(s string) string {
	out := make([]byte, 0, len(s))
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c >= '0' && c <= '9', c == '-', c == '_':
			out = append(out, c)
		default:
			out = append(out, '-')
		}
	}
	if len(out) == 0 {
		return "default"
	}
	return string(out)
}

// EnsureDir 创建目录，供转换器实现复用。
func EnsureDir(dir string) error {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	return nil
}
