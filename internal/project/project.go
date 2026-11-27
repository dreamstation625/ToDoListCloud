// Package project 实现项目树的读写。
//
// 项目是多级树，收件箱是系统内置的根项目。两条硬约束在写入时校验：
// 项目不能成为自己的祖先（禁止成环），任务与子项目都不允许挂在收件箱之外
// 的已删除项目上。删除采用软删除，但项目必须为空才能删除，
// 避免级联删除把任务一起带入回收站。
package project

import (
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/dreamstation625/ToDoListCloud/internal/apierr"
	"github.com/dreamstation625/ToDoListCloud/internal/idgen"
)

// InboxName 是收件箱的固定名称。
const InboxName = "收件箱"

// Project 是项目树的节点。
type Project struct {
	ID        string  `json:"id"`
	ParentID  *string `json:"parentId"`
	Name      string  `json:"name"`
	IsInbox   bool    `json:"isInbox"`
	SortOrder int     `json:"sortOrder"`
	Version   int     `json:"version"`
	CreatedAt string  `json:"createdAt"`
	UpdatedAt string  `json:"updatedAt"`

	// 汇总字段，仅树查询填充。
	TaskCount     int `json:"taskCount,omitempty"`
	OpenTaskCount int `json:"openTaskCount,omitempty"`
	ChildCount    int `json:"childCount,omitempty"`
}

// Store 提供项目的持久化操作。
type Store struct {
	pools interface {
		Write() *sql.DB
		Read() *sql.DB
	}
}

// NewStore 构造项目存储。
func NewStore(pools interface {
	Write() *sql.DB
	Read() *sql.DB
}) *Store {
	return &Store{pools: pools}
}

// now 返回统一的 UTC 时间戳。
func now() string { return time.Now().UTC().Format(time.RFC3339) }

// List 返回全部未删除项目，按父级和排序号排好，供调用方拼成树。
func (s *Store) List(includeDeleted bool) ([]Project, error) {
	q := `SELECT id, parent_id, name, is_inbox, sort_order, version, created_at, updated_at
	        FROM projects`
	if !includeDeleted {
		q += ` WHERE deleted_at IS NULL`
	}
	q += ` ORDER BY IFNULL(parent_id, ''), sort_order, name`

	rows, err := s.pools.Read().Query(q)
	if err != nil {
		return nil, fmt.Errorf("查询项目: %w", err)
	}
	defer rows.Close()

	out := []Project{}
	for rows.Next() {
		var p Project
		var isInbox int
		if err := rows.Scan(&p.ID, &p.ParentID, &p.Name, &isInbox,
			&p.SortOrder, &p.Version, &p.CreatedAt, &p.UpdatedAt); err != nil {
			return nil, fmt.Errorf("读取项目行: %w", err)
		}
		p.IsInbox = isInbox == 1
		out = append(out, p)
	}
	return out, rows.Err()
}

// Get 读取单个项目。available 表示它未被删除。
func (s *Store) Get(id string, includeDeleted bool) (Project, error) {
	q := `SELECT id, parent_id, name, is_inbox, sort_order, version, created_at, updated_at
	        FROM projects WHERE id = ?`
	if !includeDeleted {
		q += ` AND deleted_at IS NULL`
	}

	var p Project
	var isInbox int
	err := s.pools.Read().QueryRow(q, id).Scan(&p.ID, &p.ParentID, &p.Name, &isInbox,
		&p.SortOrder, &p.Version, &p.CreatedAt, &p.UpdatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return Project{}, apierr.New(apierr.ProjectNotFound, "项目不存在")
	}
	if err != nil {
		return Project{}, fmt.Errorf("读取项目: %w", err)
	}
	p.IsInbox = isInbox == 1
	return p, nil
}

// Inbox 返回收件箱项目。
func (s *Store) Inbox() (Project, error) {
	var p Project
	err := s.pools.Read().QueryRow(
		`SELECT id, parent_id, name, is_inbox, sort_order, version, created_at, updated_at
		   FROM projects WHERE is_inbox = 1 AND deleted_at IS NULL`).
		Scan(&p.ID, &p.ParentID, &p.Name, new(int), &p.SortOrder, &p.Version, &p.CreatedAt, &p.UpdatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return Project{}, apierr.New(apierr.ProjectNotFound, "收件箱尚未初始化")
	}
	if err != nil {
		return Project{}, fmt.Errorf("读取收件箱: %w", err)
	}
	p.IsInbox = true
	return p, nil
}

// CreateInput 是新建项目的入参。ParentID 为 nil 表示根级。
type CreateInput struct {
	ParentID *string
	Name     string
}

// Create 新建项目，校验父项目存在、未删除，且同级不重名。
func (s *Store) Create(in CreateInput) (Project, error) {
	name, err := normalizeName(in.Name)
	if err != nil {
		return Project{}, err
	}

	tx, err := s.pools.Write().Begin()
	if err != nil {
		return Project{}, fmt.Errorf("开启事务: %w", err)
	}
	defer tx.Rollback()

	parentID := ""
	if in.ParentID != nil {
		parentID = *in.ParentID
		if err := ensureLiveParent(tx, parentID); err != nil {
			return Project{}, err
		}
	}

	if err := ensureSiblingNameFree(tx, parentID, name, ""); err != nil {
		return Project{}, err
	}

	id := idgen.New()
	ts := now()
	// 同级内追加到末尾。
	var maxOrder int
	if err := tx.QueryRow(
		`SELECT IFNULL(MAX(sort_order), -1) FROM projects
		  WHERE IFNULL(parent_id, '') = ? AND deleted_at IS NULL`, parentID).Scan(&maxOrder); err != nil {
		return Project{}, fmt.Errorf("读取同级排序: %w", err)
	}

	var parent any
	if parentID != "" {
		parent = parentID
	}
	if _, err := tx.Exec(
		`INSERT INTO projects(id, parent_id, name, is_inbox, sort_order, version, created_at, updated_at)
		 VALUES (?,?,?,0,?,1,?,?)`, id, parent, name, maxOrder+1, ts, ts); err != nil {
		return Project{}, mapUniqueViolation(err, name)
	}
	if err := tx.Commit(); err != nil {
		return Project{}, fmt.Errorf("提交事务: %w", err)
	}

	return Project{
		ID: id, ParentID: in.ParentID, Name: name, SortOrder: maxOrder + 1,
		Version: 1, CreatedAt: ts, UpdatedAt: ts,
	}, nil
}

// UpdateInput 是重命名或移动项目的入参。字段为 nil 表示不修改。
type UpdateInput struct {
	ID       string
	Name     *string
	ParentID *parentPatch
	Version  int
}

// parentPatch 区分「不修改父级」与「移到根级」。
// nil 指针表示不修改，Changing 为 true 且 Value 为 nil 表示移到根级。
type parentPatch struct {
	Changing bool
	Value    *string
}

// NewParent 构造一次父级修改。value 为 nil 表示移到根级。
func NewParent(value *string) *parentPatch {
	return &parentPatch{Changing: true, Value: value}
}

// Update 重命名或移动项目。移动时校验不成环，且目标父级不在自己的子树里。
func (s *Store) Update(in UpdateInput) (Project, error) {
	tx, err := s.pools.Write().Begin()
	if err != nil {
		return Project{}, fmt.Errorf("开启事务: %w", err)
	}
	defer tx.Rollback()

	cur, err := getTx(tx, in.ID)
	if err != nil {
		return Project{}, err
	}
	if cur.Version != in.Version {
		return Project{}, apierr.New(apierr.VersionConflict, "项目已被修改，请刷新后重试")
	}
	if cur.IsInbox {
		// 收件箱是系统项目：不允许改名或移动，否则「任务省略项目时归入收件箱」
		// 这条规则就失去稳定锚点。
		return Project{}, apierr.New(apierr.InvalidArgument, "收件箱是系统项目，不能重命名或移动")
	}

	newName := cur.Name
	if in.Name != nil {
		newName, err = normalizeName(*in.Name)
		if err != nil {
			return Project{}, err
		}
	}

	newParentID := ""
	if cur.ParentID != nil {
		newParentID = *cur.ParentID
	}
	if in.ParentID != nil && in.ParentID.Changing {
		if in.ParentID.Value != nil {
			newParentID = *in.ParentID.Value
		} else {
			newParentID = ""
		}
	}

	moved := newParentID != derefOr(cur.ParentID, "")
	if moved && newParentID != "" {
		if err := ensureLiveParent(tx, newParentID); err != nil {
			return Project{}, err
		}
		if newParentID == cur.ID {
			return Project{}, apierr.New(apierr.ProjectCycle, "项目不能成为自己的子项目")
		}
		if err := ensureNoCycle(tx, cur.ID, newParentID); err != nil {
			return Project{}, err
		}
	}
	if moved || newName != cur.Name {
		if err := ensureSiblingNameFree(tx, newParentID, newName, cur.ID); err != nil {
			return Project{}, err
		}
	}

	ts := now()
	var parent any
	if newParentID != "" {
		parent = newParentID
	}
	sortOrder := cur.SortOrder
	if moved {
		// 移动到新父级后追加到末尾。
		if err := tx.QueryRow(
			`SELECT IFNULL(MAX(sort_order), -1) FROM projects
			  WHERE IFNULL(parent_id, '') = ? AND deleted_at IS NULL AND id <> ?`,
			newParentID, cur.ID).Scan(&sortOrder); err != nil {
			return Project{}, fmt.Errorf("读取目标同级排序: %w", err)
		}
		sortOrder++
	}

	res, err := tx.Exec(
		`UPDATE projects SET name = ?, parent_id = ?, sort_order = ?,
		        version = version + 1, updated_at = ?
		  WHERE id = ? AND version = ?`,
		newName, parent, sortOrder, ts, cur.ID, in.Version)
	if err != nil {
		return Project{}, mapUniqueViolation(err, newName)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return Project{}, apierr.New(apierr.VersionConflict, "项目已被修改，请刷新后重试")
	}
	if err := tx.Commit(); err != nil {
		return Project{}, fmt.Errorf("提交事务: %w", err)
	}

	out := cur
	out.Name = newName
	out.ParentID = nil
	if newParentID != "" {
		v := newParentID
		out.ParentID = &v
	}
	out.SortOrder = sortOrder
	out.Version = cur.Version + 1
	out.UpdatedAt = ts
	return out, nil
}

// Delete 软删除一个空项目。项目下仍有任务或子项目时拒绝。
func (s *Store) Delete(id string, version int) error {
	tx, err := s.pools.Write().Begin()
	if err != nil {
		return fmt.Errorf("开启事务: %w", err)
	}
	defer tx.Rollback()

	cur, err := getTx(tx, id)
	if err != nil {
		return err
	}
	if cur.Version != version {
		return apierr.New(apierr.VersionConflict, "项目已被修改，请刷新后重试")
	}
	if cur.IsInbox {
		return apierr.New(apierr.InvalidArgument, "收件箱不能删除")
	}

	// 项目必须为空：任务和子项目都要先迁出，避免一次删除连带大量数据。
	var tasks, children int
	if err := tx.QueryRow(`SELECT count(*) FROM tasks WHERE project_id = ? AND deleted_at IS NULL`, id).
		Scan(&tasks); err != nil {
		return fmt.Errorf("统计项目任务: %w", err)
	}
	if err := tx.QueryRow(`SELECT count(*) FROM projects WHERE parent_id = ? AND deleted_at IS NULL`, id).
		Scan(&children); err != nil {
		return fmt.Errorf("统计子项目: %w", err)
	}
	if tasks > 0 || children > 0 {
		return apierr.New(apierr.ProjectNotEmpty,
			fmt.Sprintf("项目下还有 %d 个任务和 %d 个子项目，需要先迁出", tasks, children)).
			WithFields(map[string]string{
				"tasks":    fmt.Sprint(tasks),
				"children": fmt.Sprint(children),
			})
	}

	res, err := tx.Exec(
		`UPDATE projects SET deleted_at = ?, version = version + 1, updated_at = ?
		  WHERE id = ? AND version = ? AND deleted_at IS NULL`, now(), now(), id, version)
	if err != nil {
		return fmt.Errorf("删除项目: %w", err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return apierr.New(apierr.VersionConflict, "项目已被修改，请刷新后重试")
	}
	return tx.Commit()
}

// Restore 从回收站恢复项目。父项目仍在回收站时提升为根级。
func (s *Store) Restore(id string) (Project, error) {
	tx, err := s.pools.Write().Begin()
	if err != nil {
		return Project{}, fmt.Errorf("开启事务: %w", err)
	}
	defer tx.Rollback()

	var p Project
	var isInbox int
	var deletedAt sql.NullString
	err = tx.QueryRow(
		`SELECT id, parent_id, name, is_inbox, sort_order, version, created_at, updated_at, deleted_at
		   FROM projects WHERE id = ?`, id).
		Scan(&p.ID, &p.ParentID, &p.Name, &isInbox, &p.SortOrder, &p.Version,
			&p.CreatedAt, &p.UpdatedAt, &deletedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return Project{}, apierr.New(apierr.ProjectNotFound, "项目不存在")
	}
	if err != nil {
		return Project{}, fmt.Errorf("读取项目: %w", err)
	}
	if !deletedAt.Valid {
		return Project{}, apierr.New(apierr.InvalidArgument, "项目未被删除")
	}

	// 父项目仍在回收站时不能挂回去，否则会出现「可见项目挂在不可见父级下」。
	if p.ParentID != nil {
		var parentDeleted sql.NullString
		err := tx.QueryRow(`SELECT deleted_at FROM projects WHERE id = ?`, *p.ParentID).Scan(&parentDeleted)
		if errors.Is(err, sql.ErrNoRows) || (err == nil && parentDeleted.Valid) {
			p.ParentID = nil
		} else if err != nil {
			return Project{}, fmt.Errorf("读取父项目: %w", err)
		}
	}

	// 恢复时原位置可能已被同名项目占用，此时改名而非失败。
	parentKey := ""
	if p.ParentID != nil {
		parentKey = *p.ParentID
	}
	name := p.Name
	if err := ensureSiblingNameFree(tx, parentKey, name, p.ID); err != nil {
		name = nextAvailableName(tx, parentKey, name, p.ID)
	}

	ts := now()
	var parent any
	if p.ParentID != nil {
		parent = *p.ParentID
	}
	if _, err := tx.Exec(
		`UPDATE projects SET parent_id = ?, name = ?, deleted_at = NULL,
		        version = version + 1, updated_at = ? WHERE id = ?`,
		parent, name, ts, p.ID); err != nil {
		return Project{}, mapUniqueViolation(err, name)
	}
	if err := tx.Commit(); err != nil {
		return Project{}, fmt.Errorf("提交事务: %w", err)
	}

	p.Name = name
	p.Version++
	p.UpdatedAt = ts
	p.IsInbox = isInbox == 1
	return p, nil
}

// DescendantIDs 返回项目的全部下级项目 ID（不含自身）。用于「包含子项目」筛选。
func (s *Store) DescendantIDs(id string) ([]string, error) {
	rows, err := s.pools.Read().Query(
		`WITH RECURSIVE sub(id) AS (
		     SELECT id FROM projects WHERE parent_id = ? AND deleted_at IS NULL
		     UNION
		     SELECT p.id FROM projects p JOIN sub ON p.parent_id = sub.id
		      WHERE p.deleted_at IS NULL
		 )
		 SELECT id FROM sub`, id)
	if err != nil {
		return nil, fmt.Errorf("查询下级项目: %w", err)
	}
	defer rows.Close()

	var out []string
	for rows.Next() {
		var s string
		if err := rows.Scan(&s); err != nil {
			return nil, err
		}
		out = append(out, s)
	}
	return out, rows.Err()
}

// ---- 内部辅助 ----

func normalizeName(raw string) (string, error) {
	name := strings.TrimSpace(raw)
	if name == "" {
		return "", apierr.New(apierr.InvalidArgument, "项目名称不能为空").
			WithFields(map[string]string{"name": "必填"})
	}
	// 名称参与唯一约束和排序，限制长度避免脏数据。
	if len([]rune(name)) > 100 {
		return "", apierr.New(apierr.InvalidArgument, "项目名称不能超过 100 字").
			WithFields(map[string]string{"name": "最多 100 字"})
	}
	return name, nil
}

func getTx(tx *sql.Tx, id string) (Project, error) {
	var p Project
	var isInbox int
	err := tx.QueryRow(
		`SELECT id, parent_id, name, is_inbox, sort_order, version, created_at, updated_at
		   FROM projects WHERE id = ? AND deleted_at IS NULL`, id).
		Scan(&p.ID, &p.ParentID, &p.Name, &isInbox, &p.SortOrder, &p.Version, &p.CreatedAt, &p.UpdatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return Project{}, apierr.New(apierr.ProjectNotFound, "项目不存在")
	}
	if err != nil {
		return Project{}, fmt.Errorf("读取项目: %w", err)
	}
	p.IsInbox = isInbox == 1
	return p, nil
}

func ensureLiveParent(tx *sql.Tx, parentID string) error {
	var deletedAt sql.NullString
	err := tx.QueryRow(`SELECT deleted_at FROM projects WHERE id = ?`, parentID).Scan(&deletedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return apierr.New(apierr.ProjectNotFound, "父项目不存在")
	}
	if err != nil {
		return fmt.Errorf("读取父项目: %w", err)
	}
	if deletedAt.Valid {
		return apierr.New(apierr.ProjectNotFound, "父项目已在回收站")
	}
	return nil
}

// ensureNoCycle 检查把 candidateParent 挂到 id 下面会不会成环。
// 做法是从 candidateParent 向上找祖先，若遇到 id 则说明目标是自己的子孙。
func ensureNoCycle(tx *sql.Tx, id, candidateParent string) error {
	seen := map[string]bool{}
	cur := candidateParent
	for cur != "" {
		if cur == id {
			return apierr.New(apierr.ProjectCycle, "不能把项目移动到自己的子项目下")
		}
		if seen[cur] {
			// 数据里已经存在环，继续走会死循环。
			return apierr.New(apierr.ProjectCycle, "项目树中已存在循环引用")
		}
		seen[cur] = true

		var parent sql.NullString
		err := tx.QueryRow(`SELECT parent_id FROM projects WHERE id = ?`, cur).Scan(&parent)
		if errors.Is(err, sql.ErrNoRows) {
			return apierr.New(apierr.ProjectNotFound, "目标父项目不存在")
		}
		if err != nil {
			return fmt.Errorf("读取祖先链: %w", err)
		}
		cur = parent.String
	}
	return nil
}

func ensureSiblingNameFree(tx *sql.Tx, parentID, name, excludeID string) error {
	var n int
	err := tx.QueryRow(
		`SELECT count(*) FROM projects
		  WHERE IFNULL(parent_id, '') = ? AND name = ? AND deleted_at IS NULL AND id <> ?`,
		parentID, name, excludeID).Scan(&n)
	if err != nil {
		return fmt.Errorf("检查同级重名: %w", err)
	}
	if n > 0 {
		return apierr.New(apierr.ProjectNameConflict, "同级下已有同名项目").
			WithFields(map[string]string{"name": "同级下已有同名项目"})
	}
	return nil
}

// nextAvailableName 在原名后追加序号，直到不冲突。
func nextAvailableName(tx *sql.Tx, parentID, name, excludeID string) string {
	base := name
	for i := 2; i <= 100; i++ {
		candidate := fmt.Sprintf("%s (%d)", base, i)
		if ensureSiblingNameFree(tx, parentID, candidate, excludeID) == nil {
			return candidate
		}
	}
	return fmt.Sprintf("%s (%s)", base, idgen.New()[:6])
}

// mapUniqueViolation 把唯一约束冲突翻译成业务错误。
// 并发创建同名项目时，先做的检查会双双通过，只有唯一索引能拦住。
func mapUniqueViolation(err error, name string) error {
	if err == nil {
		return nil
	}
	msg := err.Error()
	if strings.Contains(msg, "uq_projects_sibling_name") {
		return apierr.New(apierr.ProjectNameConflict, "同级下已有同名项目").
			WithFields(map[string]string{"name": "同级下已有同名项目"})
	}
	return fmt.Errorf("写入项目: %w", err)
}

func derefOr(p *string, def string) string {
	if p == nil {
		return def
	}
	return *p
}
