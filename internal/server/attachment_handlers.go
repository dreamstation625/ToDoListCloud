package server

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/dreamstation625/ToDoListCloud/internal/apierr"
	"github.com/dreamstation625/ToDoListCloud/internal/attachment"
	"github.com/dreamstation625/ToDoListCloud/internal/convert"
)

// maxMemoryBudget 是 multipart 解析时允许留在内存里的部分。
//
// 32 MiB 足够容纳正常的表单字段，文件部分会溢出到临时文件。
// 不设成无限：否则传一个几百 MiB 的文件会先被整个读进内存。
const maxMemoryBudget = 32 << 20

// handleListTaskAttachments 列出某个任务的附件。
func (s *Server) handleListTaskAttachments(w http.ResponseWriter, r *http.Request) {
	taskID := r.PathValue("id")
	// 先确认任务存在，否则对不存在的任务会返回空列表，前端分不清
	// 「任务没有附件」和「任务不存在」。
	if _, err := s.tasks.Get(taskID); err != nil {
		apierr.Write(w, err)
		return
	}
	list, err := s.attachments.ListByTask(taskID)
	if err != nil {
		apierr.Write(w, err)
		return
	}

	// 对卡在 pending 的补一次转换。
	//
	// 这是自愈入口：转换在后台跑，进程若在途中退出，那条附件会永远停在
	// pending（内存去重表也随进程没了）。前端为了等结果本来就会轮询列表，
	// 借这个时机重新触发最省事，也不用给运维加一个「修状态」的手工接口。
	// 去重由 tryConvertAsync 内部保证，不会因为轮询频繁就重复起进程。
	//
	// 没有转换器时，这里要把 pending 收尾掉，否则会一直显示「转换中」。
	// 能前端渲染的（docx）落 ready，其余落 unsupported——与上传路径
	// 保持同一套判据，否则同一个文件在两条路径上会得到不同状态。
	if s.converter.Available() {
		for i := range list {
			if list[i].PreviewState == "pending" {
				s.tryConvertAsync(list[i].ID)
			}
		}
	} else {
		for i := range list {
			if list[i].PreviewState != "pending" {
				continue
			}
			if convert.BrowserRenderable(convert.KindOf(list[i].Name)) {
				list[i].PreviewState = "ready"
				_ = s.markPreview(list[i].ID, "ready", "")
			} else {
				list[i].PreviewState = "unsupported"
				_ = s.markPreview(list[i].ID, "unsupported", "")
			}
		}
	}

	s.decorateAttachments(list)
	writeJSON(w, http.StatusOK, map[string]any{"items": list})
}

// decorateAttachments 填上调用方需要的 URL。
//
// 用相对路径而不是绝对地址：实例可能挂在反向代理的子路径下，
// 绝对地址会指到代理后面的内部地址，用户点开就是 404。
func (s *Server) decorateAttachments(list []attachment.Attachment) {
	for i := range list {
		list[i].URL = "/api/v1/attachments/" + list[i].ID
		if list[i].PreviewState == "ready" {
			list[i].PreviewURL = "/api/v1/attachments/" + list[i].ID + "/preview"
		}
	}
}

// handleUploadAttachment 接收一个附件。
//
// 用 multipart 而不是裸 body：一次请求里既要带文件名，也可能带多个文件。
func (s *Server) handleUploadAttachment(w http.ResponseWriter, r *http.Request) {
	taskID := r.PathValue("id")

	// 请求体上限要比附件上限略大：multipart 的分隔符和头部也占字节，
	// 卡在正好等于上限会让「刚好等于上限的文件」被 MaxBytesReader 提前拒掉。
	limit := s.cfg.MaxUploadBytes + (1 << 20)
	r.Body = http.MaxBytesReader(w, r.Body, limit)

	if err := r.ParseMultipartForm(maxMemoryBudget); err != nil {
		// MaxBytesReader 触发时返回的是这个特定错误，转成明确的上限提示。
		if strings.Contains(err.Error(), "http: request body too large") {
			apierr.Write(w, apierr.New(apierr.AttachmentTooLarge,
				fmt.Sprintf("文件超过 %d MiB 上限", s.cfg.MaxUploadBytes/(1024*1024))))
			return
		}
		apierr.Write(w, apierr.New(apierr.InvalidArgument, "表单解析失败").
			WithFields(map[string]string{"body": err.Error()}))
		return
	}
	defer func() {
		if r.MultipartForm != nil {
			_ = r.MultipartForm.RemoveAll()
		}
	}()

	files := r.MultipartForm.File["file"]
	if len(files) == 0 {
		apierr.Write(w, apierr.New(apierr.InvalidArgument, "缺少文件").
			WithFields(map[string]string{"file": "用 file 字段上传"}))
		return
	}

	out := make([]attachment.Attachment, 0, len(files))
	for _, fh := range files {
		f, err := fh.Open()
		if err != nil {
			apierr.Write(w, apierr.New(apierr.InvalidArgument, "读取上传内容失败"))
			return
		}
		a, err := s.attachments.Upload(attachment.UploadInput{
			TaskID:   taskID,
			Name:     fh.Filename,
			Declared: fh.Header.Get("Content-Type"),
			Size:     fh.Size,
			Content:  f,
		})
		f.Close()
		if err != nil {
			apierr.Write(w, err)
			return
		}
		out = append(out, a)
	}

	// Office 附件不在这个请求里等转换。
	//
	// 原来是同步调用 tryConvert，后果是「上传一个 1.6 KB 的 docx 也要等
	// LibreOffice 跑完」：首次转换要初始化用户配置，实测 22 秒起步，慢机器
	// 能到分钟级，客户端 2 分钟超时直接失败——用户看到的是「上传超时」，
	// 完全联想不到是转换慢。
	//
	// 接口本来就按 `pending` → `ready` 设计（列表和上传都会把 pending 的
	// 拿出来补转换），说明异步位置是留好的，只是没接上。这里改成提交后台
	// 转换并立即返回 pending，前端已经有 pending 状态可显示。
	if s.converter.Available() {
		for i := range out {
			if out[i].PreviewState == "pending" {
				s.tryConvertAsync(out[i].ID)
			}
		}
	} else {
		// 没有转换器时不能留一个永远推进不了的「转换中」状态。
		//
		// 但也不能一律落成 unsupported：docx 这类格式前端能自己渲染
		// （web 端用 docx-preview 解析 OOXML），标成 ready 就能预览。
		// 判据放在 convert.BrowserRenderable，与「哪些格式算 Office」
		// 的知识同处一地，避免这里再抄一份扩展名清单。
		for i := range out {
			if out[i].PreviewState != "pending" {
				continue
			}
			if convert.BrowserRenderable(convert.KindOf(out[i].Name)) {
				out[i].PreviewState = "ready"
				_ = s.markPreview(out[i].ID, "ready", "")
			} else {
				out[i].PreviewState = "unsupported"
				_ = s.markPreview(out[i].ID, "unsupported", "")
			}
		}
	}

	s.decorateAttachments(out)
	if len(out) == 1 {
		writeJSON(w, http.StatusCreated, out[0])
		return
	}
	writeJSON(w, http.StatusCreated, map[string]any{"items": out})
}

// tryConvertAsync 在后台把一个附件转成可预览格式。
//
// 为什么不在请求里同步做：转换要起 LibreOffice 进程，首次还要初始化用户
// 配置，实测 22 秒起步。上传一个小 docx 却要等这么久，客户端 2 分钟超时
// 一到就报「上传超时」，用户根本猜不到是转换慢。
//
// 三个必须处理的情况：
//   - 上传路径与列表重试同时盯上同一条：用 converting 去重，否则会起两个
//     进程转同一个文件，把并发位（默认 2）白白占满。
//   - 附件在排队期间被删除：Get 会失败，直接放弃，不记错误日志。
//   - 进程在转换中途挂掉：内存里的去重表随进程消失，那条附件会永远停在
//     pending。所以列表接口会对 pending 的重新触发一次（见
//     handleListTaskAttachments），靠它自愈。
func (s *Server) tryConvertAsync(id string) {
	if _, busy := s.converting.LoadOrStore(id, struct{}{}); busy {
		return
	}
	go func() {
		defer s.converting.Delete(id)
		a, _, err := s.attachments.Get(id)
		if err != nil {
			// 多半是排队期间被删了，不是异常情况，不刷日志。
			return
		}
		if a.PreviewState != "pending" {
			// 别的路径已经推进过状态了，别覆盖。
			return
		}
		s.tryConvert(&a)
	}()
}

// tryConvert 尝试把一个附件转成可预览格式，结果写回库。
//
// 转换失败只把状态改成 failed，不向调用方返回错误：
// 上传本身是成功的，把转换失败包装成「上传失败」会让用户重传一遍。
func (s *Server) tryConvert(a *attachment.Attachment) {
	kind := convert.KindOf(a.Name)
	if kind == "" {
		a.PreviewState = "unsupported"
		_ = s.markPreview(a.ID, "unsupported", "")
		return
	}

	ctx, cancel := context.WithTimeout(context.Background(), convert.DefaultTimeout+10*time.Second)
	defer cancel()

	dir, err := os.MkdirTemp(s.cfg.PreviewCacheDir(), "job-")
	if err != nil {
		s.log.Error("创建转换目录失败", "attachment", a.ID, "error", err)
		a.PreviewState = "failed"
		_ = s.markPreview(a.ID, "failed", "")
		return
	}
	defer os.RemoveAll(dir)

	res, err := s.converter.Convert(ctx, convert.Job{
		SrcPath: s.attachments.RelPath(attachment.StorageKey(a.ID, a.SHA256, a.Name)),
		DstDir:  dir,
		Kind:    kind,
	})
	if err != nil {
		s.log.Warn("Office 转换失败", "attachment", a.ID, "name", a.Name, "error", err)
		a.PreviewState = "failed"
		_ = s.markPreview(a.ID, "failed", "")
		return
	}

	// 缓存以「源文件哈希 + 转换环境标识」定位，换转换器版本自然失效。
	key := convert.CacheKey(a.SHA256, s.converter.Name()) + ".pdf"
	dst := filepath.Join(s.cfg.PreviewCacheDir(), key)
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		s.log.Error("创建预览缓存目录失败", "error", err)
		a.PreviewState = "failed"
		_ = s.markPreview(a.ID, "failed", "")
		return
	}
	if err := moveFile(res.Path, dst); err != nil {
		s.log.Error("写入预览缓存失败", "attachment", a.ID, "error", err)
		a.PreviewState = "failed"
		_ = s.markPreview(a.ID, "failed", "")
		return
	}

	a.PreviewState = "ready"
	if err := s.markPreview(a.ID, "ready", key); err != nil {
		s.log.Error("更新预览状态失败", "attachment", a.ID, "error", err)
	}
}

// moveFile 跨卷兜底地移动文件：先试 rename，失败再复制。
func moveFile(src, dst string) error {
	if err := os.Rename(src, dst); err == nil {
		return nil
	}
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.Create(dst)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		out.Close()
		os.Remove(dst)
		return err
	}
	if err := out.Close(); err != nil {
		os.Remove(dst)
		return err
	}
	return os.Remove(src)
}

// markPreview 更新附件的预览状态与缓存键。
func (s *Server) markPreview(id, state, key string) error {
	var keyArg any
	if key != "" {
		keyArg = key
	}
	_, err := s.pools.Write().Exec(
		`UPDATE attachments SET preview_state = ?, preview_key = ? WHERE id = ?`, state, keyArg, id)
	return err
}

// handleDownloadAttachment 下载原始文件。
func (s *Server) handleDownloadAttachment(w http.ResponseWriter, r *http.Request) {
	a, key, err := s.attachments.Get(r.PathValue("id"))
	if err != nil {
		apierr.Write(w, err)
		return
	}
	f, err := s.attachments.OpenFile(key)
	if err != nil {
		// 记录在而文件没了，是数据损坏，报 500 而不是 404。
		s.log.Error("附件文件缺失", "attachment", a.ID, "key", key, "error", err)
		apierr.Write(w, apierr.Wrap(apierr.InternalUnexpected, "附件文件缺失", err))
		return
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil {
		apierr.Write(w, apierr.Wrap(apierr.InternalUnexpected, "读取附件信息失败", err))
		return
	}

	// 下载一律 attachment，避免浏览器把用户上传的 HTML 当页面直接渲染，
	// 那就是一个存储型 XSS。
	setFileHeaders(w, a.Name, a.MediaType, true)
	w.Header().Set("Content-Length", strconv.FormatInt(fi.Size(), 10))
	http.ServeContent(w, r, a.Name, fi.ModTime(), f)
}

// handlePreviewAttachment 内联预览附件。
func (s *Server) handlePreviewAttachment(w http.ResponseWriter, r *http.Request) {
	a, key, err := s.attachments.Get(r.PathValue("id"))
	if err != nil {
		apierr.Write(w, err)
		return
	}

	// 预览优先走转换缓存（Office → PDF）。
	if a.PreviewState == "ready" {
		var cacheKey string
		err := s.pools.Read().QueryRow(
			`SELECT IFNULL(preview_key, '') FROM attachments WHERE id = ?`, a.ID).Scan(&cacheKey)
		if err != nil {
			apierr.Write(w, apierr.Wrap(apierr.InternalUnexpected, "读取预览信息失败", err))
			return
		}
		if cacheKey != "" {
			s.serveFile(w, r, filepath.Join(s.cfg.PreviewCacheDir(), cacheKey), a.Name, "application/pdf", false)
			return
		}
	}

	switch a.PreviewState {
	case "pending":
		apierr.Write(w, apierr.New(apierr.AttachmentPreviewPending, "预览还在生成，稍后再试"))
		return
	case "failed":
		apierr.Write(w, apierr.New(apierr.AttachmentPreviewFailed, "预览生成失败，请下载原文件"))
		return
	case "unsupported":
		// 明确告诉调用方「不支持预览」而不是 404：
		// 前端据此显示下载入口，而不是当成附件已删除。
		apierr.Write(w, apierr.New(apierr.AttachmentUnsupportedType, "该格式不支持在线预览，请下载"))
		return
	}

	// 原生可预览的格式直接发原文件，供浏览器渲染。
	s.serveFile(w, r, s.attachments.RelPath(key), a.Name, a.MediaType, false)
}

// serveFile 发送一个本地文件，支持 Range 与条件请求。
//
// http.ServeContent 负责 Range（206/416）、If-Modified-Since 与 Last-Modified。
// 自己实现 Range 很容易在边界上出错（末尾字节、多段、非法区间），
// 标准库这块是经过验证的。
func (s *Server) serveFile(w http.ResponseWriter, r *http.Request, path, name, mediaType string, download bool) {
	f, err := os.Open(path)
	if err != nil {
		if os.IsNotExist(err) {
			apierr.Write(w, apierr.New(apierr.AttachmentNotFound, "附件文件不存在"))
			return
		}
		apierr.Write(w, apierr.Wrap(apierr.InternalUnexpected, "打开附件失败", err))
		return
	}
	defer f.Close()

	fi, err := f.Stat()
	if err != nil {
		apierr.Write(w, apierr.Wrap(apierr.InternalUnexpected, "读取附件信息失败", err))
		return
	}

	setFileHeaders(w, name, mediaType, download)
	http.ServeContent(w, r, name, fi.ModTime(), f)
}

// setFileHeaders 设置附件响应头。
//
// 安全相关几条是硬要求：
//   - X-Content-Type-Options: nosniff —— 禁止浏览器猜类型，
//     否则一个 .txt 里写 HTML 也能被当页面执行。
//   - Content-Security-Policy: sandbox —— 预览 PDF/图片时把它关进沙箱。
//   - Content-Disposition —— 下载走 attachment，预览走 inline。
func setFileHeaders(w http.ResponseWriter, name, mediaType string, download bool) {
	disp := "inline"
	if download {
		disp = "attachment"
	}
	// filename* 用 RFC 5987 编码，中文文件名才能正确显示；
	// 同时给一个 ASCII 兜底，老客户端不认 filename* 时也有名字可用。
	ascii := toASCII(name)
	w.Header().Set("Content-Disposition",
		fmt.Sprintf(`%s; filename="%s"; filename*=UTF-8''%s`, disp, ascii, encodeRFC5987(name)))

	w.Header().Set("Content-Type", mediaType)
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Content-Security-Policy", "sandbox")
	// 附件内容可能含敏感信息，不允许任何中间层缓存。
	w.Header().Set("Cache-Control", "private, max-age=0, must-revalidate")
}

// toASCII 生成 ASCII 兜底文件名：非 ASCII 字符替换成下划线。
func toASCII(name string) string {
	var b strings.Builder
	for _, r := range name {
		if r < 128 && r != '"' && r != '\\' && r >= 0x20 {
			b.WriteRune(r)
			continue
		}
		b.WriteByte('_')
	}
	out := b.String()
	if out == "" {
		return "download"
	}
	return out
}

// encodeRFC5987 按 RFC 5987 编码文件名。
func encodeRFC5987(s string) string {
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		c := s[i]
		// RFC 5987 的 attr-char：ALPHA / DIGIT / !#$&+-.^_`|~
		if (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') ||
			strings.IndexByte("!#$&+-.^_`|~", c) >= 0 {
			b.WriteByte(c)
			continue
		}
		fmt.Fprintf(&b, "%%%02X", c)
	}
	return b.String()
}

// handleDeleteAttachment 移除附件。
//
// 移除前报告正文引用数，让用户知道「正文里还有图片指向它」。
// 强制移除才会真的删，避免误点后正文里留下碎图。
func (s *Server) handleDeleteAttachment(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	a, _, err := s.attachments.Get(id)
	if err != nil {
		apierr.Write(w, err)
		return
	}

	// 查正文引用。任务可能已被删除，此时没有正文可查，引用数按 0 算。
	var body string
	var deleted bool
	err = s.pools.Read().QueryRow(
		`SELECT IFNULL(body,''), deleted_at IS NOT NULL FROM tasks WHERE id = ?`, a.TaskID).Scan(&body, &deleted)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		apierr.Write(w, apierr.Wrap(apierr.InternalUnexpected, "读取任务失败", err))
		return
	}

	refs := attachment.CountReferences(body, a.ID)
	if refs > 0 && r.URL.Query().Get("force") != "1" {
		// 409 而不是静默删除：正文里的图片引用会变成碎图，
		// 这是用户不希望看到的，必须先告知。
		apierr.Write(w, apierr.New(apierr.AttachmentInUse,
			fmt.Sprintf("正文中有 %d 处引用该附件，确认移除会留下碎图", refs)).
			WithFields(map[string]string{"references": strconv.Itoa(refs)}))
		return
	}

	if err := s.attachments.Delete(id); err != nil {
		apierr.Write(w, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}
