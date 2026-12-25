package auth

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/dreamstation625/ToDoListCloud/internal/apierr"
	"github.com/dreamstation625/ToDoListCloud/internal/idgen"
)

// ErrSetupClosed 表示实例已经完成初始化，首启设置入口不再接受请求。
//
// 单独一个 error 而不是复用 apierr：调用方需要区分「已经建过账号」
// （应该回 409 并让界面切到登录）与「用户名密码不合法」（应该回 400
// 让用户改输入），两者的处置完全不同。
var ErrSetupClosed = errors.New("实例已完成初始化")

// DefaultUsername 是未指定用户名时使用的默认值。
//
// 三个建号入口（页面设置、环境变量引导、init-user 命令）共用这一个
// 常量，而不是各自写一份 "admin"：它们在用户看来是同一件事，散开后
// 会出现「页面建的是 admin、命令行建的是别的」这种说不清的差异。
//
// 它是**默认值而不是强制值**——三个入口都允许用户改成别的名字。
const DefaultUsername = "admin"

// NeedsSetup 报告这台实例是否还没有使用者账号。
//
// 「有没有账号」是唯一的判据，不额外记一个「已初始化」标志位：
// 两处状态会不同步，而 users 表本身就是一个权威且自带事务的依据。
func (s *Service) NeedsSetup(ctx context.Context) (bool, error) {
	var n int
	if err := s.pools.Read().QueryRowContext(ctx, `SELECT count(*) FROM users`).Scan(&n); err != nil {
		return false, fmt.Errorf("统计使用者: %w", err)
	}
	return n == 0, nil
}

// SetupInput 是首次初始化需要的全部输入。
type SetupInput struct {
	Username string
	Password string
	TimeZone string
	// UserAgent 与 RemoteIP 用于直接建立首条会话，
	// 让用户填完就能进主界面，不要求他再登录一次。
	UserAgent string
	RemoteIP  string
}

// Setup 创建第一位使用者，并直接返回一条可用会话。
//
// 整个动作在一个事务里完成：账号、收件箱、偏好。任何一步失败就整体回滚
// 且**不会**留下半个账号——否则下次启动会因为 users 非空而判定「已初始化」，
// 用户却被挡在登录页外面又没有可用的密码。
//
// 只允许在还没有任何使用者时执行。这个接口是免鉴权的（首启时本来也
// 没有凭据可验），所以「只跑一次」这个约束必须由数据库的 count 判断
// 守住，而不是靠前端不显示入口。
func (s *Service) Setup(ctx context.Context, in SetupInput) (*LoginResult, error) {
	// 留空就按默认用户名建号，不报「必填」。
	//
	// 这是单用户自托管系统，用户名没有「用来区分谁是谁」的作用——
	// 它只是一个登录标识。为此把人卡在第一步（尤其是容器编排那种
	// 根本没人看着屏幕的场景）没有意义。
	username := strings.TrimSpace(in.Username)
	if username == "" {
		username = DefaultUsername
	}
	// 用户名长度与字符不做过于严格的限制：用户名只用于登录，不参与
	// URL 或文件路径。太严只会让人卡在第一步。
	if len([]rune(username)) > 64 {
		return nil, apierr.New(apierr.InvalidArgument, "用户名过长").
			WithFields(map[string]string{"username": "最多 64 个字符"})
	}
	if !ValidPasswordLength(in.Password) {
		return nil, ErrPasswordTooShort
	}

	timeZone := strings.TrimSpace(in.TimeZone)
	if timeZone == "" {
		timeZone = "UTC"
	}

	// 已完成首启时只走读连接，避免占用唯一的写连接。
	needed, err := s.NeedsSetup(ctx)
	if err != nil {
		return nil, err
	}
	if !needed {
		return nil, ErrSetupClosed
	}
	tx, err := s.pools.Write().BeginTx(ctx, nil)
	if err != nil {
		return nil, fmt.Errorf("开启事务: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	// 先在写事务内检查，再计算哈希。两个浏览器同时提交时，第二个会在这里看到
	// 前一个已经提交的行而失败，而不是两个都建成（users.username
	// 有唯一约束兜底，但那是 username 层面，不是「只能有一个账号」）。
	var exists int
	if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM users`).Scan(&exists); err != nil {
		return nil, fmt.Errorf("检查是否已初始化: %w", err)
	}
	if exists > 0 {
		return nil, ErrSetupClosed
	}

	hash, err := HashPassword(in.Password)
	if err != nil {
		return nil, fmt.Errorf("生成密码哈希: %w", err)
	}

	now := time.Now().UTC().Format(time.RFC3339)
	res, err := tx.ExecContext(ctx,
		`INSERT INTO users(username, password_hash, created_at, updated_at) VALUES (?,?,?,?)`,
		username, hash, now, now)
	if err != nil {
		return nil, fmt.Errorf("写入使用者: %w", err)
	}
	userID, err := res.LastInsertId()
	if err != nil {
		return nil, fmt.Errorf("读取使用者 ID: %w", err)
	}

	// 收件箱是系统项目，随账号一起建立。它是「快速记录」的落点，
	// 缺了它首页的输入框无处可去。
	inboxID, err := idgen.NewOrErr()
	if err != nil {
		return nil, err
	}
	if _, err := tx.ExecContext(ctx,
		`INSERT INTO projects(id, parent_id, name, is_inbox, sort_order, created_at, updated_at)
		 VALUES (?, NULL, '收件箱', 1, 0, ?, ?)`,
		inboxID, now, now); err != nil {
		return nil, fmt.Errorf("创建收件箱: %w", err)
	}

	if _, err := tx.ExecContext(ctx,
		`INSERT INTO preferences(user_id, time_zone, updated_at) VALUES (?,?,?)`,
		userID, timeZone, now); err != nil {
		return nil, fmt.Errorf("写入偏好: %w", err)
	}

	raw, digest, err := newToken()
	if err != nil {
		return nil, fmt.Errorf("生成会话令牌: %w", err)
	}
	csrf, err := newCSRFToken()
	if err != nil {
		return nil, fmt.Errorf("生成 CSRF 令牌: %w", err)
	}
	expires := time.Now().UTC().Add(SessionTTL)
	if _, err := tx.ExecContext(ctx,
		`INSERT INTO sessions(id, user_id, created_at, expires_at, user_agent, remote_ip)
		 VALUES (?,?,?,?,?,?)`,
		digest, userID, now, expires.Format(time.RFC3339), in.UserAgent, in.RemoteIP); err != nil {
		return nil, fmt.Errorf("写入会话: %w", err)
	}

	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("提交初始化: %w", err)
	}

	return &LoginResult{
		Token:     raw,
		CSRFToken: csrf,
		ExpiresAt: expires,
		Username:  username,
	}, nil
}
