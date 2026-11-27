// Package view 实现保存视图：把筛选与排序条件持久化到侧栏。
//
// 设计取舍：
//   - 筛选条件以结构化 JSON 存储，而不是存查询字符串。查询串在字段增删时
//     无法校验，客户端传个拼错的参数会静默失效；结构化存法能在写入时
//     拒绝非法字段，读取时也能给出明确错误。
//   - 视图只存条件，不存结果。打开视图时用当前数据重新查询，
//     这样「保存的视图重新打开能看到最新结果」是天然成立的。
//   - 视图对实例内唯一用户共享，不需要 owner 字段。
package view

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/dreamstation625/ToDoListCloud/internal/apierr"
	"github.com/dreamstation625/ToDoListCloud/internal/idgen"
	"github.com/dreamstation625/ToDoListCloud/internal/task"
)

// Filter 是保存下来的筛选与排序条件。
//
// 字段与 GET /tasks 的查询参数一一对应，便于前端直接把视图条件展开成请求。
// 用指针区分「未设置」与「设置为零值」：priority=0 是合法条件，
// 不能被当成「没设置优先级过滤」。
type Filter struct {
	ProjectID      string   `json:"projectId,omitempty"`
	IncludeSub     bool     `json:"includeSubprojects,omitempty"`
	Statuses       []string `json:"status,omitempty"`
	LabelIDs       []string `json:"labels,omitempty"`
	Priority       *int     `json:"priority,omitempty"`
	Search         string   `json:"search,omitempty"`
	FromDate       string   `json:"from,omitempty"`
	ToDate         string   `json:"to,omitempty"`
	OnlyOverdue    bool     `json:"overdue,omitempty"`
	Sort           string   `json:"sort,omitempty"`
	Desc           bool     `json:"orderDesc,omitempty"`
	IncludeClosed  bool     `json:"includeClosed,omitempty"`
	ShowInGantt    bool     `json:"showInGantt,omitempty"`
	ExcludeNoDates bool     `json:"excludeUndated,omitempty"`
}

// Validate 在写入前校验筛选条件，避免存进去一份永远查不出结果的视图。
func (f Filter) Validate() error {
	for _, st := range f.Statuses {
		if !task.Status(st).Valid() {
			return apierr.New(apierr.InvalidArgument, "视图包含无效状态: "+st).
				WithFields(map[string]string{"status": "只能是 not_started、in_progress、completed 或 canceled"})
		}
	}
	if f.Sort != "" {
		if _, err := task.ParseSort(f.Sort); err != nil {
			return err
		}
	}
	// 日期只接受 YYYY-MM-DD。写成别的时间格式会让 end_sort 比较失去意义，
	// 而且是那种「看起来生效、其实每次都不命中」的静默错误。
	for name, v := range map[string]string{"from": f.FromDate, "to": f.ToDate} {
		if v == "" {
			continue
		}
		if _, err := time.Parse("2006-01-02", v); err != nil {
			return apierr.New(apierr.InvalidArgument, "日期必须是 YYYY-MM-DD 形式").
				WithFields(map[string]string{name: "格式为 YYYY-MM-DD"})
		}
	}
	if f.FromDate != "" && f.ToDate != "" && f.FromDate > f.ToDate {
		return apierr.New(apierr.InvalidArgument, "起始日期不能晚于结束日期").
			WithFields(map[string]string{"from": "不能晚于 to"})
	}
	return nil
}

// ToListFilter 把保存的视图条件转成任务列表查询条件。
func (f Filter) ToListFilter() task.ListFilter {
	out := task.ListFilter{
		ProjectID:   f.ProjectID,
		IncludeSub:  f.IncludeSub,
		LabelIDs:    f.LabelIDs,
		Priority:    f.Priority,
		Search:      f.Search,
		FromDate:    f.FromDate,
		ToDate:      f.ToDate,
		OnlyOverdue: f.OnlyOverdue,
		Desc:        f.Desc,
	}
	if f.Sort != "" {
		out.Sort = task.SortField(f.Sort)
	}
	for _, st := range f.Statuses {
		out.Statuses = append(out.Statuses, task.Status(st))
	}
	return out
}

// View 是保存视图的完整表示。
type View struct {
	ID        string `json:"id"`
	Name      string `json:"name"`
	Filter    Filter `json:"filter"`
	Position  int    `json:"position"`
	Version   int    `json:"version"`
	CreatedAt string `json:"createdAt"`
	UpdatedAt string `json:"updatedAt"`
}

// Store 提供保存视图的持久化操作。
type Store struct {
	pools Pools
}

// Pools 是视图包对连接池的最小依赖。
type Pools interface {
	Write() *sql.DB
	Read() *sql.DB
}

// NewStore 构造保存视图存储。
func NewStore(pools Pools) *Store { return &Store{pools: pools} }

func now() string { return time.Now().UTC().Format(time.RFC3339) }

const maxNameLen = 60

// List 返回全部保存视图，按侧栏顺序排列。
func (s *Store) List() ([]View, error) {
	rows, err := s.pools.Read().Query(
		`SELECT id, name, filter, position, version, created_at, updated_at
		   FROM saved_views ORDER BY position ASC, created_at ASC`)
	if err != nil {
		return nil, fmt.Errorf("查询保存视图: %w", err)
	}
	defer rows.Close()

	out := []View{}
	for rows.Next() {
		var (
			v      View
			rawFil string
		)
		if err := rows.Scan(&v.ID, &v.Name, &rawFil, &v.Position, &v.Version, &v.CreatedAt, &v.UpdatedAt); err != nil {
			return nil, fmt.Errorf("读取保存视图: %w", err)
		}
		if err := json.Unmarshal([]byte(rawFil), &v.Filter); err != nil {
			// 单条损坏不该让整个侧栏打不开，退化成空条件并继续。
			v.Filter = Filter{}
		}
		out = append(out, v)
	}
	return out, rows.Err()
}

// Get 读取单个保存视图。
func (s *Store) Get(id string) (View, error) {
	var (
		v      View
		rawFil string
	)
	err := s.pools.Read().QueryRow(
		`SELECT id, name, filter, position, version, created_at, updated_at
		   FROM saved_views WHERE id = ?`, id).
		Scan(&v.ID, &v.Name, &rawFil, &v.Position, &v.Version, &v.CreatedAt, &v.UpdatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return View{}, apierr.New(apierr.NotFound, "保存视图不存在")
	}
	if err != nil {
		return View{}, fmt.Errorf("读取保存视图: %w", err)
	}
	if err := json.Unmarshal([]byte(rawFil), &v.Filter); err != nil {
		v.Filter = Filter{}
	}
	return v, nil
}

// CreateInput 是新建保存视图的入参。
type CreateInput struct {
	Name   string
	Filter Filter
}

// Create 新建一个保存视图，追加到侧栏末尾。
func (s *Store) Create(in CreateInput) (View, error) {
	name, err := normalizeName(in.Name)
	if err != nil {
		return View{}, err
	}
	if err := in.Filter.Validate(); err != nil {
		return View{}, err
	}

	raw, err := json.Marshal(in.Filter)
	if err != nil {
		return View{}, fmt.Errorf("序列化筛选条件: %w", err)
	}

	tx, err := s.pools.Write().Begin()
	if err != nil {
		return View{}, fmt.Errorf("开启事务: %w", err)
	}
	defer tx.Rollback()

	if err := checkNameFree(tx, name, ""); err != nil {
		return View{}, err
	}

	// 位置取当前最大值 +1，删掉中间某个视图不会重排其余项。
	var next int
	if err := tx.QueryRow(`SELECT COALESCE(MAX(position), -1) + 1 FROM saved_views`).Scan(&next); err != nil {
		return View{}, fmt.Errorf("计算视图位置: %w", err)
	}

	id := idgen.New()
	ts := now()
	if _, err := tx.Exec(
		`INSERT INTO saved_views(id, name, filter, sort, position, version, created_at, updated_at)
		 VALUES (?, ?, ?, ?, ?, 1, ?, ?)`,
		id, name, string(raw), in.Filter.Sort, next, ts, ts); err != nil {
		return View{}, fmt.Errorf("创建保存视图: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return View{}, fmt.Errorf("提交事务: %w", err)
	}
	return s.Get(id)
}

// UpdateInput 是修改保存视图的入参。指针为 nil 表示该字段不变。
type UpdateInput struct {
	ID      string
	Name    *string
	Filter  *Filter
	Version int
}

// Update 修改保存视图。version 不匹配返回 409。
func (s *Store) Update(in UpdateInput) (View, error) {
	tx, err := s.pools.Write().Begin()
	if err != nil {
		return View{}, fmt.Errorf("开启事务: %w", err)
	}
	defer tx.Rollback()

	var (
		curName string
		curVer  int
		curFil  string
	)
	err = tx.QueryRow(`SELECT name, version, filter FROM saved_views WHERE id = ?`, in.ID).
		Scan(&curName, &curVer, &curFil)
	if errors.Is(err, sql.ErrNoRows) {
		return View{}, apierr.New(apierr.NotFound, "保存视图不存在")
	}
	if err != nil {
		return View{}, fmt.Errorf("读取保存视图: %w", err)
	}
	if curVer != in.Version {
		return View{}, apierr.New(apierr.VersionConflict, "保存视图已被修改，请刷新后重试")
	}

	name := curName
	if in.Name != nil {
		name, err = normalizeName(*in.Name)
		if err != nil {
			return View{}, err
		}
		if err := checkNameFree(tx, name, in.ID); err != nil {
			return View{}, err
		}
	}

	rawFil, sortField := curFil, ""
	if in.Filter != nil {
		if err := in.Filter.Validate(); err != nil {
			return View{}, err
		}
		b, err := json.Marshal(*in.Filter)
		if err != nil {
			return View{}, fmt.Errorf("序列化筛选条件: %w", err)
		}
		rawFil = string(b)
		sortField = in.Filter.Sort
	}

	if _, err := tx.Exec(
		`UPDATE saved_views SET name = ?, filter = ?, sort = ?, version = version + 1, updated_at = ?
		  WHERE id = ? AND version = ?`,
		name, rawFil, sortField, now(), in.ID, in.Version); err != nil {
		return View{}, fmt.Errorf("更新保存视图: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return View{}, fmt.Errorf("提交事务: %w", err)
	}
	return s.Get(in.ID)
}

// Reorder 按给定顺序重排视图。ids 必须覆盖当前全部视图。
func (s *Store) Reorder(ids []string) error {
	if len(ids) == 0 {
		return apierr.New(apierr.InvalidArgument, "必须提供视图顺序")
	}

	tx, err := s.pools.Write().Begin()
	if err != nil {
		return fmt.Errorf("开启事务: %w", err)
	}
	defer tx.Rollback()

	var existing int
	if err := tx.QueryRow(`SELECT count(*) FROM saved_views`).Scan(&existing); err != nil {
		return fmt.Errorf("统计保存视图: %w", err)
	}
	// 顺序必须是一个排列：少传会留下位置未定义的视图，
	// 多传或重复则说明前端状态已与服务端不一致，两种情况都不能默默接受。
	if len(ids) != existing {
		return apierr.New(apierr.InvalidArgument, "视图顺序必须包含全部视图").
			WithFields(map[string]string{"ids": fmt.Sprintf("当前共 %d 个视图", existing)})
	}
	seen := map[string]bool{}
	for _, id := range ids {
		if seen[id] {
			return apierr.New(apierr.InvalidArgument, "视图顺序中存在重复项").
				WithFields(map[string]string{"ids": "不能重复"})
		}
		seen[id] = true
	}

	ts := now()
	for i, id := range ids {
		res, err := tx.Exec(`UPDATE saved_views SET position = ?, updated_at = ? WHERE id = ?`, i, ts, id)
		if err != nil {
			return fmt.Errorf("更新视图顺序: %w", err)
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return apierr.New(apierr.NotFound, "保存视图不存在: "+id)
		}
	}
	return tx.Commit()
}

// Delete 删除保存视图。删除不需要版本校验：视图是配置数据，
// 不存在「并发编辑导致内容丢失」的问题。
func (s *Store) Delete(id string) error {
	res, err := s.pools.Write().Exec(`DELETE FROM saved_views WHERE id = ?`, id)
	if err != nil {
		return fmt.Errorf("删除保存视图: %w", err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return apierr.New(apierr.NotFound, "保存视图不存在")
	}
	return nil
}

// Run 执行保存视图，返回当前数据下的结果。
func (s *Store) Run(id string, limit int, cursor string) (task.ListResult, error) {
	v, err := s.Get(id)
	if err != nil {
		return task.ListResult{}, err
	}
	f := v.Filter.ToListFilter()
	f.Limit = limit
	f.Cursor = cursor
	return task.NewStore(s.pools).List(f)
}

func normalizeName(raw string) (string, error) {
	name := strings.TrimSpace(raw)
	if name == "" {
		return "", apierr.New(apierr.InvalidArgument, "视图名称不能为空").
			WithFields(map[string]string{"name": "必填"})
	}
	if len([]rune(name)) > maxNameLen {
		return "", apierr.New(apierr.InvalidArgument, "视图名称过长").
			WithFields(map[string]string{"name": fmt.Sprintf("不超过 %d 个字符", maxNameLen)})
	}
	return name, nil
}

// checkNameFree 保证视图名唯一。重名会让侧栏出现两个同样标签的条目，
// 用户无法分辨，属于应当直接拒绝的输入。
func checkNameFree(tx *sql.Tx, name, excludeID string) error {
	var n int
	if err := tx.QueryRow(
		`SELECT count(*) FROM saved_views WHERE name = ? AND id <> ?`, name, excludeID).Scan(&n); err != nil {
		return fmt.Errorf("检查视图重名: %w", err)
	}
	if n > 0 {
		return apierr.New(apierr.InvalidArgument, "已存在同名视图").
			WithFields(map[string]string{"name": "名称已被占用"})
	}
	return nil
}
