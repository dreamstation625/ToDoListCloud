package config

import (
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// Config 是实例运行所需的全部配置。
// 只从环境变量和命令行读取，不引入配置文件格式，减少升级时的兼容负担。
type Config struct {
	// 数据根。数据库、附件、预览缓存、备份都在它下面。
	DataDir string
	// HTTP 监听地址。
	Listen string
	// 外部访问地址，用于生成绝对链接和校验代理来源。
	PublicURL string
	// 是否信任反向代理转发的头。
	TrustProxy bool
	// 会话 Cookie 是否带 Secure。生产必须为 true。
	SecureCookie bool
	// 时区，作为新记录的默认值。
	TimeZone string
	// 附件单文件上限。
	MaxUploadBytes int64
	// 回收站保留天数。
	TrashRetentionDays int
	// 迁移前快照保留份数。快照是全库副本，无上限会随升级无限膨胀。
	SnapshotKeep int
	// 我的一天逾期列表默认条数。
	OverdueLimit int
	// LibreOffice 可执行文件路径。留空时自动探测常见安装位置；
	// 探测不到就不启用 Office 预览（附件仍可上传下载）。
	LibreOfficePath string
	// 日志配置。
	LogDir      string
	LogMaxBytes int64
	LogBackups  int
}

// Load 从环境变量读取配置，缺省值对应开发环境。
func Load() (Config, error) {
	c := Config{
		DataDir:            env("TODOLIST_DATA_DIR", "data"),
		Listen:             env("TODOLIST_LISTEN", "127.0.0.1:8080"),
		PublicURL:          strings.TrimRight(env("TODOLIST_PUBLIC_URL", ""), "/"),
		TrustProxy:         envBool("TODOLIST_TRUST_PROXY", false),
		SecureCookie:       envBool("TODOLIST_SECURE_COOKIE", false),
		TimeZone:           env("TODOLIST_TIMEZONE", "Asia/Shanghai"),
		MaxUploadBytes:     envInt64("TODOLIST_MAX_UPLOAD_MB", 100) * 1024 * 1024,
		TrashRetentionDays: int(envInt64("TODOLIST_TRASH_DAYS", 30)),
		SnapshotKeep:       int(envInt64("TODOLIST_SNAPSHOT_KEEP", 5)),
		OverdueLimit:       int(envInt64("TODOLIST_OVERDUE_LIMIT", 10)),
		LibreOfficePath:    env("TODOLIST_LIBREOFFICE", ""),
		LogMaxBytes:        envInt64("TODOLIST_LOG_MAX_MB", 20) * 1024 * 1024,
		LogBackups:         int(envInt64("TODOLIST_LOG_BACKUPS", 5)),
	}
	c.LogDir = filepath.Join(c.DataDir, "logs")

	if err := c.validate(); err != nil {
		return Config{}, err
	}
	return c, nil
}

// WithDerivedPaths 在 DataDir 被改写后重算派生路径。
func (c Config) WithDerivedPaths() Config {
	c.LogDir = filepath.Join(c.DataDir, "logs")
	return c
}

// Prepare 创建运行所需的目录。
func (c Config) Prepare() error {
	for _, d := range []string{
		c.DataDir,
		c.AttachmentsDir(),
		c.PreviewCacheDir(),
		c.BackupDir(),
		c.SnapshotDir(),
		c.TempDir(),
		c.LogDir,
	} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			return fmt.Errorf("创建目录 %s: %w", d, err)
		}
	}
	return nil
}

func (c Config) validate() error {
	if c.DataDir == "" {
		return errors.New("数据目录不能为空")
	}
	if _, err := time.LoadLocation(c.TimeZone); err != nil {
		return fmt.Errorf("时区 %q 无法识别: %w", c.TimeZone, err)
	}
	if _, _, err := net.SplitHostPort(c.Listen); err != nil {
		return fmt.Errorf("监听地址 %q 无效: %w", c.Listen, err)
	}
	if c.MaxUploadBytes <= 0 {
		return errors.New("附件上限必须为正数")
	}
	if c.TrashRetentionDays <= 0 {
		return errors.New("回收站保留天数必须为正数")
	}
	if c.SnapshotKeep <= 0 {
		return errors.New("迁移快照保留份数必须为正数")
	}
	if c.SnapshotKeep > 50 {
		return errors.New("迁移快照保留份数不应超过 50，单份快照就是一份全库副本")
	}
	if c.PublicURL != "" && !strings.HasPrefix(c.PublicURL, "http") {
		return fmt.Errorf("外部地址 %q 必须以 http 或 https 开头", c.PublicURL)
	}
	return nil
}

// AttachmentsDir 返回原始附件目录。
func (c Config) AttachmentsDir() string { return filepath.Join(c.DataDir, "attachments") }

// PreviewCacheDir 返回 Office 预览缓存目录。
func (c Config) PreviewCacheDir() string { return filepath.Join(c.DataDir, "preview-cache") }

// BackupDir 返回备份目录。
func (c Config) BackupDir() string { return filepath.Join(c.DataDir, "backups") }

// SnapshotDir 返回迁移前数据库快照目录。
func (c Config) SnapshotDir() string { return filepath.Join(c.DataDir, "snapshots") }

// TempDir 返回同卷临时目录，用于上传落地和备份打包。
func (c Config) TempDir() string { return filepath.Join(c.DataDir, "tmp") }

// DBPath 返回数据库文件路径。
func (c Config) DBPath() string { return filepath.Join(c.DataDir, "app.sqlite") }

func env(key, def string) string {
	if v := strings.TrimSpace(os.Getenv(key)); v != "" {
		return v
	}
	return def
}

func envBool(key string, def bool) bool {
	v := strings.TrimSpace(os.Getenv(key))
	if v == "" {
		return def
	}
	b, err := strconv.ParseBool(v)
	if err != nil {
		return def
	}
	return b
}

func envInt64(key string, def int64) int64 {
	v := strings.TrimSpace(os.Getenv(key))
	if v == "" {
		return def
	}
	n, err := strconv.ParseInt(v, 10, 64)
	if err != nil || n <= 0 {
		return def
	}
	return n
}
