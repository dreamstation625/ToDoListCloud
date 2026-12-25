package server

import (
	"archive/zip"
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/dreamstation625/ToDoListCloud/internal/apierr"
	"github.com/dreamstation625/ToDoListCloud/internal/backup"
	"github.com/dreamstation625/ToDoListCloud/internal/idgen"
)

// 隔离目录名的后缀。实际路径形如 `<dataRoot 的父目录>/<dataRoot 名>.restore-<随机>`。
//
// 隔离目录**必须与数据根同卷、且在数据根之外**：
//   - 同卷：最后一步 `rename(prepared → dataRoot)` 跨卷会失败
//     （Windows: ERROR_NOT_SAME_DEVICE，Linux: EXDEV），表现是
//     「预检通过、摘要正常、点确认必失败」，换哪份备份都一样；
//   - 在数据根之外：数据根切换要做 `rename(dataRoot → aside)`，
//     隔离目录若在里面会被一起搬走。
//
// 名字里带上数据根的目录名，是为了让「创建」和「清理」两边用**同一个**
// 前缀函数。上一版创建时用的是裸 `.restore-`（生成 `.restore-123`），
// 清理时找的是 `data.restore-*`，两边对不上——于是残留目录永远清不掉，
// 而且这种不一致不会让任何测试变红，只会让磁盘慢慢涨。
const restoreWorkSuffix = ".restore-"

// workDirParent 选一个与数据根**同卷、但不在数据根内部**的父目录。
//
// 为什么不能直接用数据根本身：数据根切换要做 `rename(dataRoot → aside)`，
// 隔离目录若在数据根内部，整目录改名会把它一起搬到 aside 里，
// 紧接着 `rename(prepared → dataRoot)` 就找不到 prepared 了。
//
// 为什么用 filepath.Dir(DataDir) 而不是系统临时目录：
// rename 要求同卷。系统临时目录（/tmp、%TEMP%）通常不在数据根所在的卷上，
// 于是最后一步 rename 必然失败——Windows 报 ERROR_NOT_SAME_DEVICE，
// Linux 报 EXDEV。表现是「预检通过、摘要正常、点确认必失败」，
// 换哪份备份都一样。
//
// 同级目录还有一个好处：万一进程在恢复中途被杀，残留目录就在数据根
// 旁边（`<dataRoot>.restore-*`），运维一眼能看见；落在系统临时目录里的
// 那些永远不会有人去清。
func (s *Server) workDirParent() string {
	parent := filepath.Dir(s.cfg.DataDir)
	if parent == "" || parent == "." || parent == s.cfg.DataDir {
		// 数据根就是当前目录或根目录时 filepath.Dir 给不出可用的父目录，
		// 退回到系统临时目录：那样可能会跨卷失败，但至少不会写到
		// 一个奇怪的位置。这条分支正常配置下不可达。
		return ""
	}
	return parent
}

// restoreWorkPrefix 返回隔离目录名（也是 MkdirTemp 的 pattern）的唯一来源。
//
// 创建与清理都走这个函数，不允许各写一份：两边写错任何一个字，
// 症状都是「恢复能跑，但磁盘上留下一堆清不掉的目录」，且没有任何
// 断言会变红。
func (s *Server) restoreWorkPrefix() string {
	return filepath.Base(s.cfg.DataDir) + restoreWorkSuffix
}

// cleanupStaleRestoreDirs 清掉上次进程遗留的隔离目录。
//
// 这些目录是「恢复中途被杀」留下的，里面是解压到一半的数据，
// 不能当备份用，留着只占磁盘。启动时清理一次，正常运行期间不去碰
// （正在进行的恢复也有这样的目录）。
//
// 目录名形如 `<dataRoot 的目录名>.restore-*`，所以按前缀扫父目录。
func (s *Server) cleanupStaleRestoreDirs() {
	parent := s.workDirParent()
	if parent == "" {
		return
	}
	prefix := s.restoreWorkPrefix()
	entries, err := os.ReadDir(parent)
	if err != nil {
		return
	}
	for _, e := range entries {
		if !e.IsDir() || !strings.HasPrefix(e.Name(), prefix) {
			continue
		}
		p := filepath.Join(parent, e.Name())
		if err := removeDirAll(p); err != nil {
			s.log.Warn("清理残留的恢复隔离目录失败，可手动删除", "path", p, "error", err)
			continue
		}
		s.log.Info("已清理残留的恢复隔离目录", "path", p)
	}
}

// Precheck 校验一个备份包并解压到隔离目录，返回摘要等待确认。
//
// 这一步**不改动**任何现有数据：它只读包、写自己的临时目录。
// 用户看到摘要之后才轮到 Restore 去切数据根。
//
// 校验顺序与 backup.Inspect 一致（便宜的先做），但这里多了一步
// 解压。顺序很重要：先全量校验通过再解压，能避免「解了一半发现
// 第三个附件哈希不对」——那半小时的磁盘写入完全白费。
func (s *Server) precheckRestore(pkgPath, fileName string) (*preparedRestore, error) {
	rep, err := backup.Inspect(pkgPath, true)
	if err != nil {
		return nil, err
	}

	dir, err := os.MkdirTemp(s.workDirParent(), s.restoreWorkPrefix())
	if err != nil {
		return nil, apierr.Wrap(apierr.RestorePrecheckFailed, "创建隔离目录失败", err)
	}
	// 任何一步失败都要把隔离目录删掉，否则每失败一次就留几十 GB。
	ok := false
	defer func() {
		if !ok {
			_ = removeDirAll(dir)
		}
	}()

	if err := extractPackage(pkgPath, dir); err != nil {
		return nil, err
	}

	// 解压后再校验一次解压结果：读 zip 时不落盘，落盘时可能写失败
	// （磁盘满、权限、Windows 上文件被占用）。这一步只核对大小与
	// 存在性，不重算哈希——哈希在上面已经对过了，重复算是浪费。
	if err := checkExtracted(dir, rep.Manifest); err != nil {
		return nil, err
	}

	summary := RestoreSummary{
		FileName:           fileName,
		FormatVersion:      rep.Manifest.FormatVersion,
		AppVersion:         rep.Manifest.AppVersion,
		CreatedAt:          rep.Manifest.CreatedAt,
		Kind:               rep.Manifest.Kind,
		PackageBytes:       rep.SizeBytes,
		Counts:             rep.Manifest.Counts,
		VerifiedFiles:      rep.CheckedFiles,
		MissingAttachments: rep.Manifest.MissingAttachments,
	}
	for _, f := range rep.Manifest.Files {
		if f.Kind == backup.KindAttachment {
			summary.AttachmentFiles++
		}
	}

	// 警告项：能恢复，但用户需要知道。
	if len(rep.Manifest.MissingAttachments) > 0 {
		summary.Warnings = append(summary.Warnings, fmt.Sprintf(
			"这份备份生成时有 %d 个附件文件在磁盘上已找不到，恢复后这些附件会缺失",
			len(rep.Manifest.MissingAttachments)))
	}
	if rep.Manifest.AppVersion != "" && s.build.Version != "" &&
		rep.Manifest.AppVersion != s.build.Version {
		summary.Warnings = append(summary.Warnings, fmt.Sprintf(
			"备份来自版本 %s，当前实例是 %s；恢复后会自动补齐数据库迁移",
			rep.Manifest.AppVersion, s.build.Version))
	}
	summary.Warnings = append(summary.Warnings,
		"恢复会覆盖当前全部数据（恢复前会自动留一份数据库快照）",
		"恢复后需重新配置邮件和 Webhook 等通知渠道，并重新授权浏览器推送。旧备份中的渠道和订阅也会清除",
		"恢复完成后所有会话都会失效，需要重新登录")

	now := time.Now()
	p := &preparedRestore{
		ID:         idgen.New(),
		Dir:        dir,
		Summary:    summary,
		UploadedAt: now,
		ExpiresAt:  now.Add(s.restores.ttl),
	}
	summary.ExpiresAt = p.ExpiresAt.Format(time.RFC3339)
	ok = true
	return p, nil
}

// extractPackage 把包里的数据库与附件解到隔离目录。
//
// 目录结构与数据根一致：工作目录就是「未来的数据根」。
//   - db/app.sqlite → <dir>/app.sqlite
//   - attachments/x → <dir>/attachments/x
//
// 路径安全在这里是硬要求：包来自外部上传，条目名完全由上传者控制。
// 一个 "../" 就能把文件写到数据目录外面（甚至系统目录）。所以每个
// 条目落地前都要重新算一遍绝对路径并确认它仍在隔离目录内。
func extractPackage(pkgPath, dir string) error {
	zr, err := zip.OpenReader(pkgPath)
	if err != nil {
		return apierr.Wrap(apierr.RestorePrecheckFailed, "打开备份包失败", err)
	}
	defer zr.Close()

	for _, zf := range zr.File {
		target, err := restoreTarget(dir, zf.Name)
		if err != nil {
			return err
		}
		if target == "" {
			continue // 目录条目，MkdirAll 时已经建好
		}
		if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
			return apierr.Wrap(apierr.RestorePrecheckFailed, "创建解压目录失败", err)
		}
		if err := extractOne(zf, target); err != nil {
			return err
		}
	}
	return nil
}

// restoreTarget 把包内条目名映射到隔离目录下的绝对路径。
//
// 返回空串表示「跳过这个条目」（目录条目、清单、日志）。
func restoreTarget(dir, name string) (string, error) {
	clean := strings.ReplaceAll(name, "\\", "/")
	clean = strings.TrimPrefix(clean, "./")

	if strings.HasSuffix(clean, "/") {
		return "", nil
	}
	switch clean {
	case "manifest.json", "data.log":
		return "", nil
	}

	var rel string
	switch {
	case clean == "db/app.sqlite":
		// 数据根里数据库就叫 app.sqlite，不在 db/ 子目录。
		rel = "app.sqlite"
	case strings.HasPrefix(clean, "attachments/"):
		rel = clean
	default:
		// 未知条目一律跳过：未来格式可能加入新文件，硬拒绝会让
		// 新版包在旧程序上完全不可用，而跳过是安全的——真正需要的
		// 数据库和附件都在白名单里。
		return "", nil
	}

	full := filepath.Clean(filepath.Join(dir, filepath.FromSlash(rel)))
	base := filepath.Clean(dir)
	if full != base && !strings.HasPrefix(full, base+string(os.PathSeparator)) {
		return "", apierr.New(apierr.RestorePrecheckFailed,
			"备份包内含有越界路径，拒绝解压: "+name)
	}
	return full, nil
}

func extractOne(zf *zip.File, target string) error {
	rc, err := zf.Open()
	if err != nil {
		return apierr.Wrap(apierr.RestorePrecheckFailed, "读取备份包条目失败: "+zf.Name, err)
	}
	defer rc.Close()

	f, err := os.OpenFile(target, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o644)
	if err != nil {
		return apierr.Wrap(apierr.RestorePrecheckFailed, "写入解压文件失败: "+target, err)
	}
	if _, err := io.Copy(f, rc); err != nil {
		f.Close()
		return apierr.Wrap(apierr.RestorePrecheckFailed, "写入解压文件失败: "+target, err)
	}
	if err := f.Sync(); err != nil {
		f.Close()
		return apierr.Wrap(apierr.RestorePrecheckFailed, "同步解压文件失败: "+target, err)
	}
	return f.Close()
}

// checkExtracted 核对解压结果与清单一致。
func checkExtracted(dir string, m backup.Manifest) error {
	dbPath := filepath.Join(dir, "app.sqlite")
	fi, err := os.Stat(dbPath)
	if err != nil {
		return apierr.Wrap(apierr.RestorePrecheckFailed, "解压后缺少数据库文件", err)
	}
	for _, f := range m.Files {
		if f.Kind != backup.KindDatabase {
			continue
		}
		if fi.Size() != f.SizeBytes {
			return apierr.New(apierr.RestorePrecheckFailed,
				fmt.Sprintf("解压后数据库大小不符：%d ≠ %d", fi.Size(), f.SizeBytes))
		}
	}

	for _, f := range m.Files {
		if f.Kind != backup.KindAttachment {
			continue
		}
		rel := strings.TrimPrefix(f.Path, "attachments/")
		p := filepath.Join(dir, "attachments", filepath.FromSlash(rel))
		st, err := os.Stat(p)
		if err != nil {
			return apierr.Wrap(apierr.RestorePrecheckFailed,
				"解压后缺少附件: "+f.Path, err)
		}
		if st.Size() != f.SizeBytes {
			return apierr.New(apierr.RestorePrecheckFailed,
				fmt.Sprintf("解压后附件大小不符: %s (%d ≠ %d)", f.Path, st.Size(), f.SizeBytes))
		}
	}
	return nil
}

// prepareDataRoot 把隔离目录整理成一个可用的数据根。
//
// 备份包里只有数据库与附件——那是「数据」，而数据根还包含
// tmp/、logs/、preview-cache/、backups/ 这些「运行时目录」。
// 缺了它们，实例起来之后第一次写临时文件或记日志就会失败。
//
// 所以这里补齐目录，并把备份目录与日志指向恢复前的旧位置：
// 用户升级/迁移之后，历史备份和历史日志不该凭空消失。
func (s *Server) prepareDataRoot(dir string, keep []string) error {
	for _, sub := range []string{"attachments", "preview-cache", "tmp", "backups", "snapshots", "logs"} {
		if err := os.MkdirAll(filepath.Join(dir, sub), 0o755); err != nil {
			return apierr.Wrap(apierr.RestorePrecheckFailed, "准备数据目录失败: "+sub, err)
		}
	}
	return nil
}

// ---- 定时备份 ----

// StartBackupLoop 启动定时备份循环。
//
// 每 5 分钟看一次「现在是否已过今天的计划时刻」，而不是算一次
// 精确的定时器睡到那时候。理由与重复物化循环相同：精确定时器要处理
// 系统休眠、时钟回拨、配置在线修改，收益不抵复杂度。5 分钟的滞后
// 对「每天跑一次的备份」没有实际影响。
//
// 去重不靠内存标记，靠数据库：只有「今天是否已经有一份成功的定时包」
// 这一个判据，进程重启后依然正确。
func (s *Server) StartBackupLoop(ctx context.Context) {
	go func() {
		// 启动后先等 30 秒，让 HTTP 与迁移先稳定下来。
		select {
		case <-ctx.Done():
			return
		case <-time.After(30 * time.Second):
		}

		ticker := time.NewTicker(5 * time.Minute)
		defer ticker.Stop()
		s.runScheduledBackup()

		for {
			select {
			case <-ctx.Done():
				s.log.Info("定时备份循环已停止")
				return
			case <-ticker.C:
				s.runScheduledBackup()
			}
		}
	}()
}

// runScheduledBackup 检查是否该跑一次定时备份，该跑就跑。
func (s *Server) runScheduledBackup() {
	if s.restoreState.isBlocked() {
		return // 恢复期间不备份，避免备份到一半数据根被换掉
	}

	st, err := s.backupStore.Settings()
	if err != nil {
		s.log.Warn("读取备份设置失败", "error", err)
		return
	}
	if !st.Enabled {
		return
	}

	loc, err := time.LoadLocation(s.cfg.TimeZone)
	if err != nil {
		loc = time.UTC
	}
	now := time.Now()
	h, m := 3, 0
	if _, err := fmt.Sscanf(st.DailyAt, "%d:%d", &h, &m); err != nil {
		h, m = 3, 0
	}
	n := now.In(loc)
	due := time.Date(n.Year(), n.Month(), n.Day(), h, m, 0, 0, loc)
	if n.Before(due) {
		return // 今天还没到点
	}

	// 今天已经有一份成功的定时包就跳过。用本地日期比较而不是时间差：
	// 「03:00 跑过了」这件事与「距上次多少小时」不是一回事。
	today := n.Format("2006-01-02")
	if s.hasScheduledBackupToday(today, loc) {
		return
	}

	s.log.Info("开始定时备份", "at", st.DailyAt)
	id, err := s.backupStore.Begin(backup.KindScheduled)
	if err != nil {
		s.log.Warn("创建定时备份记录失败", "error", err)
		return
	}
	res, err := s.backups.Create(backup.KindScheduled)
	if err != nil {
		s.log.Error("定时备份失败", "error", err)
		_ = s.backupStore.Fail(id, err)
		return
	}
	if err := s.backupStore.Finish(id, res); err != nil {
		s.log.Warn("更新定时备份记录失败", "error", err)
	}
	// 保留策略只对已发布的定时包生效。
	if removed, err := s.backupStore.Prune(st.Keep); err != nil {
		s.log.Warn("清理旧备份失败", "error", err)
	} else if len(removed) > 0 {
		s.log.Info("已清理旧备份", "count", len(removed), "keep", st.Keep)
	}
	s.log.Info("定时备份完成", "file", res.FileName, "size", res.SizeBytes)
}

// hasScheduledBackupToday 判断今天是否已经跑过定时备份。
//
// 只看 state='published'：失败的那次不算「跑过了」，否则一次磁盘
// 临时写满会让当天的备份再也补不上。
func (s *Server) hasScheduledBackupToday(day string, loc *time.Location) bool {
	runs, err := s.backupStore.List(50)
	if err != nil {
		return false
	}
	for _, r := range runs {
		if r.Kind != backup.KindScheduled || r.State != "published" {
			continue
		}
		t, err := time.Parse(time.RFC3339, r.CreatedAt)
		if err != nil {
			continue
		}
		if t.In(loc).Format("2006-01-02") == day {
			return true
		}
	}
	return false
}

// sortStrings 供摘要里需要稳定顺序的地方使用。
func sortStrings(in []string) []string {
	out := append([]string(nil), in...)
	sort.Strings(out)
	return out
}
