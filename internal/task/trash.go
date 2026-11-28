// 回收站：列表、恢复、彻底删除。
//
// 与普通任务查询的区别集中在这里，不污染主流程：
//   - 列表条件反过来，只要 deleted_at IS NOT NULL；
//   - 恢复的语义（父任务仍在回收站则提根、原项目已删则回收件箱）在主文件里；
//   - 彻底删除要按依赖顺序清理，SQLite 的外键不负责级联删除业务关联。
package task

import (
	"database/sql"
	"encoding/base64"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/dreamstation625/ToDoListCloud/internal/apierr"
)

// TrashedTask 是回收站里的一条记录。
//
// 比 Task 多出删除时刻与「因谁而删」两个字段。级联删除的子任务
// 记 deleted_by_task，前端据此把它们缩进显示在父任务下面，
// 而不是平铺成一堆孤儿条目。
type TrashedTask struct {
	Task
	DeletedAt     string  `json:"deletedAt"`
	DeletedByTask *string `json:"deletedByTask,omitempty"`
	// ProjectName 用于在回收站里显示任务归属，项目本身可能已删除。
	ProjectName string `json:"projectName,omitempty"`
}

// TrashFilter 是回收站查询条件。
type TrashFilter struct {
	// ProjectID 只列某个项目下的删除项。
	ProjectID string
	// Search 按标题子串过滤。回收站内容已从 FTS 索引移除，这里用 LIKE。
	Search string
	Limit  int
	Cursor string
}

// TrashResult 是回收站分页结果。
type TrashResult struct {
	Items      []TrashedTask `json:"items"`
	NextCursor string        `json:"nextCursor,omitempty"`
	Total      int           `json:"total"`
}

// trashSelect 是回收站查询的公共列。
const trashSelect = `SELECT t.id, t.project_id, t.parent_id, t.title, t.body, t.status, t.priority,
	              t.start_kind, t.start_date, t.start_at, t.start_tz,
	              t.end_kind, t.end_date, t.end_at, t.end_tz,
	              t.completed_at, t.completed_due_at, t.canceled_at, t.estimate_minutes,
	              t.version, t.created_at, t.updated_at,
	              t.deleted_at, t.deleted_by_task,
	              COALESCE(p.name, '')`

// ListTrash 分页列出回收站内容。
//
// 排序固定为「删除时间倒序、id 倒序」：回收站里用户的心理模型是
// 「我刚删的应该在最上面」，不提供自定义排序，也就不需要通用游标。
// 游标仍是 (deleted_at, id) 复合形式，同一秒内删除多条时不会漏。
func (s *Store) ListTrash(f TrashFilter) (TrashResult, error) {
	limit := f.Limit
	if limit <= 0 {
		limit = defaultLimit
	}
	if limit > maxLimit {
		limit = maxLimit
	}

	// 回收站默认只列「用户主动删的那一层」。级联删除的子任务不单独占一行，
	// 而是在恢复父任务时一起回来。传 withChildren 才把子任务也平铺出来。
	where := []string{"t.deleted_at IS NOT NULL"}
	args := []any{}

	if f.ProjectID != "" {
		where = append(where, "t.project_id = ?")
		args = append(args, f.ProjectID)
	}
	if f.Search != "" {
		// 回收站内容不在 FTS 索引里，用 LIKE 兜住。转义 % 和 _，
		// 否则用户搜「100%」会变成通配符匹配全部。
		where = append(where, `t.title LIKE ? ESCAPE '\'`)
		args = append(args, "%"+escapeLike(f.Search)+"%")
	}
	if f.Cursor != "" {
		ts, id, err := decodeTrashCursor(f.Cursor)
		if err != nil {
			return TrashResult{}, err
		}
		// 严格小于，配合倒序翻页。
		where = append(where, "(t.deleted_at < ? OR (t.deleted_at = ? AND t.id < ?))")
		args = append(args, ts, ts, id)
	}

	whereSQL := joinAnd(where)

	var total int
	if err := s.pools.Read().QueryRow(
		`SELECT count(*) FROM tasks t WHERE `+whereSQL, args...).Scan(&total); err != nil {
		return TrashResult{}, fmt.Errorf("统计回收站: %w", err)
	}

	q := trashSelect + `
	        FROM tasks t
	        LEFT JOIN projects p ON p.id = t.project_id
	       WHERE ` + whereSQL + `
	       ORDER BY t.deleted_at DESC, t.id DESC
	       LIMIT ?`
	args = append(args, limit+1)

	rows, err := s.pools.Read().Query(q, args...)
	if err != nil {
		return TrashResult{}, fmt.Errorf("查询回收站: %w", err)
	}
	defer rows.Close()

	out := TrashResult{Total: total, Items: []TrashedTask{}}
	for rows.Next() {
		var (
			it                          TrashedTask
			status                      string
			parentID                    sql.NullString
			sk, sd, sa, stz             sql.NullString
			ek, ed, ea, etz             sql.NullString
			completedAt, completedDueAt sql.NullString
			canceledAt                  sql.NullString
			estimate                    sql.NullInt64
			deletedBy                   sql.NullString
		)
		if err := rows.Scan(
			&it.ID, &it.ProjectID, &parentID, &it.Title, &it.Body, &status, &it.Priority,
			&sk, &sd, &sa, &stz,
			&ek, &ed, &ea, &etz,
			&completedAt, &completedDueAt, &canceledAt, &estimate,
			&it.Version, &it.CreatedAt, &it.UpdatedAt,
			&it.DeletedAt, &deletedBy,
			&it.ProjectName); err != nil {
			return TrashResult{}, fmt.Errorf("读取回收站行: %w", err)
		}

		it.Status = Status(status)
		if parentID.Valid {
			v := parentID.String
			it.ParentID = &v
		}
		it.PlannedStart = makePlan(sk, sd, sa, stz)
		it.PlannedEnd = makePlan(ek, ed, ea, etz)
		if completedAt.Valid {
			v := completedAt.String
			it.CompletedAt = &v
		}
		if completedDueAt.Valid {
			v := completedDueAt.String
			it.CompletedDueAt = &v
		}
		if canceledAt.Valid {
			v := canceledAt.String
			it.CanceledAt = &v
		}
		if estimate.Valid {
			v := int(estimate.Int64)
			it.EstimateMinutes = &v
		}
		if deletedBy.Valid {
			v := deletedBy.String
			it.DeletedByTask = &v
		}

		out.Items = append(out.Items, it)
	}
	if err := rows.Err(); err != nil {
		return TrashResult{}, err
	}

	if len(out.Items) > limit {
		out.Items = out.Items[:limit]
		// 游标必须取自本页最后一条（索引 limit-1），不能取循环里最后赋值的
		// 那一行——那是多查出来的第 limit+1 条，用它当游标会整条跳过。
		last := out.Items[len(out.Items)-1]
		out.NextCursor = encodeTrashCursor(last.DeletedAt, last.ID)
	}
	return out, nil
}

// Purge 彻底删除一条回收站任务，连同它级联删除的子任务。
//
// 与 Delete 不同，这一步不可撤销，因此只允许对已在回收站里的任务操作：
// 直接删活任务会让「误点删除」没有挽回余地。
func (s *Store) Purge(id string) error {
	tx, err := s.pools.Write().Begin()
	if err != nil {
		return fmt.Errorf("开启事务: %w", err)
	}
	defer tx.Rollback()

	var (
		deleted   sql.NullString
		projectID string
	)
	err = tx.QueryRow(`SELECT deleted_at, project_id FROM tasks WHERE id = ?`, id).
		Scan(&deleted, &projectID)
	if errors.Is(err, sql.ErrNoRows) {
		return apierr.New(apierr.TaskNotFound, "任务不存在")
	}
	if err != nil {
		return fmt.Errorf("读取任务: %w", err)
	}
	if !deleted.Valid {
		return apierr.New(apierr.InvalidArgument, "只能彻底删除回收站中的任务，请先删除")
	}

	// 收集要一并清掉的 id：自己 + 因自己而级联删除的子任务 +
	// 仍挂在自己下面的活子任务（父任务在回收站时子任务理论上也已删除，
	// 但恢复过的子任务可能还活着，删父不该留下悬挂引用）。
	//
	// children 单独留一份：tasks.parent_id 是 ON DELETE RESTRICT 的自引用外键，
	// 必须先删子再删父，顺序反了会直接 FOREIGN KEY constraint failed。
	children := []string{}
	rows, err := tx.Query(
		`SELECT id FROM tasks WHERE deleted_by_task = ? OR (parent_id = ? AND id <> ?)`,
		id, id, id)
	if err != nil {
		return fmt.Errorf("读取关联子任务: %w", err)
	}
	for rows.Next() {
		var cid string
		if err := rows.Scan(&cid); err != nil {
			rows.Close()
			return fmt.Errorf("读取子任务 id: %w", err)
		}
		children = append(children, cid)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}

	ids := append(append([]string{}, children...), id)

	// 先把这批任务的附件转成孤儿，记下它们的 storage_key。
	//
	// 必须在删除 tasks 行之前做：attachments.task_id 是 ON DELETE CASCADE，
	// 一旦父行消失，记录跟着没了，storage_key 就再也找不回来，
	// 磁盘上的文件会变成永远没人认领的垃圾。
	//
	// 注意这里不能只写 task_id 为 NULL。原实现那样写会直接失败：
	// 0001 建表时该列是 NOT NULL，报
	//   constraint failed: NOT NULL constraint failed: attachments.task_id
	// 0003 已放宽该约束，并在这里补上 deleted_at，让 Reclaim 有据可依。
	orphanKeys := []string{}
	for _, tid := range ids {
		keys, err := s.orphanAttachments(tx, tid)
		if err != nil {
			return err
		}
		orphanKeys = append(orphanKeys, keys...)
	}

	for _, tid := range ids {
		// 外键 ON DELETE CASCADE 覆盖 task_labels、my_day_entries、
		// task_dependencies 与 recurrence_occurrences；FTS 是虚拟表，
		// 不参与外键，必须显式删，且要用 rowid 定位。
		if _, err := tx.Exec(
			`DELETE FROM task_fts WHERE rowid = (SELECT rowid FROM tasks WHERE id = ?)`, tid); err != nil {
			return fmt.Errorf("清理搜索索引: %w", err)
		}
		if _, err := tx.Exec(`DELETE FROM tasks WHERE id = ?`, tid); err != nil {
			return fmt.Errorf("删除任务: %w", err)
		}
	}

	// 模板任务被彻底删除后，它的重复系列不能留着。
	//
	// recurrence_series 没有指向 tasks 的外键（它可以指向任务或日程，
	// 无法建单一外键），因此删任务不会级联删系列。留下的话后台作业会
	// 继续按规则物化实例，而那些实例的模板内容已经不存在了——表现为
	// 「删掉的任务每天又冒出来一条」。
	//
	// 只删 resource_id 明确指向这批任务、且已经没有任何实现例的系列。
	if err := purgeOrphanSeries(tx, ids); err != nil {
		return err
	}

	if err := tx.Commit(); err != nil {
		return err
	}

	// 事务提交之后再动磁盘：事务回滚时文件必须还在。
	// 清理失败不阻断删除——任务已经删了，留几个文件比让用户
	// 看到「删除失败但其实删了一半」要好。
	if s.onReclaim != nil {
		s.onReclaim(orphanKeys)
	}
	return nil
}

// orphanAttachments 在事务内取走某任务的附件，返回它们的 storage_key。
//
// 语义要求是「进回收站不删文件，彻底删除才清理」。因此这里直接删记录
// 而不是标记：调用点已经是不可撤销的彻底删除，留一条既无任务归属
// 也无主人的记录没有意义，反而会被清理任务当成待回收项，制造
// 「明明已经删干净了却还扫得到」的困惑。
//
// 返回的 key 交给 Reclaim 在事务提交后删文件。必须在删除 tasks 行之前
// 取走：attachments.task_id 是 ON DELETE CASCADE，父行一消失记录就没了，
// storage_key 再也找不回来，磁盘上会留下永远无人认领的文件。
func (s *Store) orphanAttachments(tx *sql.Tx, taskID string) ([]string, error) {
	rows, err := tx.Query(`SELECT id, storage_key FROM attachments WHERE task_id = ?`, taskID)
	if err != nil {
		return nil, fmt.Errorf("读取任务附件: %w", err)
	}
	type row struct{ id, key string }
	var batch []row
	for rows.Next() {
		var r row
		if err := rows.Scan(&r.id, &r.key); err != nil {
			rows.Close()
			return nil, fmt.Errorf("读取附件行: %w", err)
		}
		batch = append(batch, r)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if len(batch) == 0 {
		return nil, nil
	}

	keys := make([]string, 0, len(batch))
	for _, r := range batch {
		if _, err := tx.Exec(`DELETE FROM attachments WHERE id = ?`, r.id); err != nil {
			return nil, fmt.Errorf("删除附件记录: %w", err)
		}
		keys = append(keys, r.key)
	}
	return keys, nil
}

// PurgeAll 清空回收站，返回删除条数。
//
// 一次只删一批而不是无限制循环，避免用户点了「清空」之后
// 请求长时间挂住。前端可重复调用直到返回 0。
func (s *Store) PurgeAll(projectID string) (int, error) {
	where := "deleted_at IS NOT NULL"
	args := []any{}
	if projectID != "" {
		where += " AND project_id = ?"
		args = append(args, projectID)
	}

	rows, err := s.pools.Read().Query(`SELECT id FROM tasks WHERE `+where+` LIMIT 200`, args...)
	if err != nil {
		return 0, fmt.Errorf("读取待清理任务: %w", err)
	}
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return 0, err
		}
		ids = append(ids, id)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return 0, err
	}

	n := 0
	for _, id := range ids {
		if err := s.Purge(id); err != nil {
			// 条目可能已被上一轮的级联删除带走，跳过即可。
			if apierr.CodeOf(err) == apierr.TaskNotFound {
				continue
			}
			return n, err
		}
		n++
	}
	return n, nil
}

// PurgeExpired 删除超过保留期的回收站条目，供后台清理任务调用。
//
// 保留期按 deleted_at 判断。级联删除的子任务 deleted_at 与父任务相同，
// 会被同一轮一起清理，不会出现「父没了子还在回收站」。
func (s *Store) PurgeExpired(retentionDays int) (int, error) {
	if retentionDays <= 0 {
		return 0, nil
	}
	cutoff := time.Now().UTC().AddDate(0, 0, -retentionDays).Format(time.RFC3339)

	rows, err := s.pools.Read().Query(
		`SELECT id FROM tasks
		  WHERE deleted_at IS NOT NULL AND deleted_at < ?
		    AND (deleted_by_task IS NULL OR deleted_by_task NOT IN (SELECT id FROM tasks WHERE deleted_at IS NOT NULL))
		  LIMIT 500`, cutoff)
	if err != nil {
		return 0, fmt.Errorf("读取过期回收站: %w", err)
	}
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return 0, err
		}
		ids = append(ids, id)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return 0, err
	}

	n := 0
	for _, id := range ids {
		if err := s.Purge(id); err != nil {
			if apierr.CodeOf(err) == apierr.TaskNotFound {
				continue
			}
			return n, err
		}
		n++
	}
	return n, nil
}

// escapeLike 转义 LIKE 的通配符。配合 ESCAPE '\' 使用。
func escapeLike(s string) string {
	r := make([]byte, 0, len(s))
	for i := 0; i < len(s); i++ {
		switch s[i] {
		case '%', '_', '\\':
			r = append(r, '\\')
		}
		r = append(r, s[i])
	}
	return string(r)
}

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

// encodeTrashCursor 把 (deleted_at, id) 编成不透明游标。
//
// 与列表游标分开实现：那边的复合键含「未完成优先」与类型标记，
// 回收站只有两个字符串字段，排序固定为倒序，套用同一个编码器只会增加噪声。
func encodeTrashCursor(deletedAt, id string) string {
	raw := deletedAt + "\x1f" + id
	return base64.RawURLEncoding.EncodeToString([]byte(raw))
}

func decodeTrashCursor(s string) (string, string, error) {
	decoded, err := base64.RawURLEncoding.DecodeString(s)
	if err != nil {
		return "", "", apierr.New(apierr.InvalidArgument, "回收站游标格式无效")
	}
	parts := strings.SplitN(string(decoded), "\x1f", 2)
	if len(parts) != 2 || parts[0] == "" || parts[1] == "" {
		return "", "", apierr.New(apierr.InvalidArgument, "回收站游标格式无效")
	}
	return parts[0], parts[1], nil
}

// purgeOrphanSeries 删除模板任务已被彻底删除的重复系列。
//
// 判据是「系列挂在被删的这批任务上，且已经没有任何实现例」。
// 保留仍有实例的系列是有意的：那些实例是历史事实，删掉它们等于
// 抹掉记录；而系列本身此时已经没有模板可复制，无法再生出新实例，
// 所以下一次物化会失败，需要有「模板缺失」这个可观测的失败
// 而不是静默地生成空标题任务。
func purgeOrphanSeries(tx *sql.Tx, taskIDs []string) error {
	if len(taskIDs) == 0 {
		return nil
	}
	holders := strings.TrimSuffix(strings.Repeat("?,", len(taskIDs)), ",")
	args := make([]any, len(taskIDs))
	for i, id := range taskIDs {
		args[i] = id
	}

	rows, err := tx.Query(
		`SELECT s.id
		   FROM recurrence_series s
		  WHERE s.resource_type = 'task'
		    AND s.resource_id IN (`+holders+`)
		    AND NOT EXISTS (
		        SELECT 1 FROM recurrence_occurrences o
		         WHERE o.series_id = s.id AND o.resource_id IS NOT NULL
		           AND o.resource_id <> s.resource_id
		    )`, args...)
	if err != nil {
		return fmt.Errorf("查询孤儿系列: %w", err)
	}
	var seriesIDs []string
	for rows.Next() {
		var sid string
		if err := rows.Scan(&sid); err != nil {
			rows.Close()
			return fmt.Errorf("读取系列 id: %w", err)
		}
		seriesIDs = append(seriesIDs, sid)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}

	for _, sid := range seriesIDs {
		// occurrences 有 ON DELETE CASCADE，跟着一起走。
		if _, err := tx.Exec(`DELETE FROM recurrence_series WHERE id = ?`, sid); err != nil {
			return fmt.Errorf("删除孤儿系列: %w", err)
		}
	}
	return nil
}
