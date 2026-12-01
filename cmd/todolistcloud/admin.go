package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/dreamstation625/ToDoListCloud/internal/apierr"
	"github.com/dreamstation625/ToDoListCloud/internal/auth"
	"github.com/dreamstation625/ToDoListCloud/internal/config"
	"github.com/dreamstation625/ToDoListCloud/internal/db"
)

// bootstrap 打开数据库并执行迁移，供管理命令复用。
func bootstrap() (config.Config, *db.Pools, error) {
	cfg, err := config.Load()
	if err != nil {
		return config.Config{}, nil, err
	}
	if err := cfg.Prepare(); err != nil {
		return config.Config{}, nil, err
	}
	if err := ensureLocalFS(cfg.DataDir); err != nil {
		return config.Config{}, nil, err
	}

	pools, err := db.Open(db.Options{Path: cfg.DBPath(), ReadConns: 2})
	if err != nil {
		return config.Config{}, nil, fmt.Errorf("打开数据库: %w", err)
	}
	if _, err := db.Migrate(pools, db.MigrateOptions{
		DBPath:       cfg.DBPath(),
		SnapshotDir:  cfg.SnapshotDir(),
		AppVersion:   version,
		SnapshotKeep: cfg.SnapshotKeep,
	}); err != nil {
		pools.Close()
		return config.Config{}, nil, fmt.Errorf("数据库迁移失败: %w", err)
	}
	return cfg, pools, nil
}

func runInitUser(args []string) error {
	fs := flag.NewFlagSet("init-user", flag.ExitOnError)
	// 用户名默认 admin，与页面设置、环境变量引导保持一致。
	// 不传就建 admin：三个入口在用户看来是同一件事，行为不该有差异，
	// 否则「按文档加了个 -username」和「忘了加」会得到两个不同的账号。
	username := fs.String("username", auth.DefaultUsername, "使用者名，默认 "+auth.DefaultUsername)
	password := fs.String("password", "", "密码，留空则从环境变量 TODOLIST_PASSWORD 读取")
	timeZone := fs.String("timezone", "", "时区，覆盖配置")
	if err := fs.Parse(args); err != nil {
		return err
	}

	*username = strings.TrimSpace(*username)
	if *username == "" {
		// 显式传空串（`-username ""`）也按默认值处理，与不传同义。
		*username = auth.DefaultUsername
	}
	if *password == "" {
		*password = os.Getenv("TODOLIST_PASSWORD")
	}
	if len(*password) < auth.MinPasswordLen {
		return fmt.Errorf("密码至少 %d 位（可通过 -password 或 TODOLIST_PASSWORD 提供）", auth.MinPasswordLen)
	}

	cfg, pools, err := bootstrap()
	if err != nil {
		return err
	}
	defer pools.Close()

	if *timeZone == "" {
		*timeZone = cfg.TimeZone
	}

	// 直接复用 auth.Service.Setup，不再在这里另写一遍建号逻辑。
	//
	// 三个入口（页面、env、本命令）在用户看来是同一件事，实现必须只有
	// 一份：之前这里手写了一套 INSERT（账号 + 收件箱 + 偏好），与
	// Service.Setup 各维护一份，加字段时忘了一边就会出现「命令建的号
	// 少了某个初始化项」这种只在特定路径下才暴露的缺陷。
	//
	// 它顺带把「只允许建一次」的判断也统一了——这里原来自己查 count，
	// 现在由 Service.Setup 在事务内查，行为一致。
	svc := auth.NewService(pools, auth.Options{})
	res, err := svc.Setup(context.Background(), auth.SetupInput{
		Username:  *username,
		Password:  *password,
		TimeZone:  *timeZone,
		UserAgent: "init-user (CLI)",
	})
	if err != nil {
		if errors.Is(err, auth.ErrSetupClosed) {
			return apierr.New(apierr.VersionConflict, "已存在使用者账号。修改密码请用 reset-password")
		}
		if errors.Is(err, auth.ErrPasswordTooShort) {
			return fmt.Errorf("密码至少 %d 位", auth.MinPasswordLen)
		}
		return err
	}

	fmt.Printf("已初始化使用者 %q（时区 %s）\n", res.Username, *timeZone)
	return nil
}

func runResetPassword(args []string) error {
	fs := flag.NewFlagSet("reset-password", flag.ExitOnError)
	username := fs.String("username", "", "使用者名，留空则取唯一账号")
	password := fs.String("password", "", "新密码，留空则从 TODOLIST_PASSWORD 读取")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *password == "" {
		*password = os.Getenv("TODOLIST_PASSWORD")
	}
	if len(*password) < auth.MinPasswordLen {
		return fmt.Errorf("密码至少 %d 位（可通过 -password 或 TODOLIST_PASSWORD 提供）", auth.MinPasswordLen)
	}

	_, pools, err := bootstrap()
	if err != nil {
		return err
	}
	defer pools.Close()

	// 用 auth 包的实现，不再本地复制一份 argon2 参数。
	// 两处各写一份的话，将来调参数（内存/迭代）只改一边，
	// 就会造出「命令建的号能登录、页面建的号也能登录，但强度不同」
	// 这种没人会去核对的差异。
	hash, err := auth.HashPassword(*password)
	if err != nil {
		return err
	}

	write := pools.Write()
	tx, err := write.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()

	now := time.Now().UTC().Format(time.RFC3339)
	var res = struct {
		id       int64
		username string
	}{}

	row := tx.QueryRow(`SELECT id, username FROM users ORDER BY id LIMIT 1`)
	if err := row.Scan(&res.id, &res.username); err != nil {
		return errors.New("尚无使用者账号，请先运行 init-user")
	}
	if *username != "" && *username != res.username {
		return fmt.Errorf("使用者 %q 不存在", *username)
	}

	if _, err := tx.Exec(`UPDATE users SET password_hash = ?, updated_at = ? WHERE id = ?`, hash, now, res.id); err != nil {
		return err
	}
	// 重置密码必须撤销所有既有会话。
	if _, err := tx.Exec(`UPDATE sessions SET revoked_at = ? WHERE user_id = ? AND revoked_at IS NULL`, now, res.id); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return err
	}

	fmt.Printf("已重置 %q 的密码，并撤销全部会话\n", res.username)
	return nil
}
