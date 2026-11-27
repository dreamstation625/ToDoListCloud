package main

import (
	"crypto/rand"
	"encoding/base64"
	"errors"
	"flag"
	"fmt"
	"os"
	"strings"
	"time"

	"golang.org/x/crypto/argon2"

	"github.com/dreamstation625/ToDoListCloud/internal/apierr"
	"github.com/dreamstation625/ToDoListCloud/internal/config"
	"github.com/dreamstation625/ToDoListCloud/internal/db"
)

// hashPassword 用 Argon2id 派生密码哈希，格式为
// $argon2id$v=19$m=<KB>,t=<迭代>,p=<并行>$<salt>$<hash>
func hashPassword(password string) (string, error) {
	const (
		memoryKiB  = 64 * 1024
		iterations = 3
		threads    = 2
		keyLen     = 32
	)
	salt := make([]byte, 16)
	if _, err := rand.Read(salt); err != nil {
		return "", err
	}
	key := argon2.IDKey([]byte(password), salt, iterations, memoryKiB, threads, keyLen)
	return fmt.Sprintf("$argon2id$v=%d$m=%d,t=%d,p=%d$%s$%s",
		argon2.Version, memoryKiB, iterations, threads,
		base64.RawStdEncoding.EncodeToString(salt),
		base64.RawStdEncoding.EncodeToString(key)), nil
}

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
		DBPath:      cfg.DBPath(),
		SnapshotDir: cfg.SnapshotDir(),
		AppVersion:  version,
	}); err != nil {
		pools.Close()
		return config.Config{}, nil, fmt.Errorf("数据库迁移失败: %w", err)
	}
	return cfg, pools, nil
}

func runInitUser(args []string) error {
	fs := flag.NewFlagSet("init-user", flag.ExitOnError)
	username := fs.String("username", "", "使用者名")
	password := fs.String("password", "", "密码，留空则从环境变量 TODOLIST_PASSWORD 读取")
	timeZone := fs.String("timezone", "", "时区，覆盖配置")
	if err := fs.Parse(args); err != nil {
		return err
	}

	if *username == "" {
		return errors.New("必须指定 -username")
	}
	if *password == "" {
		*password = os.Getenv("TODOLIST_PASSWORD")
	}
	if len(*password) < 10 {
		return errors.New("密码至少 10 位（可通过 -password 或 TODOLIST_PASSWORD 提供）")
	}

	cfg, pools, err := bootstrap()
	if err != nil {
		return err
	}
	defer pools.Close()

	if *timeZone == "" {
		*timeZone = cfg.TimeZone
	}

	hash, err := hashPassword(*password)
	if err != nil {
		return fmt.Errorf("生成密码哈希: %w", err)
	}

	write := pools.Write()
	tx, err := write.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()

	var exists int
	if err := tx.QueryRow(`SELECT count(*) FROM users`).Scan(&exists); err != nil {
		return err
	}
	if exists > 0 {
		return apierr.New(apierr.VersionConflict, "已存在使用者账号。修改密码请用 reset-password")
	}

	now := time.Now().UTC().Format(time.RFC3339)
	if _, err := tx.Exec(`INSERT INTO users(username, password_hash, created_at, updated_at) VALUES (?,?,?,?)`,
		*username, hash, now, now); err != nil {
		return fmt.Errorf("写入使用者: %w", err)
	}
	var userID int64
	if err := tx.QueryRow(`SELECT id FROM users WHERE username = ?`, *username).Scan(&userID); err != nil {
		return err
	}

	// 收件箱是系统项目，随账号一起建立。
	inboxID, err := newID()
	if err != nil {
		return err
	}
	if _, err := tx.Exec(`INSERT INTO projects(id, parent_id, name, is_inbox, sort_order, created_at, updated_at)
		VALUES (?, NULL, '收件箱', 1, 0, ?, ?)`, inboxID, now, now); err != nil {
		return fmt.Errorf("创建收件箱: %w", err)
	}

	if _, err := tx.Exec(`INSERT INTO preferences(user_id, time_zone, updated_at) VALUES (?,?,?)`,
		userID, *timeZone, now); err != nil {
		return fmt.Errorf("写入偏好: %w", err)
	}

	if err := tx.Commit(); err != nil {
		return err
	}

	fmt.Printf("已初始化使用者 %q（时区 %s），收件箱 ID %s\n", *username, *timeZone, inboxID)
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
	if len(*password) < 10 {
		return errors.New("密码至少 10 位（可通过 -password 或 TODOLIST_PASSWORD 提供）")
	}

	_, pools, err := bootstrap()
	if err != nil {
		return err
	}
	defer pools.Close()

	hash, err := hashPassword(*password)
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

// newID 生成 16 字节随机标识的 base32 形式，作为资源主键。
func newID() (string, error) {
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return strings.ToLower(base64.RawURLEncoding.EncodeToString(b)), nil
}