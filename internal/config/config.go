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

	"github.com/dreamstation625/ToDoListCloud/internal/auth"
)

// CookieSecureMode 决定会话 Cookie 的 Secure 标记怎么给。
//
// 之所以不是个 bool：布尔只能表达「强制带」和「强制不带」两种，
// 而真实部署里最需要的第三种是「看这次请求走的是什么协议」。
// 用 bool 表示它，就只能让部署者替每个请求猜，猜错的表现是
// 「登录返回 201 但立刻掉回登录页」——很难从现象反推到配置。
type CookieSecureMode int

const (
	// CookieSecureAuto 按每个请求的实际协议决定。默认值。
	// HTTPS（含反代声明的 X-Forwarded-Proto: https）带 Secure，
	// 纯 HTTP 不带。同一实例可以同时被两种方式访问。
	CookieSecureAuto CookieSecureMode = iota
	// CookieSecureAlways 一律带 Secure。仅当反代终止 TLS 却不转发
	// X-Forwarded-Proto 时才需要手动指定；此时 HTTP 访问必然无法登录。
	CookieSecureAlways
	// CookieSecureNever 一律不带 Secure。仅用于确定不会走 HTTPS 的场景。
	CookieSecureNever
)

// String 让配置值能被日志和错误信息原样打印。
func (m CookieSecureMode) String() string {
	switch m {
	case CookieSecureAlways:
		return "always"
	case CookieSecureNever:
		return "never"
	default:
		return "auto"
	}
}

// DefaultBootstrapUsername 是环境变量未指定用户名时使用的默认值。
//
// 必须与 auth.DefaultUsername 相同。config 不 import auth（配置包被
// 很多包引入，反过来拉一条 auth → db → sqlite 的依赖链没有好处），
// 所以这里独立声明一份，两边一致由 setup_test.go 断言守住——那是
// 唯一能保证它俩不漂移的地方。
const DefaultBootstrapUsername = "admin"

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
	// 会话 Cookie 的 Secure 策略。默认 auto，见 CookieSecureMode
	// 的注释：不强制 HTTPS，按请求的实际协议决定。
	CookieSecure CookieSecureMode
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
	// BootstrapUsername / BootstrapPassword 是「用环境变量直接建号」的入口。
	//
	// 两者都非空时，serve 启动会自检：库里还没有使用者就按它建号。
	// 这让容器部署可以完全不碰命令行——镜像启动即就绪，适合
	// docker compose / k8s 这类没法中途插一条命令的场景。
	//
	// 用户名留空时回落到 auth.DefaultUsername（admin），与页面设置、
	// init-user 命令一致；密码**必须显式提供**，不从任何地方取默认值——
	// 一个所有人皆知的默认密码比没有密码更危险。
	//
	// 刻意不叫 TODOLIST_PASSWORD：那个变量是 init-user / reset-password
	// 读的，且文档里明确要求「不要留在长期运行的 serve 环境里」。两者
	// 混用时，一次忘记清理的旧变量就会在重启后悄悄改掉密码。
	BootstrapUsername string
	BootstrapPassword string
}

// Load 从环境变量读取配置，缺省值对应开发环境。
func Load() (Config, error) {
	c := Config{
		DataDir:            env("TODOLIST_DATA_DIR", "data"),
		Listen:             env("TODOLIST_LISTEN", "127.0.0.1:8080"),
		PublicURL:          strings.TrimRight(env("TODOLIST_PUBLIC_URL", ""), "/"),
		TrustProxy:         envBool("TODOLIST_TRUST_PROXY", false),
		CookieSecure:       envCookieSecure("TODOLIST_SECURE_COOKIE"),
		TimeZone:           env("TODOLIST_TIMEZONE", "Asia/Shanghai"),
		MaxUploadBytes:     envInt64("TODOLIST_MAX_UPLOAD_MB", 100) * 1024 * 1024,
		TrashRetentionDays: int(envInt64("TODOLIST_TRASH_DAYS", 30)),
		SnapshotKeep:       int(envInt64("TODOLIST_SNAPSHOT_KEEP", 5)),
		OverdueLimit:       int(envInt64("TODOLIST_OVERDUE_LIMIT", 10)),
		LibreOfficePath:    env("TODOLIST_LIBREOFFICE", ""),
		LogMaxBytes:        envInt64("TODOLIST_LOG_MAX_MB", 20) * 1024 * 1024,
		LogBackups:         int(envInt64("TODOLIST_LOG_BACKUPS", 5)),
		BootstrapUsername:  strings.TrimSpace(env("TODOLIST_BOOTSTRAP_USER", "")),
		BootstrapPassword:  env("TODOLIST_BOOTSTRAP_PASSWORD", ""),
	}
	c.LogDir = filepath.Join(c.DataDir, "logs")

	// 配了密码但没给用户名时回落到默认 admin。
	//
	// 在 Load 里做而不是留到 server：这样「有没有配引导」这个问题在
	// 整个程序里只有一个答案（BootstrapUsername != ""），消费端不必
	// 各自再判一次「用户名空但密码有」这种情况。
	//
	// 这里不引入 auth 包的常量，避免 config 依赖 auth（配置包会被
	// 很多包引入，反过来拉一条 auth → db → sqlite 的依赖链没有好处）。
	// 两边保持一致由 setup_test.go 里的断言守住。
	if c.BootstrapUsername == "" && c.BootstrapPassword != "" {
		c.BootstrapUsername = DefaultBootstrapUsername
	}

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
	// 只放行 http:// 与 https://，并且不强制 https：
	// 纯 HTTP 部署是受支持的形态，不是「临时调试」。
	// 这里不能只判 HasPrefix("http")，那样 "httpx://" 也会通过，
	// 而 Scheme() 随后会把它当成 http，链路里多出一个说不清的隐含状态。
	// 大小写不敏感：URL scheme 本身就不区分大小写，写成 HTTPS:// 不该
	// 让 Cookie 白少一层 Secure。
	if c.PublicURL != "" && !hasHTTPScheme(c.PublicURL) {
		return fmt.Errorf("外部地址 %q 必须以 http:// 或 https:// 开头", c.PublicURL)
	}
	// 引导账号的判定：只看**密码**有没有配。
	//
	// 用户名留空是合法的——回落到默认 admin（见下面 normalizeBootstrap）。
	// 只配用户名不配密码才要报错：那种情况实例会一路正常跑到首启设置页，
	// 看起来「env 配了但没生效」，而实际的错误是漏了密码。宁可在启动时
	// 就失败，也别让人去猜。
	if c.BootstrapUsername != "" && c.BootstrapPassword == "" {
		return errors.New("设置了 TODOLIST_BOOTSTRAP_USER 就必须同时设置 TODOLIST_BOOTSTRAP_PASSWORD")
	}
	if c.BootstrapPassword != "" && !auth.ValidPasswordLength(c.BootstrapPassword) {
		return fmt.Errorf("TODOLIST_BOOTSTRAP_PASSWORD 至少 %d 位", auth.MinPasswordLen)
	}
	return nil
}

// hasHTTPScheme 判断外部地址是否以 http:// 或 https:// 开头（大小写不敏感）。
func hasHTTPScheme(u string) bool {
	l := strings.ToLower(u)
	return strings.HasPrefix(l, "http://") || strings.HasPrefix(l, "https://")
}

// Scheme 返回外部访问的协议，用于在请求缺少任何协议线索时兜底。
//
// 只认 TODOLIST_PUBLIC_URL：配置了 https:// 就返回 https，否则 http。
// 不考虑监听地址，因为应用本身不终止 TLS（cmd 里只有 ListenAndServe），
// 端口号写 8443 也不代表真的加密，拿它推断协议只会误导。
//
// 默认 http 是有意偏向可用性的：猜成 https 会让纯 HTTP 部署的 Cookie
// 带上 Secure 而被浏览器丢弃，表现成「登录返回 201 却立刻掉回登录页」；
// 猜成 http 最多只是少一层 Cookie 保护，登录照常。
// 这个方法只作兜底，正常情况下每个请求自己就能说明协议。
func (c Config) Scheme() string {
	if strings.HasPrefix(strings.ToLower(c.PublicURL), "https://") {
		return "https"
	}
	return "http"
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

// envCookieSecure 解析 TODOLIST_SECURE_COOKIE。
//
// 三种写法都接受，因为这个名字在旧部署脚本里已经写成了布尔：
//
//	未设置 / auto / ""        → auto（默认，按请求协议判断）
//	true / 1 / yes / on       → always（保留旧语义：强制带 Secure）
//	false / 0 / no / off      → never（保留旧语义：强制不带）
//
// 显式写 true 的旧部署保持原行为不动，这样升级不会突然改变
// 线上实例的安全姿态；新的 auto 策略只在新装或显式配置时生效。
func envCookieSecure(key string) CookieSecureMode {
	switch strings.ToLower(strings.TrimSpace(os.Getenv(key))) {
	case "":
		return CookieSecureAuto
	case "auto":
		return CookieSecureAuto
	case "always", "force", "required", "on", "yes":
		return CookieSecureAlways
	case "never", "off", "disabled", "no":
		return CookieSecureNever
	}
	// 余下的 t/T/True/f/F/False 各种大小写变体交给 ParseBool。
	// 注意 ParseBool 不认 yes/on，所以上面必须先显式列出来，
	// 否则 "on" 会漏到下面的 auto 分支，与文档写的语义不符。
	if b, err := strconv.ParseBool(strings.TrimSpace(os.Getenv(key))); err == nil {
		if b {
			return CookieSecureAlways
		}
		return CookieSecureNever
	}
	// 认不出来的值按最安全但又不破坏可用性的方式处理：
	// 回到 auto，而不是当作 true——打错一个单词不该让 HTTP 站直接登不上。
	return CookieSecureAuto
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
