package notify

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/dreamstation625/ToDoListCloud/internal/apierr"
	"github.com/dreamstation625/ToDoListCloud/internal/idgen"
)

// Pools 是数据库连接池。
type Pools interface {
	Write() *sql.DB
	Read() *sql.DB
}

// InAppSink 把通知写进 notifications 表，供通知中心展示。
//
// 它永远可用，也不需要任何配置。这不是偷懒：站内通知是唯一一个
// 「一定能送达」的渠道，用户在外面接的所有 webhook 都可能挂掉，
// 而站内记录是最后一道兜底。把它做成可删除的渠道会让用户
// 在断网时既收不到推送、也查不到历史。
type InAppSink struct {
	pools Pools
}

// NewInAppSink 构造站内通知渠道。
func NewInAppSink(pools Pools) *InAppSink { return &InAppSink{pools: pools} }

// Channel 返回渠道标识。
func (s *InAppSink) Channel() Channel { return ChannelInApp }

// Configured 永远为真。
func (s *InAppSink) Configured() bool { return true }

// Send 写入一条通知记录。
func (s *InAppSink) Send(ctx context.Context, msg Message) (Result, error) {
	ts := time.Now().UTC().Format(time.RFC3339)
	jobID, _ := ctx.Value(ctxKeyJobID{}).(string)
	_, err := s.pools.Write().Exec(`INSERT INTO notifications
		(id, title, body, resource_type, resource_id, job_id, channel, created_at)
		VALUES (?,?,?,?,?,?,?,?)`,
		idgen.New(), msg.Title, msg.Body,
		nullIfEmpty(msg.ResourceType), nullIfEmpty(msg.ResourceID),
		nullIfEmpty(jobID), string(ChannelInApp), ts)
	if err != nil {
		// 写库失败通常是磁盘问题，值得重试。
		return Result{Retryable: true, Detail: "写入通知失败: " + err.Error()}, nil
	}
	return Result{}, nil
}

// ctxKeyJobID 让调度器把作业编号传进来，通知记录才能指回是哪次投递发的。
type ctxKeyJobID struct{}

// WithJobID 把作业编号放进 context。
//
// 用 context 而不是给 Message 加字段：作业编号是「投递的元数据」，
// 每个渠道都应该能拿到它（用于失败的归因），但它不属于「通知的内容」。
// 放进 Message 会让所有渠道都得携带一个大部分用不上的字段。
func WithJobID(ctx context.Context, jobID string) context.Context {
	return context.WithValue(ctx, ctxKeyJobID{}, jobID)
}

// ---- 通知中心 ----

// Notification 是通知中心里的一条记录。
type Notification struct {
	ID           string `json:"id"`
	Title        string `json:"title"`
	Body         string `json:"body"`
	ResourceType string `json:"resourceType,omitempty"`
	ResourceID   string `json:"resourceId,omitempty"`
	Channel      string `json:"channel,omitempty"`
	JobID        string `json:"jobId,omitempty"`
	ReadAt       string `json:"readAt,omitempty"`
	Read         bool   `json:"read"`
	CreatedAt    string `json:"createdAt"`
}

// NotificationStore 读写通知中心。
type NotificationStore struct{ pools Pools }

// NewNotificationStore 构造通知存储。
func NewNotificationStore(pools Pools) *NotificationStore {
	return &NotificationStore{pools: pools}
}

// NotificationFilter 是通知列表的筛选条件。
type NotificationFilter struct {
	// UnreadOnly 只返回未读。
	UnreadOnly bool
	// Limit 上限，缺省 50，最大 200。
	Limit int
	// BeforeID 游标：返回创建时间早于该条通知的记录。
	BeforeID string
}

// List 列出通知，未读优先、时间倒序。
//
// 未读优先而不是纯时间倒序：通知中心的用途是「看看有什么还没处理」，
// 纯倒序会让一条读过五次的老通知压在一条新提醒上面。
func (s *NotificationStore) List(f NotificationFilter) ([]Notification, error) {
	if f.Limit <= 0 || f.Limit > 200 {
		f.Limit = 50
	}

	// 游标用的是「创建时间 + id」。只按 id 不行——id 是随机的，
	// 与时间无序；只按时间不行——同一秒内的多条会翻页重复。
	var cursorCreated, cursorID string
	if f.BeforeID != "" {
		err := s.pools.Read().QueryRow(
			`SELECT created_at FROM notifications WHERE id = ?`, f.BeforeID).
			Scan(&cursorCreated)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return nil, fmt.Errorf("解析游标: %w", err)
		}
		cursorID = f.BeforeID
	}

	q := `SELECT id, title, body, IFNULL(resource_type,''), IFNULL(resource_id,''),
	             IFNULL(channel,''), IFNULL(job_id,''), IFNULL(read_at,''), created_at
	      FROM notifications`
	var args []any
	var where []string
	if f.UnreadOnly {
		where = append(where, "read_at IS NULL")
	}
	if cursorCreated != "" {
		where = append(where, "(created_at < ? OR (created_at = ? AND id < ?))")
		args = append(args, cursorCreated, cursorCreated, cursorID)
	}
	if len(where) > 0 {
		q += " WHERE " + joinAnd(where)
	}
	// 未读优先 + 时间倒序。NULL 排在最前（未读），这是 SQLite 的
	// ASC 默认；配合 read_at 只存非空时间戳，语义正好。
	q += " ORDER BY (read_at IS NULL) DESC, created_at DESC, id DESC LIMIT ?"
	args = append(args, f.Limit)

	rows, err := s.pools.Read().Query(q, args...)
	if err != nil {
		return nil, fmt.Errorf("查询通知: %w", err)
	}
	defer rows.Close()

	out := []Notification{}
	for rows.Next() {
		var n Notification
		if err := rows.Scan(&n.ID, &n.Title, &n.Body, &n.ResourceType,
			&n.ResourceID, &n.Channel, &n.JobID, &n.ReadAt, &n.CreatedAt); err != nil {
			return nil, fmt.Errorf("读取通知: %w", err)
		}
		n.Read = n.ReadAt != ""
		out = append(out, n)
	}
	return out, rows.Err()
}

// UnreadCount 返回未读数。供界面上的小红点。
func (s *NotificationStore) UnreadCount() (int, error) {
	var n int
	err := s.pools.Read().QueryRow(
		`SELECT COUNT(*) FROM notifications WHERE read_at IS NULL`).Scan(&n)
	if err != nil {
		return 0, fmt.Errorf("统计未读: %w", err)
	}
	return n, nil
}

// MarkRead 把一条通知标为已读。
//
// 已读是幂等的：重复标已读不该报错，也不该刷新时间戳——
// 否则「第一次读到的时间」这个信息就被覆盖了。
func (s *NotificationStore) MarkRead(id string) (Notification, error) {
	res, err := s.pools.Write().Exec(
		`UPDATE notifications SET read_at = ? WHERE id = ? AND read_at IS NULL`,
		time.Now().UTC().Format(time.RFC3339), id)
	if err != nil {
		return Notification{}, fmt.Errorf("标记已读: %w", err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		// 零行有两种可能：不存在，或已经读过了。区分开。
		var exists int
		err := s.pools.Read().QueryRow(`SELECT 1 FROM notifications WHERE id = ?`, id).
			Scan(&exists)
		if errors.Is(err, sql.ErrNoRows) {
			return Notification{}, apierr.New(apierr.NotFound, "通知不存在")
		}
	}
	return s.get(id)
}

// MarkAllRead 把所有未读标为已读，返回影响条数。
func (s *NotificationStore) MarkAllRead() (int, error) {
	res, err := s.pools.Write().Exec(
		`UPDATE notifications SET read_at = ? WHERE read_at IS NULL`,
		time.Now().UTC().Format(time.RFC3339))
	if err != nil {
		return 0, fmt.Errorf("全部标记已读: %w", err)
	}
	n, _ := res.RowsAffected()
	return int(n), nil
}

func (s *NotificationStore) get(id string) (Notification, error) {
	var n Notification
	err := s.pools.Read().QueryRow(`SELECT
			id, title, body, IFNULL(resource_type,''), IFNULL(resource_id,''),
			IFNULL(channel,''), IFNULL(job_id,''), IFNULL(read_at,''), created_at
		FROM notifications WHERE id = ?`, id).
		Scan(&n.ID, &n.Title, &n.Body, &n.ResourceType, &n.ResourceID,
			&n.Channel, &n.JobID, &n.ReadAt, &n.CreatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return Notification{}, apierr.New(apierr.NotFound, "通知不存在")
	}
	if err != nil {
		return Notification{}, fmt.Errorf("查询通知: %w", err)
	}
	n.Read = n.ReadAt != ""
	return n, nil
}

// ---- 渠道配置 ----

// ChannelConfig 是一条渠道配置。
//
// Config 是各渠道自己的字段集合，用 map 而不是固定结构：
// 六个渠道的字段交集只有「凭据」，拆成联合结构会让每个渠道
// 都要判一遍「哪些字段对我有意义」。
type ChannelConfig struct {
	ID      string            `json:"id"`
	Kind    Channel           `json:"kind"`
	Name    string            `json:"name"`
	Config  map[string]string `json:"config"`
	Enabled bool              `json:"enabled"`
	Version int               `json:"version"`
	// LastTestedAt / LastTestOK / LastTestError 是最近一次测试投递的结果。
	LastTestedAt string `json:"lastTestedAt,omitempty"`
	LastTestOK   *bool  `json:"lastTestOk,omitempty"`
	LastTestErr  string `json:"lastTestError,omitempty"`
	CreatedAt    string `json:"createdAt"`
	UpdatedAt    string `json:"updatedAt"`
}

// 渠道配置里不允许出现的字段名。
//
// 之所以要拦：config 是自由 map，用户（或导入的备份）可能塞进
// 任意键。允许把 id/kind 这类元信息混进 config，会让「配置里有什么」
// 出现两处真实来源，之后每次读都得决定信哪个。
var reservedConfigKeys = map[string]bool{
	"id": true, "kind": true, "name": true,
	"enabled": true, "version": true,
}

// ChannelInput 是新建与修改渠道配置的入参。
type ChannelInput struct {
	Kind    Channel
	Name    string
	Config  map[string]string
	Enabled *bool
}

// ChannelStore 读写渠道配置。
type ChannelStore struct{ pools Pools }

// NewChannelStore 构造渠道存储。
func NewChannelStore(pools Pools) *ChannelStore { return &ChannelStore{pools: pools} }

// Create 新建渠道配置。
func (s *ChannelStore) Create(in ChannelInput) (ChannelConfig, error) {
	if err := validateChannelInput(in); err != nil {
		return ChannelConfig{}, err
	}
	id := idgen.New()
	ts := time.Now().UTC().Format(time.RFC3339)
	cfg, err := json.Marshal(in.Config)
	if err != nil {
		return ChannelConfig{}, fmt.Errorf("序列化配置: %w", err)
	}
	enabled := 1
	if in.Enabled != nil && !*in.Enabled {
		enabled = 0
	}
	name := in.Name
	if name == "" {
		name = defaultChannelName(in.Kind)
	}

	if _, err := s.pools.Write().Exec(`INSERT INTO notification_channels
		(id, kind, name, config, enabled, version, created_at, updated_at)
		VALUES (?,?,?,?,?,1,?,?)`,
		id, string(in.Kind), name, string(cfg), enabled, ts, ts); err != nil {
		return ChannelConfig{}, fmt.Errorf("写入渠道: %w", err)
	}
	return s.Get(id)
}

// Update 修改渠道配置，完整替换语义。
func (s *ChannelStore) Update(id string, in ChannelInput, version int) (ChannelConfig, error) {
	if err := validateChannelInput(in); err != nil {
		return ChannelConfig{}, err
	}
	cfg, err := json.Marshal(in.Config)
	if err != nil {
		return ChannelConfig{}, fmt.Errorf("序列化配置: %w", err)
	}
	enabled := 1
	if in.Enabled != nil && !*in.Enabled {
		enabled = 0
	}
	name := in.Name
	if name == "" {
		name = defaultChannelName(in.Kind)
	}

	res, err := s.pools.Write().Exec(`UPDATE notification_channels SET
			kind = ?, name = ?, config = ?, enabled = ?, version = version + 1,
			last_tested_at = NULL, last_test_ok = NULL, last_test_error = NULL,
			updated_at = ?
		WHERE id = ? AND version = ?`,
		string(in.Kind), name, string(cfg), enabled,
		time.Now().UTC().Format(time.RFC3339), id, version)
	if err != nil {
		return ChannelConfig{}, fmt.Errorf("更新渠道: %w", err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ChannelConfig{}, s.missErr(id)
	}
	// 配置变了，「上次测试成功」这个结论就失效了，必须清掉——
	// 否则界面上会出现「测试通过 ✓」但实际凭据已经换成错的。
	return s.Get(id)
}

// Delete 删除渠道配置。
//
// 删掉渠道后，引用了它的提醒规则不会自动改：规则里的渠道名还在，
// 投递时会被判成「渠道未配置」。这是有意的——静默改规则会让用户
// 在别处看到渠道列表莫名少了一项。
func (s *ChannelStore) Delete(id string, version int) error {
	res, err := s.pools.Write().Exec(
		`DELETE FROM notification_channels WHERE id = ? AND version = ?`, id, version)
	if err != nil {
		return fmt.Errorf("删除渠道: %w", err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return s.missErr(id)
	}
	return nil
}

// Get 读一条渠道配置。
func (s *ChannelStore) Get(id string) (ChannelConfig, error) {
	c, err := scanChannel(s.pools.Read().QueryRow(channelSelect+` WHERE id = ?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return ChannelConfig{}, apierr.New(apierr.NotFound, "渠道配置不存在")
	}
	if err != nil {
		return ChannelConfig{}, err
	}
	return c, nil
}

// List 列出全部渠道配置。
func (s *ChannelStore) List() ([]ChannelConfig, error) {
	rows, err := s.pools.Read().Query(channelSelect + ` ORDER BY created_at, id`)
	if err != nil {
		return nil, fmt.Errorf("查询渠道: %w", err)
	}
	defer rows.Close()

	out := []ChannelConfig{}
	for rows.Next() {
		c, err := scanChannel(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

// EnabledByKind 返回某类渠道中启用的配置。
//
// 同类渠道可以配多条（两个钉钉群、两个邮箱），投递时全部发。
// 返回全部而不是第一条：「这事要通知到我和同事两个人」是常见需求，
// 只发第一条会让人以为第二个没配好。
func (s *ChannelStore) EnabledByKind(kind Channel) ([]ChannelConfig, error) {
	all, err := s.List()
	if err != nil {
		return nil, err
	}
	out := []ChannelConfig{}
	for _, c := range all {
		if c.Kind == kind && c.Enabled {
			out = append(out, c)
		}
	}
	return out, nil
}

// RecordTest 记录一次测试投递的结果。
func (s *ChannelStore) RecordTest(id string, ok bool, reason string) error {
	ts := time.Now().UTC().Format(time.RFC3339)
	okVal := 0
	if ok {
		okVal = 1
	}
	_, err := s.pools.Write().Exec(`UPDATE notification_channels
		SET last_tested_at = ?, last_test_ok = ?, last_test_error = ?, updated_at = ?
		WHERE id = ?`, ts, okVal, nullIfEmpty(reason), ts, id)
	if err != nil {
		return fmt.Errorf("记录测试结果: %w", err)
	}
	return nil
}

func (s *ChannelStore) missErr(id string) error {
	var cur int
	err := s.pools.Read().QueryRow(
		`SELECT version FROM notification_channels WHERE id = ?`, id).Scan(&cur)
	if errors.Is(err, sql.ErrNoRows) {
		return apierr.New(apierr.NotFound, "渠道配置不存在")
	}
	return apierr.New(apierr.VersionConflict,
		fmt.Sprintf("渠道配置已被修改，当前版本 %d", cur))
}

const channelSelect = `SELECT
	id, kind, name, config, enabled, version,
	IFNULL(last_tested_at,''), last_test_ok, IFNULL(last_test_error,''),
	created_at, updated_at
	FROM notification_channels`

// scanner 让 scanChannel 同时适配 *sql.Row 与 *sql.Rows。
type scanner interface {
	Scan(dest ...any) error
}

func scanChannel(s scanner) (ChannelConfig, error) {
	var c ChannelConfig
	var kind, cfg string
	var enabled int
	var lastOK sql.NullInt64
	if err := s.Scan(&c.ID, &kind, &c.Name, &cfg, &enabled, &c.Version,
		&c.LastTestedAt, &lastOK, &c.LastTestErr, &c.CreatedAt, &c.UpdatedAt); err != nil {
		return ChannelConfig{}, err
	}
	c.Kind = Channel(kind)
	c.Enabled = enabled == 1
	c.Config = map[string]string{}
	if cfg != "" {
		_ = json.Unmarshal([]byte(cfg), &c.Config)
	}
	if lastOK.Valid {
		v := lastOK.Int64 == 1
		c.LastTestOK = &v
	}
	return c, nil
}

// validateChannelInput 校验渠道配置。
func validateChannelInput(in ChannelInput) error {
	switch in.Kind {
	case ChannelEmail, ChannelDingTalk, ChannelFeishu, ChannelWebhook:
	case ChannelInApp, ChannelWebPush:
		// 站内与 Web Push 不走配置表：前者的存储就是 notifications 表，
		// 后者靠设备订阅，没有「服务器端凭据」可填。
		return apierr.New(apierr.InvalidArgument,
			"站内通知与浏览器推送不需要配置，无法作为渠道配置创建").
			WithFields(map[string]string{"kind": "应为 email、dingtalk、feishu 或 webhook"})
	default:
		return apierr.New(apierr.InvalidArgument, "不支持的渠道类型: "+string(in.Kind)).
			WithFields(map[string]string{"kind": "取值不在允许范围内"})
	}

	for k := range in.Config {
		if reservedConfigKeys[k] {
			return apierr.New(apierr.InvalidArgument,
				"配置项 "+k+" 是保留字，不能自定义").
				WithFields(map[string]string{"config": "含保留字段 " + k})
		}
	}

	// 按渠道校验必填项。放在这里而不是各 Sink 里：创建时就该报错，
	// 而不是等到第一条提醒真的该发了才发现「地址没填」。
	switch in.Kind {
	case ChannelEmail:
		for _, k := range []string{"host", "from", "to"} {
			if strings.TrimSpace(in.Config[k]) == "" {
				return apierr.New(apierr.ChannelCredentialsMissing,
					"邮件渠道缺少配置项 "+k).
					WithFields(map[string]string{"config." + k: "必填"})
			}
		}
	case ChannelDingTalk, ChannelFeishu, ChannelWebhook:
		if strings.TrimSpace(in.Config["url"]) == "" {
			return apierr.New(apierr.ChannelCredentialsMissing,
				"缺少 webhook 地址").
				WithFields(map[string]string{"config.url": "必填"})
		}
		if !strings.HasPrefix(strings.ToLower(in.Config["url"]), "http") {
			return apierr.New(apierr.InvalidArgument,
				"webhook 地址必须以 http:// 或 https:// 开头").
				WithFields(map[string]string{"config.url": "URL 格式无效"})
		}
	}
	return nil
}

// defaultChannelName 给没起名字的渠道一个可读名称。
func defaultChannelName(k Channel) string {
	switch k {
	case ChannelEmail:
		return "邮件"
	case ChannelDingTalk:
		return "钉钉机器人"
	case ChannelFeishu:
		return "飞书机器人"
	case ChannelWebhook:
		return "Webhook"
	case ChannelWebPush:
		return "浏览器推送"
	default:
		return "站内通知"
	}
}

func nullIfEmpty(s string) any {
	if s == "" {
		return nil
	}
	return s
}

// joinAnd 拼 WHERE 子句。
func joinAnd(parts []string) string {
	out := ""
	for i, p := range parts {
		if i > 0 {
			out += " AND "
		}
		out += p
	}
	return out
}
