package reminder

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/dreamstation625/ToDoListCloud/internal/apierr"
	"github.com/dreamstation625/ToDoListCloud/internal/idgen"
)

// Pools 是数据库连接池，与其它领域包保持同一种形状。
type Pools interface {
	Write() *sql.DB
	Read() *sql.DB
}

// JobState 是作业的生命周期状态。
type JobState string

const (
	// JobPending 等待发送（含等待重试）。
	JobPending JobState = "pending"
	// JobSending 已被某个调度器取走，正在发。
	//
	// 单独一个状态是为了处理「进程在发送途中被杀」：作业会永远停在
	// sending，既不会被重发也不会被回收。调度器必须能按 updated_at
	// 超时把它退回 pending，否则一次崩溃就永久丢一条提醒。
	JobSending JobState = "sending"
	JobSent    JobState = "sent"
	JobFailed  JobState = "failed"
	// JobCanceled 因为改期、完成、取消或规则变更而失效。
	// 与 failed 分开：取消不是失败，不该出现在「发送失败」的列表里。
	JobCanceled JobState = "canceled"
)

// Store 是提醒规则与作业的持久化。
type Store struct{ pools Pools }

// NewStore 构造提醒存储。
func NewStore(pools Pools) *Store { return &Store{pools: pools} }

func now() string { return time.Now().UTC().Format(time.RFC3339) }

// ---- 规则读写 ----

// Create 新建一条提醒规则，并立即为它生成作业。
//
// 生成作业放在同一个调用里而不是等调度循环：用户刚设完提醒就重启进程，
// 也不能丢掉这条提醒。规则与作业的一致性因此交给调用方的事务语义，
// 而不是靠「调度器稍后会发现它」这种隐含假设。
func (s *Store) Create(in Input, res Resource) (Rule, error) {
	norm, err := normalize(in)
	if err != nil {
		return Rule{}, err
	}

	id := idgen.New()
	ts := now()
	channels, err := json.Marshal(norm.Channels)
	if err != nil {
		return Rule{}, fmt.Errorf("序列化渠道: %w", err)
	}

	tx, err := s.pools.Write().Begin()
	if err != nil {
		return Rule{}, fmt.Errorf("开启事务: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	enabled := 1
	if norm.Enabled != nil && !*norm.Enabled {
		enabled = 0
	}
	offset := any(nil)
	if norm.OffsetMinutes != nil {
		offset = *norm.OffsetMinutes
	}
	projectID := any(nil)
	if norm.ProjectID != "" {
		projectID = norm.ProjectID
	}

	if _, err := tx.Exec(`INSERT INTO reminders
		(id, resource_type, resource_id, project_id, trigger_kind, offset_minutes,
		 at_local, channels, enabled, version, created_at, updated_at)
		VALUES (?,?,?,?,?,?,?,?,?,1,?,?)`,
		id, string(norm.ResourceType), norm.ResourceID, projectID,
		string(norm.TriggerKind), offset, norm.AtLocal, string(channels), enabled, ts, ts,
	); err != nil {
		return Rule{}, fmt.Errorf("写入提醒: %w", err)
	}

	r := Rule{
		ID:            id,
		ResourceType:  norm.ResourceType,
		ResourceID:    norm.ResourceID,
		ProjectID:     norm.ProjectID,
		TriggerKind:   norm.TriggerKind,
		OffsetMinutes: norm.OffsetMinutes,
		AtLocal:       norm.AtLocal,
		Channels:      norm.Channels,
		Enabled:       enabled == 1,
		Version:       1,
		CreatedAt:     ts,
		UpdatedAt:     ts,
	}

	// 规则建好后立刻排作业。排不出来不算失败：任务可能还没排期，
	// 那是正常状态，规则先存着，等排期填上再生成。
	if err := enqueueInTx(tx, r, res); err != nil {
		return Rule{}, err
	}

	if err := tx.Commit(); err != nil {
		return Rule{}, fmt.Errorf("提交事务: %w", err)
	}
	return r, nil
}

// Update 修改规则。
//
// 版本不符返回 409，与项目里其它实体一致。修改会**作废旧作业并重排**：
// 改了提前量的规则若让旧作业继续存在，用户会收到按旧规则计算的通知，
// 而界面上显示的是新规则——这种不一致极难排查。
func (s *Store) Update(id string, in Input, version int, res Resource) (Rule, error) {
	norm, err := normalize(in)
	if err != nil {
		return Rule{}, err
	}

	tx, err := s.pools.Write().Begin()
	if err != nil {
		return Rule{}, fmt.Errorf("开启事务: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	var curVersion int
	err = tx.QueryRow(`SELECT version FROM reminders WHERE id = ?`, id).Scan(&curVersion)
	if errors.Is(err, sql.ErrNoRows) {
		return Rule{}, apierr.New(apierr.NotFound, "提醒不存在")
	}
	if err != nil {
		return Rule{}, fmt.Errorf("查询提醒: %w", err)
	}
	if curVersion != version {
		return Rule{}, apierr.New(apierr.VersionConflict,
			fmt.Sprintf("提醒已被修改，当前版本 %d", curVersion))
	}

	channels, err := json.Marshal(norm.Channels)
	if err != nil {
		return Rule{}, fmt.Errorf("序列化渠道: %w", err)
	}
	enabled := 1
	if norm.Enabled != nil && !*norm.Enabled {
		enabled = 0
	}
	offset := any(nil)
	if norm.OffsetMinutes != nil {
		offset = *norm.OffsetMinutes
	}

	ts := now()
	if _, err := tx.Exec(`UPDATE reminders SET
			trigger_kind = ?, offset_minutes = ?, at_local = ?, channels = ?,
			enabled = ?, version = version + 1, updated_at = ?
		WHERE id = ?`,
		string(norm.TriggerKind), offset, norm.AtLocal, string(channels),
		enabled, ts, id,
	); err != nil {
		return Rule{}, fmt.Errorf("更新提醒: %w", err)
	}

	// 旧作业整个作废。不按渠道做智能匹配——「哪些渠道变了就只重排哪些」
	// 看着省事，但一个渠道的触发时刻也可能因为 offset 变化而改变，
	// 判断条件会立刻复杂到需要自己的测试。全量重排是最不容易错的。
	if _, err := tx.Exec(`UPDATE reminder_jobs
			SET state = 'canceled', updated_at = ?
		WHERE reminder_id = ? AND state IN ('pending','sending')`, ts, id); err != nil {
		return Rule{}, fmt.Errorf("作废旧作业: %w", err)
	}

	r, err := getRuleInTx(tx, id)
	if err != nil {
		return Rule{}, err
	}
	if err := enqueueInTx(tx, r, res); err != nil {
		return Rule{}, err
	}
	if err := tx.Commit(); err != nil {
		return Rule{}, fmt.Errorf("提交事务: %w", err)
	}
	return r, nil
}

// Delete 删除规则。它的作业跟着级联删除（外键 ON DELETE CASCADE）。
func (s *Store) Delete(id string, version int) error {
	res, err := s.pools.Write().Exec(
		`DELETE FROM reminders WHERE id = ? AND version = ?`, id, version)
	if err != nil {
		return fmt.Errorf("删除提醒: %w", err)
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		// 零行有两种可能：不存在，或版本不符。分清楚，否则用户
		// 在另一台设备改过之后点删除只会看到「不存在」。
		var cur int
		err := s.pools.Read().QueryRow(`SELECT version FROM reminders WHERE id = ?`, id).Scan(&cur)
		if errors.Is(err, sql.ErrNoRows) {
			return apierr.New(apierr.NotFound, "提醒不存在")
		}
		return apierr.New(apierr.VersionConflict,
			fmt.Sprintf("提醒已被修改，当前版本 %d", cur))
	}
	return nil
}

// Get 读取一条规则。
func (s *Store) Get(id string) (Rule, error) {
	r, err := getRuleInTx(s.pools.Read(), id)
	if errors.Is(err, sql.ErrNoRows) {
		return Rule{}, apierr.New(apierr.NotFound, "提醒不存在")
	}
	return r, err
}

// List 列出某个资源的全部提醒。
//
// 空结果返回 []Rule{} 而不是 nil：序列化成 null 会让前端的
// 「有没有提醒」判断从「长度为 0」变成「为 null」两个分支。
func (s *Store) List(resType ResourceType, resID string) ([]Rule, error) {
	rows, err := s.pools.Read().Query(`SELECT
			id, resource_type, resource_id, IFNULL(project_id,''), trigger_kind,
			offset_minutes, IFNULL(at_local,''), channels, enabled,
			IFNULL(snoozed_until,''), version, created_at, updated_at
		FROM reminders
		WHERE resource_type = ? AND resource_id = ?
		ORDER BY created_at, id`, string(resType), resID)
	if err != nil {
		return nil, fmt.Errorf("查询提醒: %w", err)
	}
	defer rows.Close()

	out := []Rule{}
	for rows.Next() {
		r, err := scanRule(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// ListAll 列出全部提醒，供调度器与后台重排使用。
func (s *Store) ListAll() ([]Rule, error) {
	rows, err := s.pools.Read().Query(`SELECT
			id, resource_type, resource_id, IFNULL(project_id,''), trigger_kind,
			offset_minutes, IFNULL(at_local,''), channels, enabled,
			IFNULL(snoozed_until,''), version, created_at, updated_at
		FROM reminders ORDER BY created_at, id`)
	if err != nil {
		return nil, fmt.Errorf("查询提醒: %w", err)
	}
	defer rows.Close()

	out := []Rule{}
	for rows.Next() {
		r, err := scanRule(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// Snooze 把一条提醒临时忽略到指定时刻。
//
// 这是「这次先别吵我」的动作，不是修改规则：它不动 version，
// 因为两台设备先后点「延后」不该互相冲突。
func (s *Store) Snooze(id string, until string) (Rule, error) {
	if until != "" {
		t, err := time.Parse(time.RFC3339, until)
		if err != nil {
			return Rule{}, apierr.New(apierr.InvalidArgument,
				"snoozedUntil 应为 RFC 3339 时间戳")
		}
		until = t.UTC().Format(time.RFC3339)
	}
	res, err := s.pools.Write().Exec(
		`UPDATE reminders SET snoozed_until = ?, updated_at = ? WHERE id = ?`,
		nullIfEmpty(until), now(), id)
	if err != nil {
		return Rule{}, fmt.Errorf("延后提醒: %w", err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return Rule{}, apierr.New(apierr.NotFound, "提醒不存在")
	}
	// 延后期间的作业要一并推后，否则「延后了还是响」。
	if until != "" {
		if _, err := s.pools.Write().Exec(
			`UPDATE reminder_jobs SET next_attempt_at = ?, updated_at = ?
			 WHERE reminder_id = ? AND state = 'pending' AND next_attempt_at < ?`,
			until, now(), id, until); err != nil {
			return Rule{}, fmt.Errorf("推后作业: %w", err)
		}
	}
	return s.Get(id)
}

// ---- 作业生成 ----

// enqueueInTx 为一条规则生成作业。没有触发时刻时静默跳过。
//
// 去重键的构成是「规则版本 + 发生标识 + 触发时刻 + 渠道」。四段缺一不可：
//   - 少了规则版本，改完提前量后新作业会被旧作业的 UNIQUE 挡掉；
//   - 少了发生标识，每周重复只有第一次会响；
//   - 少了触发时刻，同一条规则被改期两次后只剩一条作业；
//   - 少了渠道，多渠道只会发出第一个渠道的通知。
func enqueueInTx(tx *sql.Tx, r Rule, res Resource) error {
	if !r.Enabled {
		return nil
	}
	// 延后到未来的规则不排作业。到期后由调度器重新排（见 RequeueSnoozed）。
	if r.SnoozedUntil != nil && *r.SnoozedUntil != "" {
		if t, err := time.Parse(time.RFC3339, *r.SnoozedUntil); err == nil {
			if t.After(time.Now()) {
				return nil
			}
		}
	}

	fire, ok := r.Compute(res)
	if !ok {
		// 规则类型不认识（理论上不可达，normalize 已挡住）。不报错：
		// 一条坏规则不该让「保存任务」整体失败。
		return nil
	}
	if fire.Reason != "" {
		// 无法算出时刻（例如没排期）。也不报错，理由同 Create 的注释。
		return nil
	}

	payload := buildPayload(r, res, fire.At)
	channels := r.Channels
	for _, ch := range channels {
		key := dedupeKey(r, res, fire.At, ch)
		jobID := idgen.New()
		ts := now()
		// 同一去重键重复入队是正常的（改期后重排、调度器重试），不是错误。
		//
		// 用 upsert 而不是 INSERT OR IGNORE：同一次提醒被重新入队时，最可能
		// 的原因就是用户改了任务标题或排期，此时旧行里的 payload 是改之前
		// 的快照。OR IGNORE 会把它原样留着，于是发出了旧标题；而如果把旧行
		// 先作废再插入，又会撞 dedupe_key 的单列 UNIQUE（那一列是全表唯一，
		// 不像 uq_jobs_occurrence_channel 带状态过滤），结果是提醒彻底消失。
		//
		// state 的复活规则是这里唯一需要小心的地方：
		//   canceled / failed → 回到 pending，时间与计数一起重置。这是「任务
		//     完成后又被重新打开」的路径——作业在完成时被作废了，不复活的话
		//     重开后的任务永远收不到提醒，而用户的操作是「撤销完成」，
		//     预期是原样回来。
		//   sent / sending → 原样保留。已发出的不能被「刷新内容」变回待发，
		//     否则同一时刻会重发一次。
		if _, err := tx.Exec(`INSERT INTO reminder_jobs
			(id, reminder_id, resource_type, resource_id, occurrence_key,
			 fire_at, next_attempt_at, channel, dedupe_key, rule_version,
			 state, attempts, payload, updated_at)
			VALUES (?,?,?,?,?,?,?,?,?,?,'pending',0,?,?)
			ON CONFLICT(dedupe_key) DO UPDATE SET
				payload = excluded.payload,
				state = CASE WHEN reminder_jobs.state IN ('canceled','failed')
				             THEN 'pending' ELSE reminder_jobs.state END,
				attempts = CASE WHEN reminder_jobs.state IN ('canceled','failed')
				                THEN 0 ELSE reminder_jobs.attempts END,
				next_attempt_at = CASE WHEN reminder_jobs.state IN ('canceled','failed')
				                       THEN excluded.next_attempt_at
				                       ELSE reminder_jobs.next_attempt_at END,
				last_error = CASE WHEN reminder_jobs.state IN ('canceled','failed')
				                  THEN NULL ELSE reminder_jobs.last_error END,
				updated_at = excluded.updated_at`,
			jobID, r.ID, string(r.ResourceType), r.ResourceID,
			nullIfEmpty(res.OccurrenceKey),
			fire.At.Format(time.RFC3339), fire.At.Format(time.RFC3339),
			ch, key, r.Version, payload, ts,
		); err != nil {
			return fmt.Errorf("生成提醒作业: %w", err)
		}
	}
	return nil
}

// ResyncInTx 在一个已开启的事务里让某资源的提醒作业与当前排期对齐。
//
// 这是开发文档 3.3「修改排期或关闭规则时，同一事务使旧作业失效并重算」
// 的落点。为什么必须与任务改期在同一个事务里：若先提交改期、再另起事务
// 重排作业，中间那一瞬存在「任务已按新排期生效、队列里还是旧时刻作业」
// 的窗口。调度器恰好在这时捞一把，就会按旧时刻发出去；而旧作业一旦被
// 标成 sent，按新时刻本该发的那条还会被去重键挡住，等于两条都丢了。
//
// closed 为真表示资源已完成、已取消或已删除：只作废，不重排。
// 这正是需求里「完成、取消或关闭催办后停止」在提醒侧的实现。
//
// 返回被作废的作业条数，便于日志与测试断言。
func (s *Store) ResyncInTx(tx *sql.Tx, res Resource, closed bool) (int, error) {
	ts := now()

	if closed {
		return s.cancelAllInTx(tx, res.Type, res.ID, ts)
	}

	rules, err := rulesInTx(tx, res.Type, res.ID)
	if err != nil {
		return 0, err
	}

	// 期望集合：按当前排期算得出触发时刻的那些「规则 + 渠道 + 时刻」。
	want := map[jobKey]bool{}

	for _, rule := range rules {
		if !rule.Enabled {
			continue
		}
		fire, ok := rule.Compute(res)
		if !ok || fire.Reason != "" {
			continue
		}
		for _, ch := range rule.Channels {
			want[jobKey{rule.ID, fire.At.UTC().Format(time.RFC3339), ch}] = true
		}
	}

	// 顺序是「先作废、再重排」，不能反过来。
	//
	// 反过来的话，新作业会撞 uq_jobs_occurrence_channel（同一提醒 + 同一发生
	// + 同一渠道只允许一条活跃作业）：旧作业还在 pending，新作业的时刻变了
	// 但三者相同，于是 INSERT 直接报 UNIQUE 失败——而这次失败会让「保存任务」
	// 整体回滚，用户看到的是「改期保存不了」。
	//
	// 先作废就没有这个问题：被判作废的作业其 (提醒, 时刻, 渠道) 都不在 want
	// 里，腾出的位置正好给新作业。仍在 want 里的旧作业身份完全相同，
	// 走 enqueueInTx 的 upsert 更新内容而不是重新插入。
	canceled, err := s.cancelJobsInTx(tx, res.Type, res.ID, ts, want)
	if err != nil {
		return 0, err
	}

	for _, rule := range rules {
		if !rule.Enabled {
			continue
		}
		if err := enqueueInTx(tx, rule, res); err != nil {
			return 0, err
		}
	}
	return canceled, nil
}

// jobKey 是「一条作业的身份」在重排时的比较单位。
//
// 只有这三段参与比较，不含 rule_version：改提前量时版本会变，但若新算出的
// 触发时刻恰好与旧作业相同（例如只改渠道顺序），那条作业内容其实没变，
// 不该被作废重排。
type jobKey struct {
	reminderID string
	fireAt     string
	channel    string
}

// cancelJobsInTx 作废该资源下「不再有效」的待发作业。
//
// keep 为 nil 表示「排期没变、只按 keep 集合比对」，非 nil 时只作废不在
// keep 里的，也就是「排期变了，这个时刻不再有意义」的那些。
//
// 只处理 reminder_id 非空的行：催办作业的 reminder_id 是 NULL，它由催办
// 循环按「任务是否仍然逾期」自己管理，不能因为一次改期被顺手清掉。
// 「资源关闭」（完成/取消/删除）走 cancelAllInTx，那里连催办一起清。
func (s *Store) cancelJobsInTx(tx *sql.Tx, resType ResourceType, resID, ts string,
	keep map[jobKey]bool,
) (int, error) {
	rows, err := tx.Query(`SELECT id, IFNULL(reminder_id,''), fire_at, channel
		FROM reminder_jobs
		WHERE resource_type = ? AND resource_id = ?
		  AND state IN ('pending','sending') AND reminder_id IS NOT NULL`,
		string(resType), resID)
	if err != nil {
		return 0, fmt.Errorf("查询待作废作业: %w", err)
	}
	defer rows.Close()

	type victim struct{ id string }
	var victims []victim
	for rows.Next() {
		var id, reminderID, fireAt, channel string
		if err := rows.Scan(&id, &reminderID, &fireAt, &channel); err != nil {
			return 0, fmt.Errorf("读取待作废作业: %w", err)
		}
		if keep != nil && keep[jobKey{reminderID, fireAt, channel}] {
			continue
		}
		victims = append(victims, victim{id})
	}
	if err := rows.Err(); err != nil {
		return 0, err
	}
	// 先关掉 rows 再写同一张表：SQLite 单连接下边读边写会拿到
	// "database table is locked"，而这里读的就是要更新的那张表。
	rows.Close()

	for _, v := range victims {
		if _, err := tx.Exec(`UPDATE reminder_jobs
			SET state = 'canceled', updated_at = ?
			WHERE id = ? AND state IN ('pending','sending')`, ts, v.id); err != nil {
			return 0, fmt.Errorf("作废作业: %w", err)
		}
	}
	return len(victims), nil
}

// cancelAllInTx 作废该资源上全部待发作业，**含催办**。
//
// 与 cancelJobsInTx 分开的原因是这两件事的边界不同：
//
//	改期   —— 提醒要按新时刻重排，但任务仍然逾期，催办不该被牵连。
//	关闭   —— 任务已完成/已取消/已删除，此后既不该提醒也不该催办。
//
// 之前所有路径都走 cancelJobsInTx，它跳过 reminder_id IS NULL 的行，
// 于是「取消任务」只作废了普通提醒，队列里那条已经排好的催办照样会
// 在下一轮投递出去——用户取消完任务，几分钟后收到「这个任务已逾期仍未完成」。
// 这直接违反 AC-08 的「取消任务后停止催办」。
func (s *Store) cancelAllInTx(tx *sql.Tx, resType ResourceType, resID, ts string) (int, error) {
	res, err := tx.Exec(`UPDATE reminder_jobs
		SET state = 'canceled', updated_at = ?
		WHERE resource_type = ? AND resource_id = ?
		  AND state IN ('pending','sending')`, ts, string(resType), resID)
	if err != nil {
		return 0, fmt.Errorf("作废作业: %w", err)
	}
	n, _ := res.RowsAffected()
	return int(n), nil
}

// rulesInTx 在事务内查某资源的全部规则。
func rulesInTx(tx *sql.Tx, resType ResourceType, resID string) ([]Rule, error) {
	rows, err := tx.Query(`SELECT
			id, resource_type, resource_id, IFNULL(project_id,''), trigger_kind,
			offset_minutes, IFNULL(at_local,''), channels, enabled,
			IFNULL(snoozed_until,''), version, created_at, updated_at
		FROM reminders
		WHERE resource_type = ? AND resource_id = ?
		ORDER BY created_at, id`, string(resType), resID)
	if err != nil {
		return nil, fmt.Errorf("查询提醒: %w", err)
	}
	defer rows.Close()

	out := []Rule{}
	for rows.Next() {
		r, err := scanRule(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// dedupeKey 拼出去重键。
//
// 用 \x1f（单元分隔符）而不是 ":"：标题、渠道里都可能出现冒号，
// 而任何一段内容里的分隔符都会让两条不同的作业算出同一个键——
// 结果是少发一条通知，且没有任何报错。
func dedupeKey(r Rule, res Resource, fire time.Time, channel string) string {
	return strings.Join([]string{
		r.ID,
		fmt.Sprintf("%d", r.Version),
		res.OccurrenceKey,
		fire.UTC().Format(time.RFC3339),
		channel,
	}, "\x1f")
}

// payload 是发出去的内容快照。
type payload struct {
	Title        string `json:"title"`
	Body         string `json:"body"`
	ResourceType string `json:"resourceType"`
	ResourceID   string `json:"resourceId"`
	ProjectID    string `json:"projectId,omitempty"`
	// FireAt 与 DueAt 让通知能写「11 月 27 日 18:00 到期」。
	FireAt string `json:"fireAt"`
	DueAt  string `json:"dueAt,omitempty"`
}

// buildPayload 组装通知内容。
//
// 在入队时就固定下来，而不是投递时再查库：排队期间标题可能被改、
// 任务可能被删，届时要么发出与用户预期不一致的内容，要么根本拼不出来。
func buildPayload(r Rule, res Resource, fire time.Time) string {
	title := res.Title
	if strings.TrimSpace(title) == "" {
		// 任务被删了但作业还在排队。给一个能看懂的兜底，
		// 而不是发一条空标题的通知。
		if res.Type == ResourceEvent {
			title = "日程提醒"
		} else {
			title = "任务提醒"
		}
	}

	var body string
	switch r.TriggerKind {
	case TriggerBeforeStart:
		body = "即将开始"
	case TriggerBeforeEnd:
		body = "即将到期"
	case TriggerAtTime:
		body = "到时间了"
	}

	p := payload{
		Title:        title,
		Body:         body,
		ResourceType: string(res.Type),
		ResourceID:   res.ID,
		ProjectID:    res.ProjectID,
		FireAt:       fire.UTC().Format(time.RFC3339),
	}
	b, err := json.Marshal(p)
	if err != nil {
		// 这个结构体只含字符串，序列化不可能失败。
		return "{}"
	}
	return string(b)
}

// ---- 作业调度支持 ----

// DueJob 是一条待发送的作业。
type DueJob struct {
	ID            string
	ReminderID    string
	ResourceType  ResourceType
	ResourceID    string
	OccurrenceKey string
	FireAt        string
	Channel       string
	DedupeKey     string
	RuleVersion   int
	Attempts      int
	Payload       string
}

// Claim 取走一批到期作业并把它们标成 sending。
//
// 「取走」必须是一次原子更新而不是先查后改：两个调度器（比如误开了两个
// 进程）同时查到同一批作业会各发一遍。这里用 UPDATE ... RETURNING 让
// 「选中」和「标记」成为同一个语句。
//
// 返回的作业已属于本次调用，调用方负责把它们推进到终态。
func (s *Store) Claim(limit int) ([]DueJob, error) {
	if limit <= 0 {
		limit = 50
	}
	ts := now()
	// 超时回收：上一次发送途中进程被杀，作业会永远停在 sending。
	// 5 分钟足够任何渠道完成一次投递；超过就当它已经死了。
	reclaim := time.Now().Add(-5 * time.Minute).UTC().Format(time.RFC3339)
	if _, err := s.pools.Write().Exec(
		`UPDATE reminder_jobs SET state = 'pending', updated_at = ?
		 WHERE state = 'sending' AND updated_at < ?`, ts, reclaim); err != nil {
		return nil, fmt.Errorf("回收超时作业: %w", err)
	}

	rows, err := s.pools.Write().Query(`UPDATE reminder_jobs
		SET state = 'sending', updated_at = ?
		WHERE id IN (
			SELECT id FROM reminder_jobs
			WHERE state = 'pending'
			  AND IFNULL(next_attempt_at, fire_at) <= ?
			ORDER BY IFNULL(next_attempt_at, fire_at)
			LIMIT ?
		)
		RETURNING id, IFNULL(reminder_id,''), resource_type, resource_id,
		          IFNULL(occurrence_key,''), fire_at, channel, dedupe_key,
		          rule_version, attempts, IFNULL(payload,'')`, ts, ts, limit)
	if err != nil {
		return nil, fmt.Errorf("取走到期作业: %w", err)
	}
	defer rows.Close()

	out := []DueJob{}
	for rows.Next() {
		var j DueJob
		var rt string
		if err := rows.Scan(&j.ID, &j.ReminderID, &rt, &j.ResourceID,
			&j.OccurrenceKey, &j.FireAt, &j.Channel, &j.DedupeKey,
			&j.RuleVersion, &j.Attempts, &j.Payload); err != nil {
			// 扫描失败时这些行已经被 UPDATE 成 sending，若不回滚会永久
			// 卡住：既不会被重发，也要等 5 分钟超时回收才可能恢复。
			// 一次 NULL 扫描错误就能让整批作业停摆——这在本轮真的发生过
			// （催办作业的 reminder_id 是 NULL，扫进 string 直接报错）。
			s.releaseClaim(out, ts)
			return nil, fmt.Errorf("读取作业: %w", err)
		}
		j.ResourceType = ResourceType(rt)
		out = append(out, j)
	}
	if err := rows.Err(); err != nil {
		s.releaseClaim(out, ts)
		return nil, err
	}
	return out, nil
}

// releaseClaim 把已经认领但没能成功返回的作业放回 pending。
//
// 只回滚「本轮已读到的这一批」：漏掉的那些仍停在 sending，由 5 分钟
// 的超时回收兜住。宁可让它们晚 5 分钟，也不要为了回滚去写一条
// 无条件的 UPDATE——那会把另一个调度器正在发的作业一起抢回来。
func (s *Store) releaseClaim(jobs []DueJob, ts string) {
	if len(jobs) == 0 {
		return
	}
	for _, j := range jobs {
		// 逐条回滚而不是拼 IN 列表：批量作废时一条失败不该影响其它条，
		// 而且这里的条数上限是 limit（默认 50），逐条的开销可忽略。
		if _, err := s.pools.Write().Exec(`UPDATE reminder_jobs
			SET state = 'pending', updated_at = ?
			WHERE id = ? AND state = 'sending'`, ts, j.ID); err != nil {
			return
		}
	}
}

// MarkSent 把作业标成已发送。
func (s *Store) MarkSent(id string, response string) error {
	_, err := s.pools.Write().Exec(`UPDATE reminder_jobs
		SET state = 'sent', attempts = attempts + 1, last_error = NULL,
		    last_response = ?, updated_at = ?
		WHERE id = ?`, nullIfEmpty(response), now(), id)
	if err != nil {
		return fmt.Errorf("标记已发送: %w", err)
	}
	return nil
}

// MarkFailed 记录一次发送失败并按退避安排重试。
//
// retryable=false 时直接进 failed 终态：明确的拒绝（4xx、凭据无效、
// 地址格式错）重试多少次都是一样的结果，反复重试只会在日志里刷屏，
// 并且让用户以为「再等等就好了」。
func (s *Store) MarkFailed(id string, attempts int, reason string, response string, retryable bool) error {
	if retryable && attempts+1 < MaxAttempts {
		next := time.Now().Add(backoff(attempts + 1)).UTC().Format(time.RFC3339)
		_, err := s.pools.Write().Exec(`UPDATE reminder_jobs
			SET state = 'pending', attempts = ?, last_error = ?,
			    last_response = ?, next_attempt_at = ?, updated_at = ?
			WHERE id = ?`, attempts+1, truncate(reason, 500),
			nullIfEmpty(truncate(response, 2000)), next, now(), id)
		if err != nil {
			return fmt.Errorf("安排重试: %w", err)
		}
		return nil
	}
	_, err := s.pools.Write().Exec(`UPDATE reminder_jobs
		SET state = 'failed', attempts = ?, last_error = ?,
		    last_response = ?, updated_at = ?
		WHERE id = ?`, attempts+1, truncate(reason, 500),
		nullIfEmpty(truncate(response, 2000)), now(), id)
	if err != nil {
		return fmt.Errorf("标记失败: %w", err)
	}
	return nil
}

// MaxAttempts 是单条作业的最大尝试次数。
//
// 取 4：退避是 1、2、4 分钟，总跨度约 7 分钟。对「手机刚好没网」
// 这种场景够用，又不会让一个彻底不可达的 webhook 拖上几小时。
const MaxAttempts = 4

// backoff 返回第 n 次重试前的等待时长。指数退避，上限 10 分钟。
func backoff(n int) time.Duration {
	if n < 1 {
		n = 1
	}
	d := time.Duration(1<<uint(n-1)) * time.Minute
	if d > 10*time.Minute {
		d = 10 * time.Minute
	}
	return d
}

// CancelForResource 作废某个资源上全部待发作业。
//
// 改期、完成、取消、删除都要调它。不作的后果很具体：任务已完成，
// 十分钟后仍然收到「即将到期」的提醒。
func (s *Store) CancelForResource(resType ResourceType, resID string) (int, error) {
	res, err := s.pools.Write().Exec(`UPDATE reminder_jobs
		SET state = 'canceled', updated_at = ?
		WHERE resource_type = ? AND resource_id = ?
		  AND state IN ('pending','sending')`, now(), string(resType), resID)
	if err != nil {
		return 0, fmt.Errorf("作废作业: %w", err)
	}
	n, _ := res.RowsAffected()
	return int(n), nil
}

// CancelStaleVersions 作废规则版本已过期的待发作业。
//
// 改规则时 Update 已经在事务里作废了旧作业。这个方法兜住另一种情况：
// 规则被别处（导入、恢复备份）改动而没走 Update。
func (s *Store) CancelStaleVersions() (int, error) {
	res, err := s.pools.Write().Exec(`UPDATE reminder_jobs
		SET state = 'canceled', updated_at = ?
		WHERE state = 'pending'
		  AND EXISTS (
			SELECT 1 FROM reminders r
			 WHERE r.id = reminder_jobs.reminder_id
			   AND (r.version <> reminder_jobs.rule_version OR r.enabled = 0)
		  )`, now())
	if err != nil {
		return 0, fmt.Errorf("作废过期版本作业: %w", err)
	}
	n, _ := res.RowsAffected()
	return int(n), nil
}

// RequeueSnoozed 把延后到期的规则重新排作业。
func (s *Store) RequeueSnoozed(loader func(ResourceType, string) (Resource, bool)) error {
	nowStr := now()
	rows, err := s.pools.Read().Query(`SELECT
			id, resource_type, resource_id, IFNULL(project_id,''), trigger_kind,
			offset_minutes, IFNULL(at_local,''), channels, enabled,
			IFNULL(snoozed_until,''), version, created_at, updated_at
		FROM reminders
		WHERE snoozed_until IS NOT NULL AND snoozed_until <= ?`, nowStr)
	if err != nil {
		return fmt.Errorf("查询到期延后: %w", err)
	}
	defer rows.Close()

	var due []Rule
	for rows.Next() {
		r, err := scanRule(rows)
		if err != nil {
			return err
		}
		due = append(due, r)
	}
	if err := rows.Err(); err != nil {
		return err
	}

	for _, r := range due {
		res, ok := loader(r.ResourceType, r.ResourceID)
		tx, err := s.pools.Write().Begin()
		if err != nil {
			return fmt.Errorf("开启事务: %w", err)
		}
		// 清掉 snoozed_until，否则下一轮又会命中同一批。
		if _, err := tx.Exec(
			`UPDATE reminders SET snoozed_until = NULL, updated_at = ? WHERE id = ?`,
			now(), r.ID); err != nil {
			_ = tx.Rollback()
			return fmt.Errorf("清除延后标记: %w", err)
		}
		if ok {
			r.SnoozedUntil = nil
			if err := enqueueInTx(tx, r, res); err != nil {
				_ = tx.Rollback()
				return err
			}
		}
		if err := tx.Commit(); err != nil {
			return fmt.Errorf("提交事务: %w", err)
		}
	}
	return nil
}

// Job 是给界面的作业视图，带人能看懂的发送状态。
type Job struct {
	ID            string   `json:"id"`
	ReminderID    string   `json:"reminderId"`
	ResourceType  string   `json:"resourceType"`
	ResourceID    string   `json:"resourceId"`
	OccurrenceKey string   `json:"occurrenceKey,omitempty"`
	FireAt        string   `json:"fireAt"`
	Channel       string   `json:"channel"`
	State         JobState `json:"state"`
	Attempts      int      `json:"attempts"`
	LastError     string   `json:"lastError,omitempty"`
	LastResponse  string   `json:"lastResponse,omitempty"`
	NextAttemptAt string   `json:"nextAttemptAt,omitempty"`
	UpdatedAt     string   `json:"updatedAt"`
}

// ListJobs 列出某资源的作业历史，最近的在前面。
func (s *Store) ListJobs(resType ResourceType, resID string, limit int) ([]Job, error) {
	if limit <= 0 || limit > 200 {
		limit = 50
	}
	rows, err := s.pools.Read().Query(`SELECT
			id, reminder_id, resource_type, resource_id, IFNULL(occurrence_key,''),
			fire_at, channel, state, attempts, IFNULL(last_error,''),
			IFNULL(last_response,''), IFNULL(next_attempt_at,''), updated_at
		FROM reminder_jobs
		WHERE resource_type = ? AND resource_id = ?
		ORDER BY fire_at DESC, id DESC
		LIMIT ?`, string(resType), resID, limit)
	if err != nil {
		return nil, fmt.Errorf("查询作业: %w", err)
	}
	defer rows.Close()

	out := []Job{}
	for rows.Next() {
		var j Job
		var st string
		if err := rows.Scan(&j.ID, &j.ReminderID, &j.ResourceType, &j.ResourceID,
			&j.OccurrenceKey, &j.FireAt, &j.Channel, &st, &j.Attempts,
			&j.LastError, &j.LastResponse, &j.NextAttemptAt, &j.UpdatedAt); err != nil {
			return nil, fmt.Errorf("读取作业: %w", err)
		}
		j.State = JobState(st)
		out = append(out, j)
	}
	return out, rows.Err()
}

// ---- 内部辅助 ----

func scanRule(rows *sql.Rows) (Rule, error) {
	var r Rule
	var rt, tk, channels string
	var enabled int
	var offset sql.NullInt64
	if err := rows.Scan(&r.ID, &rt, &r.ResourceID, &r.ProjectID, &tk,
		&offset, &r.AtLocal, &channels, &enabled, &r.SnoozedUntil,
		&r.Version, &r.CreatedAt, &r.UpdatedAt); err != nil {
		return Rule{}, fmt.Errorf("读取提醒: %w", err)
	}
	r.ResourceType = ResourceType(rt)
	r.TriggerKind = TriggerKind(tk)
	r.Enabled = enabled == 1
	if offset.Valid {
		v := int(offset.Int64)
		r.OffsetMinutes = &v
	}
	// 渠道列表为空时给 []string{} 而不是 nil：前端 .length 需要它存在。
	r.Channels = []string{}
	if channels != "" {
		_ = json.Unmarshal([]byte(channels), &r.Channels)
	}
	if r.Channels == nil {
		r.Channels = []string{}
	}
	return r, nil
}

// rowQuerier 让同一个查询函数既能用在事务里也能用在读连接池上。
type rowQuerier interface {
	QueryRow(query string, args ...any) *sql.Row
}

func getRuleInTx(q rowQuerier, id string) (Rule, error) {
	var r Rule
	var rt, tk, channels string
	var enabled int
	var offset sql.NullInt64
	err := q.QueryRow(`SELECT
			id, resource_type, resource_id, IFNULL(project_id,''), trigger_kind,
			offset_minutes, IFNULL(at_local,''), channels, enabled,
			IFNULL(snoozed_until,''), version, created_at, updated_at
		FROM reminders WHERE id = ?`, id).
		Scan(&r.ID, &rt, &r.ResourceID, &r.ProjectID, &tk, &offset, &r.AtLocal,
			&channels, &enabled, &r.SnoozedUntil, &r.Version, &r.CreatedAt, &r.UpdatedAt)
	if err != nil {
		return Rule{}, err
	}
	r.ResourceType = ResourceType(rt)
	r.TriggerKind = TriggerKind(tk)
	r.Enabled = enabled == 1
	if offset.Valid {
		v := int(offset.Int64)
		r.OffsetMinutes = &v
	}
	r.Channels = []string{}
	if channels != "" {
		_ = json.Unmarshal([]byte(channels), &r.Channels)
	}
	if r.Channels == nil {
		r.Channels = []string{}
	}
	return r, nil
}

func nullIfEmpty(s string) any {
	if s == "" {
		return nil
	}
	return s
}

// truncate 按字符截断，避免把多字节字符切成半个。
func truncate(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n]) + "…"
}
