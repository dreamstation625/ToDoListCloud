// Package task 实现任务的读写、状态转换和回收站。
//
// 几个不变量在这里集中保障，避免散落到 HTTP 层：
//   - 父任务只能有一级子任务，父子必须同项目，移动父任务时子任务跟随；
//   - 状态只有四条合法边，完成与取消各自记录时刻，完成时写下截止快照；
//   - 所有列表查询都带 deleted_at IS NULL，搜索索引与任务写入同一事务；
//   - 排序只接受六个白名单字段，翻页用 (排序键, id) 复合游标。
package task

import (
	"database/sql"
	"encoding/base64"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/dreamstation625/ToDoListCloud/internal/apierr"
	"github.com/dreamstation625/ToDoListCloud/internal/idgen"
	"github.com/dreamstation625/ToDoListCloud/internal/plan"
	"github.com/dreamstation625/ToDoListCloud/internal/search"
)

// Status 是任务状态。
type Status string

const (
	StatusNotStarted Status = "not_started"
	StatusInProgress Status = "in_progress"
	StatusCompleted  Status = "completed"
	StatusCanceled   Status = "canceled"
)

// Valid 判断状态值是否合法。
func (s Status) Valid() bool {
	switch s {
	case StatusNotStarted, StatusInProgress, StatusCompleted, StatusCanceled:
		return true
	}
	return false
}

// IsOpen 表示该状态属于「未完成」。
func (s Status) IsOpen() bool {
	return s == StatusNotStarted || s == StatusInProgress
}

// Task 是任务的完整表示。
type Task struct {
	ID              string      `json:"id"`
	ProjectID       string      `json:"projectId"`
	ParentID        *string     `json:"parentId"`
	Title           string      `json:"title"`
	Body            string      `json:"body"`
	Status          Status      `json:"status"`
	Priority        int         `json:"priority"`
	PlannedStart    *plan.Value `json:"plannedStart"`
	PlannedEnd      *plan.Value `json:"plannedEnd"`
	CompletedAt     *string     `json:"completedAt"`
	CompletedDueAt  *string     `json:"completedDueAt"`
	CanceledAt      *string     `json:"canceledAt"`
	EstimateMinutes *int        `json:"estimateMinutes"`
	Version         int         `json:"version"`
	CreatedAt       string      `json:"createdAt"`
	UpdatedAt       string      `json:"updatedAt"`

	// 逾期由服务端按当前时间与截止快照计算，不落库。
	Overdue bool `json:"overdue"`
	// Labels 在读写单条任务和列表时填充。
	Labels []Label `json:"labels,omitempty"`
	// ChildCount 是子任务总数，仅详情和列表汇总时填充。
	ChildCount int `json:"childCount,omitempty"`
	// DoneChildCount 是已完成子任务数。
	DoneChildCount int `json:"doneChildCount,omitempty"`
}

// Label 是任务的标签。
type Label struct {
	ID      string `json:"id"`
	Name    string `json:"name"`
	Color   string `json:"color,omitempty"`
	Version int    `json:"version,omitempty"`
}

// Store 提供任务的持久化操作。
type Store struct {
	pools Pools

	// onReclaim 在任务彻底删除并提交事务之后调用，参数是这批任务的附件
	// storage_key。用回调而不是直接依赖 attachment 包，是为了不让
	// task 反向依赖 attachment——attachment 里要查 tasks 表，
	// 两个包互相 import 会成环。未设置时彻底删除照常工作，只是不清理文件。
	onReclaim func(storageKeys []string)

	// startGuard 在任务开工前调用，返回错误则拒绝开工。
	//
	// 依赖包的 EnsureStartable 挂在这里：task 不 import dependency，
	// 保持两个领域包互不相识，接线放在 main。未设置时开工不做任何检查，
	// 这样单独使用 task 包的调用方（测试、导入工具）不必先搭一套依赖图。
	startGuard func(taskID string) error

	// reminders 在任务的排期或状态变化后，于**同一个事务内**重排或作废
	// 该任务的提醒作业。nil 表示没有装提醒功能。
	//
	// 为什么必须同事务（开发文档 3.3 的硬要求）：改期提交后、重排作业前
	// 存在一个窗口，调度器可能在这期间按旧时刻把提醒发出去；旧作业一旦
	// 发出，按新时刻本该发的那条还会被去重键挡住，结果两条都丢。
	//
	// 用回调而不是让 task 直接 import reminder：reminder 需要读 tasks 表
	// 来还原 Resource，两个包互相 import 会成环。回调的入参是任务快照，
	// 由 task 自己投影，不需要 reminder 反过来查库。
	reminders func(tx *sql.Tx, t Task, closed bool) (int, error)
}

// SetReminderHook 接线提醒重排。
//
// closed 为真表示任务刚进入终态（完成、取消、删除），提醒应当全部作废。
func (s *Store) SetReminderHook(fn func(tx *sql.Tx, t Task, closed bool) (int, error)) {
	s.reminders = fn
}

// syncReminders 在事务内同步提醒作业。返回被作废的条数，仅用于日志。
//
// 未接线时是空操作：task 包单独使用时（测试、导入）不该被迫先装一套提醒。
func (s *Store) syncReminders(tx *sql.Tx, t Task, closed bool) (int, error) {
	if s.reminders == nil {
		return 0, nil
	}
	return s.reminders(tx, t, closed)
}

// Pools 是任务包对连接池的最小依赖。
type Pools interface {
	Write() *sql.DB
	Read() *sql.DB
}

// NewStore 构造任务存储。
func NewStore(pools Pools) *Store { return &Store{pools: pools} }

// SetReclaimHook 注册附件物理回收回调。
//
// 由 main 在构造完两个 Store 之后接线，代替包级依赖。
func (s *Store) SetReclaimHook(fn func(storageKeys []string)) { s.onReclaim = fn }

// SetStartGuard 注册开工前的守卫，通常是依赖包的前置校验。
func (s *Store) SetStartGuard(fn func(taskID string) error) { s.startGuard = fn }

func now() string { return time.Now().UTC().Format(time.RFC3339) }

// CreateInput 是新建任务的入参。
type CreateInput struct {
	// ProjectID 为空时归入收件箱。
	ProjectID string
	ParentID  *string
	Title     string
	Body      string
	Status    Status
	Priority  int
	Start     *plan.Value
	End       *plan.Value
	Estimate  *int
	LabelIDs  []string
}

// Create 新建任务。只填标题即可保存。
func (s *Store) Create(in CreateInput) (Task, error) {
	title, err := normalizeTitle(in.Title)
	if err != nil {
		return Task{}, err
	}
	status := in.Status
	if status == "" {
		status = StatusNotStarted
	}
	if !status.Valid() {
		return Task{}, apierr.New(apierr.InvalidArgument, "状态值无效").
			WithFields(map[string]string{"status": "只能是 not_started、in_progress、completed 或 canceled"})
	}
	if in.Priority < -2 || in.Priority > 2 {
		return Task{}, apierr.New(apierr.InvalidArgument, "优先级超出范围").
			WithFields(map[string]string{"priority": "取值范围为 -2 到 2"})
	}
	if in.Estimate != nil && *in.Estimate < 0 {
		return Task{}, apierr.New(apierr.InvalidArgument, "预计工时不能为负")
	}
	start, end, err := validateRange(in.Start, in.End)
	if err != nil {
		return Task{}, err
	}

	tx, err := s.pools.Write().Begin()
	if err != nil {
		return Task{}, fmt.Errorf("开启事务: %w", err)
	}
	defer tx.Rollback()

	projectID := in.ProjectID
	if projectID == "" {
		// 省略项目即归入收件箱，这是「只填标题就能保存」的前提。
		if err := tx.QueryRow(
			`SELECT id FROM projects WHERE is_inbox = 1 AND deleted_at IS NULL`).Scan(&projectID); err != nil {
			return Task{}, apierr.New(apierr.ProjectNotFound, "收件箱尚未初始化")
		}
	}
	if err := ensureLiveProject(tx, projectID); err != nil {
		return Task{}, err
	}
	if in.ParentID != nil {
		if err := ensureSubtachable(tx, *in.ParentID, projectID); err != nil {
			return Task{}, err
		}
	}

	id := idgen.New()
	ts := now()
	sortCols := sortColumns(start, end)

	// 完成后重复与统计都要用截止快照，创建时就为已完成状态写入。
	var completedAt, completedDue any
	openFirst := 1
	if status == StatusCompleted {
		completedAt = ts
		openFirst = 0
		if end != nil {
			if due, err := end.DueInstant(); err == nil {
				completedDue = due.UTC().Format(time.RFC3339)
			}
		}
	}
	var canceledAt any
	if status == StatusCanceled {
		canceledAt = ts
		openFirst = 0
	}

	if _, err := tx.Exec(
		`INSERT INTO tasks(id, project_id, parent_id, title, body, status, priority,
		        start_kind, start_date, start_at, start_tz,
		        end_kind, end_date, end_at, end_tz,
		        completed_at, completed_due_at, canceled_at, estimate_minutes,
		        version, created_at, updated_at, start_sort, end_sort, open_first)
		 VALUES (?,?,?,?,?,?,?, ?,?,?,?, ?,?,?,?, ?,?,?,?, 1,?,?,?,?,?)`,
		id, projectID, in.ParentID, title, in.Body, string(status), in.Priority,
		kindOf(start), dateOf(start), atOf(start), tzOf(start),
		kindOf(end), dateOf(end), atOf(end), tzOf(end),
		completedAt, completedDue, canceledAt, in.Estimate,
		ts, ts, sortCols.start, sortCols.end, openFirst); err != nil {
		return Task{}, fmt.Errorf("写入任务: %w", err)
	}

	if err := setLabels(tx, id, in.LabelIDs); err != nil {
		return Task{}, err
	}
	if err := indexTask(tx, id, title, in.Body); err != nil {
		return Task{}, err
	}

	// 新任务可能已经带着排期，而提醒规则可以在任务之前就存在
	// （先建任务后设提醒是常见顺序，反过来也有：从模板复制任务时
	// 先把提醒抄过来）。在同一事务里对齐一次，保证「任务一出现，
	// 它的提醒就已经在队列里」。
	//
	// 用 Get 之前的中间态投影：这里只需要排期字段，标题已经在 in.Title 里。
	fresh, err := s.getWith(tx, id, false)
	if err != nil {
		return Task{}, err
	}
	if _, err := s.syncReminders(tx, fresh, false); err != nil {
		return Task{}, err
	}

	if err := tx.Commit(); err != nil {
		return Task{}, fmt.Errorf("提交事务: %w", err)
	}

	return s.Get(id)
}

// Get 读取单个任务。已删除的任务只有显式要求时才返回。
func (s *Store) Get(id string) (Task, error) {
	t, err := s.getWith(s.pools.Read(), id, false)
	if err != nil {
		return Task{}, err
	}
	labels, err := s.labelsOf(id)
	if err != nil {
		return Task{}, err
	}
	t.Labels = labels
	s.fillChildCounts(&t)
	t.Overdue = isOverdue(t, time.Now())
	return t, nil
}

// UpdateInput 是部分更新的入参。nil 表示保留当前值。
// 状态不在此处修改，必须走 Complete、Cancel、Reopen。
type UpdateInput struct {
	ID              string
	Title           *string
	Body            *string
	Priority        *int
	ProjectID       *string
	ParentID        **string
	Start           **plan.Value
	End             **plan.Value
	EstimateMinutes **int
	LabelIDs        *[]string
	Version         int
}

// Update 部分更新任务字段。状态字段被刻意排除。
func (s *Store) Update(in UpdateInput) (Task, error) {
	tx, err := s.pools.Write().Begin()
	if err != nil {
		return Task{}, fmt.Errorf("开启事务: %w", err)
	}
	defer tx.Rollback()

	cur, err := s.getWith(tx, in.ID, false)
	if err != nil {
		return Task{}, err
	}
	if cur.Version != in.Version {
		return Task{}, apierr.New(apierr.VersionConflict, "任务已被修改，请刷新后重试")
	}

	title := cur.Title
	if in.Title != nil {
		title, err = normalizeTitle(*in.Title)
		if err != nil {
			return Task{}, err
		}
	}
	body := cur.Body
	if in.Body != nil {
		body = *in.Body
	}
	priority := cur.Priority
	if in.Priority != nil {
		if *in.Priority < -2 || *in.Priority > 2 {
			return Task{}, apierr.New(apierr.InvalidArgument, "优先级超出范围").
				WithFields(map[string]string{"priority": "取值范围为 -2 到 2"})
		}
		priority = *in.Priority
	}

	start, end := cur.PlannedStart, cur.PlannedEnd
	if in.Start != nil {
		start = *in.Start
	}
	if in.End != nil {
		end = *in.End
	}
	start, end, err = validateRange(start, end)
	if err != nil {
		return Task{}, err
	}

	estimate := cur.EstimateMinutes
	if in.EstimateMinutes != nil {
		estimate = *in.EstimateMinutes
		if estimate != nil && *estimate < 0 {
			return Task{}, apierr.New(apierr.InvalidArgument, "预计工时不能为负")
		}
	}

	projectID := cur.ProjectID
	parentID := cur.ParentID
	hasChildren := false
	if err := tx.QueryRow(
		`SELECT count(*) FROM tasks WHERE parent_id = ? AND deleted_at IS NULL`, cur.ID).
		Scan(&hasChildren); err != nil {
		return Task{}, fmt.Errorf("统计子任务: %w", err)
	}

	// 项目与父级联动：移动父任务时子任务跟随，且子任务的父级不能跨项目。
	if in.ProjectID != nil && *in.ProjectID != cur.ProjectID {
		projectID = *in.ProjectID
		if err := ensureLiveProject(tx, projectID); err != nil {
			return Task{}, err
		}
		// 有子任务时，子任务必须跟着换项目；父任务本身有父级时不允许换项目，
		// 否则会让父子落在不同项目里。
		if cur.ParentID != nil {
			return Task{}, apierr.New(apierr.TaskParentCrossProject,
				"子任务不能单独更换项目，请先把它提升为顶层任务")
		}
	}
	if in.ParentID != nil {
		next := *in.ParentID
		if next != nil {
			if hasChildren {
				return Task{}, apierr.New(apierr.TaskNestedSubtask, "有子任务的任务不能再作为子任务")
			}
			if err := ensureSubtachable(tx, *next, projectID); err != nil {
				return Task{}, err
			}
			if *next == cur.ID {
				return Task{}, apierr.New(apierr.InvalidArgument, "任务不能成为自己的子任务")
			}
		}
		parentID = next
	}
	// 换了项目时，原父级若不在新项目里就断开。
	if parentID != nil && projectID != cur.ProjectID {
		var parentProject string
		err := tx.QueryRow(`SELECT project_id FROM tasks WHERE id = ? AND deleted_at IS NULL`, *parentID).
			Scan(&parentProject)
		if errors.Is(err, sql.ErrNoRows) || parentProject != projectID {
			parentID = nil
		} else if err != nil {
			return Task{}, fmt.Errorf("读取父任务: %w", err)
		}
	}

	cols := sortColumns(start, end)
	ts := now()
	res, err := tx.Exec(
		`UPDATE tasks SET title = ?, body = ?, priority = ?, project_id = ?, parent_id = ?,
		        start_kind = ?, start_date = ?, start_at = ?, start_tz = ?,
		        end_kind = ?, end_date = ?, end_at = ?, end_tz = ?,
		        estimate_minutes = ?, start_sort = ?, end_sort = ?,
		        version = version + 1, updated_at = ?
		  WHERE id = ? AND version = ?`,
		title, body, priority, projectID, parentID,
		kindOf(start), dateOf(start), atOf(start), tzOf(start),
		kindOf(end), dateOf(end), atOf(end), tzOf(end),
		estimate, cols.start, cols.end, ts, cur.ID, in.Version)
	if err != nil {
		return Task{}, fmt.Errorf("更新任务: %w", err)
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return Task{}, apierr.New(apierr.VersionConflict, "任务已被修改，请刷新后重试")
	}

	// 移动父任务时，一级子任务在同一事务内跟随换项目。
	if projectID != cur.ProjectID {
		if _, err := tx.Exec(
			`UPDATE tasks SET project_id = ?, version = version + 1, updated_at = ?
			  WHERE parent_id = ? AND deleted_at IS NULL`, projectID, ts, cur.ID); err != nil {
			return Task{}, fmt.Errorf("移动子任务: %w", err)
		}
	}

	if in.LabelIDs != nil {
		if err := setLabels(tx, cur.ID, *in.LabelIDs); err != nil {
			return Task{}, err
		}
	}
	if err := indexTask(tx, cur.ID, title, body); err != nil {
		return Task{}, err
	}

	// 改期在这里生效，提醒必须同步重排——同一个事务内。
	//
	// 只在排期真的变了时才重排：改个标题也重排一遍看着无害，实际会让
	// 作业的 updated_at 被打动、进而干扰「sending 超时回收」的判定
	// （正在发的作业被误判成僵死、退回 pending 再发一次）。
	//
	// 但标题变了必须刷新 payload：通知正文是在入队时快照的，
	// 不然用户会收到一条写着旧标题的提醒。
	planChanged := !samePlan(cur.PlannedStart, start) || !samePlan(cur.PlannedEnd, end)
	titleChanged := cur.Title != title
	closed := isClosedStatus(cur.Status)
	if planChanged || titleChanged {
		after, err := s.getWith(tx, cur.ID, false)
		if err != nil {
			return Task{}, err
		}
		if _, err := s.syncReminders(tx, after, closed); err != nil {
			return Task{}, err
		}
	}

	if err := tx.Commit(); err != nil {
		return Task{}, fmt.Errorf("提交事务: %w", err)
	}
	return s.Get(cur.ID)
}

// samePlan 判断两个计划值是否等价。两边都为 nil 也算相同。
func samePlan(a, b *plan.Value) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	return a.Kind == b.Kind && a.Date == b.Date &&
		a.At == b.At && a.TZ == b.TZ
}

// isClosedStatus 判断任务是否已进入「不该再有提醒」的终态。
//
// canceled 也算：需求只要求「完成或取消后停止催办」，但普通提醒同样
// 没有理由在一个用户主动放弃的任务上响。
func isClosedStatus(s Status) bool {
	return s == StatusCompleted || s == StatusCanceled
}

// Complete 把任务标记为已完成，写入完成时刻与当时的截止快照。
// 已经完成时直接返回当前状态，不重复记录，避免重复派生下一次。
func (s *Store) Complete(id string) (Task, error) {
	return s.transition(id, StatusCompleted)
}

// Cancel 把任务标记为已取消。
func (s *Store) Cancel(id string) (Task, error) {
	return s.transition(id, StatusCanceled)
}

// Start 把任务标记为进行中。
//
// 这是四条合法状态边里唯一需要外部条件的：开工前必须确认前置任务
// 都已完成。校验放在依赖包，通过 startGuard 回调接入——task 不认识
// dependency，也不该认识。
//
// 已在进行中时幂等返回；已完成的可以直接重开为进行中（先做完又
// 发现有后续工作，比要求用户先 reopen 再 start 少一次操作）。
func (s *Store) Start(id string) (Task, error) {
	if s.startGuard != nil {
		// 先查状态再判依赖：已经完成的任务重新打开时，前置的状态
		// 跟这次操作无关，此时拦下来只会让人困惑。
		cur, err := s.Get(id)
		if err != nil {
			return Task{}, err
		}
		if cur.Status != StatusInProgress {
			if err := s.startGuard(id); err != nil {
				return Task{}, err
			}
		}
	}
	return s.transition(id, StatusInProgress)
}

// Reopen 清除完成或取消标记，回到待开始。
func (s *Store) Reopen(id string) (Task, error) {
	return s.transition(id, StatusNotStarted)
}

func (s *Store) transition(id string, to Status) (Task, error) {
	tx, err := s.pools.Write().Begin()
	if err != nil {
		return Task{}, fmt.Errorf("开启事务: %w", err)
	}
	defer tx.Rollback()

	cur, err := s.getWith(tx, id, false)
	if err != nil {
		return Task{}, err
	}

	// 幂等：重复提交完成或取消，只返回当前状态，不再写一次时刻。
	if cur.Status == to {
		if err := tx.Commit(); err != nil {
			return Task{}, fmt.Errorf("提交事务: %w", err)
		}
		return s.Get(id)
	}

	ts := now()
	switch to {
	case StatusInProgress:
		if cur.Status == StatusCompleted || cur.Status == StatusCanceled {
			// 这两条边允许，但要清掉结束标记：一个「进行中」的任务
			// 带着 completed_at 会让统计把同一份工作算两次。
			if _, err := tx.Exec(
				`UPDATE tasks SET status = 'in_progress', completed_at = NULL,
				        completed_due_at = NULL, canceled_at = NULL,
				        open_first = 1, version = version + 1, updated_at = ?
				  WHERE id = ?`, ts, id); err != nil {
				return Task{}, fmt.Errorf("开始任务: %w", err)
			}
		} else if _, err := tx.Exec(
			`UPDATE tasks SET status = 'in_progress', open_first = 1,
			        version = version + 1, updated_at = ?
			  WHERE id = ?`, ts, id); err != nil {
			return Task{}, fmt.Errorf("开始任务: %w", err)
		}
	case StatusCompleted:
		if cur.Status == StatusCanceled {
			return Task{}, apierr.New(apierr.TaskInvalidTransition, "已取消的任务需要先重新打开")
		}
		// 截止快照取提交那一刻的计划完成时间，之后改期不影响「当时是否按时」。
		var due any
		if cur.PlannedEnd != nil {
			if d, err := cur.PlannedEnd.DueInstant(); err == nil {
				due = d.UTC().Format(time.RFC3339)
			}
		}
		if _, err := tx.Exec(
			`UPDATE tasks SET status = 'completed', completed_at = ?, completed_due_at = ?,
			        canceled_at = NULL, open_first = 0, version = version + 1, updated_at = ?
			  WHERE id = ?`, ts, due, ts, id); err != nil {
			return Task{}, fmt.Errorf("标记完成: %w", err)
		}
	case StatusCanceled:
		if cur.Status == StatusCompleted {
			return Task{}, apierr.New(apierr.TaskInvalidTransition, "已完成的任务需要先重新打开")
		}
		if _, err := tx.Exec(
			`UPDATE tasks SET status = 'canceled', canceled_at = ?,
			        completed_at = NULL, completed_due_at = NULL,
			        open_first = 0, version = version + 1, updated_at = ?
			  WHERE id = ?`, ts, ts, id); err != nil {
			return Task{}, fmt.Errorf("标记取消: %w", err)
		}
	case StatusNotStarted:
		if _, err := tx.Exec(
			`UPDATE tasks SET status = 'not_started', completed_at = NULL,
			        completed_due_at = NULL, canceled_at = NULL,
			        open_first = 1, version = version + 1, updated_at = ?
			  WHERE id = ?`, ts, id); err != nil {
			return Task{}, fmt.Errorf("重新打开: %w", err)
		}
	}

	// 状态变了，提醒跟着变：
	//   - 完成或取消 → 作废全部待发作业。这正是「完成、取消后停止催办」
	//     以及「完成了还收到即将到期提醒」那道防线。
	//   - 重新打开 → 按当前排期重排。不重排的话，重开后的任务永远
	//     收不到提醒，因为它的作业在上次完成时被作废了。
	closed := to == StatusCompleted || to == StatusCanceled
	after, err := s.getWith(tx, id, false)
	if err != nil {
		return Task{}, err
	}
	if _, err := s.syncReminders(tx, after, closed); err != nil {
		return Task{}, err
	}

	if err := tx.Commit(); err != nil {
		return Task{}, fmt.Errorf("提交事务: %w", err)
	}
	return s.Get(id)
}

// Delete 软删除任务，并把一级子任务一并带入回收站。
func (s *Store) Delete(id string, version int) error {
	tx, err := s.pools.Write().Begin()
	if err != nil {
		return fmt.Errorf("开启事务: %w", err)
	}
	defer tx.Rollback()

	cur, err := s.getWith(tx, id, false)
	if err != nil {
		return err
	}
	if cur.Version != version {
		return apierr.New(apierr.VersionConflict, "任务已被修改，请刷新后重试")
	}

	ts := now()
	if _, err := tx.Exec(
		`UPDATE tasks SET deleted_at = ?, deleted_by_task = NULL,
		        version = version + 1, updated_at = ?
		  WHERE id = ? AND deleted_at IS NULL`, ts, ts, id); err != nil {
		return fmt.Errorf("删除任务: %w", err)
	}
	// 记录删除来源，回收站据此显示「随父任务删除」。
	if _, err := tx.Exec(
		`UPDATE tasks SET deleted_at = ?, deleted_by_task = ?,
		        version = version + 1, updated_at = ?
		  WHERE parent_id = ? AND deleted_at IS NULL`, ts, id, ts, id); err != nil {
		return fmt.Errorf("级联删除子任务: %w", err)
	}

	// 删除后从搜索索引移除，避免搜到已删除内容。
	if _, err := tx.Exec(
		`DELETE FROM task_fts WHERE rowid = (SELECT rowid FROM tasks WHERE id = ?)`, id); err != nil {
		return fmt.Errorf("移出搜索索引: %w", err)
	}

	// 进回收站的任务不该再响。父任务与子任务一起作废——否则删掉父任务后，
	// 子任务的提醒会在一个已经看不见的层级上继续触发。
	//
	// 软删除用 closed=true 而不是重排：任务此刻不在界面上了，重排出来的
	// 作业只会在它被恢复前白占队列。恢复时 Restore 会重新对齐。
	if err := s.cancelRemindersForTree(tx, id); err != nil {
		return err
	}
	return tx.Commit()
}

// cancelRemindersForTree 作废一条任务及其一级子任务的提醒作业。
func (s *Store) cancelRemindersForTree(tx *sql.Tx, id string) error {
	if s.reminders == nil {
		return nil
	}
	self, err := s.getWith(tx, id, true)
	if err != nil {
		return err
	}
	if _, err := s.syncReminders(tx, self, true); err != nil {
		return err
	}
	rows, err := tx.Query(
		`SELECT id FROM tasks WHERE parent_id = ? AND deleted_at IS NOT NULL`, id)
	if err != nil {
		return fmt.Errorf("查询子任务: %w", err)
	}
	var kids []string
	for rows.Next() {
		var kid string
		if err := rows.Scan(&kid); err != nil {
			rows.Close()
			return fmt.Errorf("读取子任务: %w", err)
		}
		kids = append(kids, kid)
	}
	rows.Close()
	for _, kid := range kids {
		child, err := s.getWith(tx, kid, true)
		if err != nil {
			return err
		}
		if _, err := s.syncReminders(tx, child, true); err != nil {
			return err
		}
	}
	return nil
}

// Restore 从回收站恢复任务，并一并恢复由它级联删除的子任务。
func (s *Store) Restore(id string) (Task, error) {
	tx, err := s.pools.Write().Begin()
	if err != nil {
		return Task{}, fmt.Errorf("开启事务: %w", err)
	}
	defer tx.Rollback()

	var (
		parentID  sql.NullString
		deleted   sql.NullString
		title     string
		body      string
		projectID string
	)
	err = tx.QueryRow(
		`SELECT parent_id, deleted_at, title, body, project_id FROM tasks WHERE id = ?`, id).
		Scan(&parentID, &deleted, &title, &body, &projectID)
	if errors.Is(err, sql.ErrNoRows) {
		return Task{}, apierr.New(apierr.TaskNotFound, "任务不存在")
	}
	if err != nil {
		return Task{}, fmt.Errorf("读取任务: %w", err)
	}
	if !deleted.Valid {
		return Task{}, apierr.New(apierr.InvalidArgument, "任务未被删除")
	}

	ts := now()

	// 父任务仍在回收站时，单独恢复的子任务提升为原项目的顶层任务。
	if parentID.Valid {
		var parentDeleted sql.NullString
		err := tx.QueryRow(`SELECT deleted_at FROM tasks WHERE id = ?`, parentID.String).Scan(&parentDeleted)
		if errors.Is(err, sql.ErrNoRows) || (err == nil && parentDeleted.Valid) {
			if _, err := tx.Exec(`UPDATE tasks SET parent_id = NULL WHERE id = ?`, id); err != nil {
				return Task{}, fmt.Errorf("提升为顶层任务: %w", err)
			}
		} else if err != nil {
			return Task{}, fmt.Errorf("读取父任务: %w", err)
		}
	}

	// 原项目可能也已删除，此时回到收件箱，避免出现「可见任务挂在不可见项目」。
	var projectDeleted sql.NullString
	err = tx.QueryRow(`SELECT deleted_at FROM projects WHERE id = ?`, projectID).Scan(&projectDeleted)
	if errors.Is(err, sql.ErrNoRows) || (err == nil && projectDeleted.Valid) {
		if err := tx.QueryRow(
			`SELECT id FROM projects WHERE is_inbox = 1 AND deleted_at IS NULL`).Scan(&projectID); err != nil {
			return Task{}, apierr.New(apierr.ProjectNotFound, "收件箱尚未初始化，无法恢复")
		}
		if _, err := tx.Exec(`UPDATE tasks SET project_id = ? WHERE id = ?`, projectID, id); err != nil {
			return Task{}, fmt.Errorf("移回收件箱: %w", err)
		}
	} else if err != nil {
		return Task{}, fmt.Errorf("读取项目: %w", err)
	}

	if _, err := tx.Exec(
		`UPDATE tasks SET deleted_at = NULL, deleted_by_task = NULL,
		        version = version + 1, updated_at = ?
		  WHERE id = ?`, ts, id); err != nil {
		return Task{}, fmt.Errorf("恢复任务: %w", err)
	}
	// 一并恢复随它级联删除的子任务。
	if _, err := tx.Exec(
		`UPDATE tasks SET deleted_at = NULL, deleted_by_task = NULL,
		        version = version + 1, updated_at = ?
		  WHERE deleted_by_task = ? AND deleted_at IS NOT NULL`, ts, id); err != nil {
		return Task{}, fmt.Errorf("恢复子任务: %w", err)
	}

	if err := indexTask(tx, id, title, body); err != nil {
		return Task{}, err
	}

	// 恢复后重新对齐提醒：删除时作业被全部作废，不重排的话，恢复回来的
	// 任务永远不会再响——而用户的操作是「撤销删除」，预期是原样回来。
	// 已经过期的触发时刻由 Compute 算出来仍在过去，调度器按 maxLate
	// 判掉，不会补发一条陈年提醒。
	restored, err := s.getWith(tx, id, false)
	if err != nil {
		return Task{}, err
	}
	if _, err := s.syncReminders(tx, restored, false); err != nil {
		return Task{}, err
	}

	if err := tx.Commit(); err != nil {
		return Task{}, fmt.Errorf("提交事务: %w", err)
	}
	return s.Get(id)
}

// ---- 查询与排序 ----

// SortField 是可排序字段的标识。
type SortField string

const (
	SortCreatedAt    SortField = "createdAt"
	SortUpdatedAt    SortField = "updatedAt"
	SortPlannedStart SortField = "plannedStart"
	SortPlannedEnd   SortField = "plannedEnd"
	SortPriority     SortField = "priority"
	SortTitle        SortField = "title"
)

// sortable 是白名单：只允许六项，避免任意字段排序退化成全表扫描。
// 值是 ORDER BY 中使用的表达式。计划时间用 COALESCE 把空值顶到最后，
// 这样排序键永远非空，游标比较才有一致的全序。
var sortable = map[SortField]string{
	SortCreatedAt:    "t.created_at",
	SortUpdatedAt:    "t.updated_at",
	SortPlannedStart: "COALESCE(t.start_sort, 9223372036854775807)",
	SortPlannedEnd:   "COALESCE(t.end_sort, 9223372036854775807)",
	SortPriority:     "t.priority",
	SortTitle:        "t.title",
}

// ParseSort 校验排序字段，非法值直接报错而不是静默回退。
func ParseSort(field string) (SortField, error) {
	f := SortField(field)
	if _, ok := sortable[f]; !ok {
		return "", apierr.New(apierr.InvalidArgument, "不支持的排序字段").
			WithFields(map[string]string{
				"sort": "只能是 createdAt、updatedAt、plannedStart、plannedEnd、priority 或 title",
			})
	}
	return f, nil
}

// ListFilter 是列表查询的筛选条件。
type ListFilter struct {
	ProjectID   string
	IncludeSub  bool
	Statuses    []Status
	LabelIDs    []string
	Priority    *int
	Search      string
	FromDate    string
	ToDate      string
	OnlyOverdue bool
	Sort        SortField
	Desc        bool
	Limit       int
	Cursor      string
}

const (
	defaultLimit = 50
	maxLimit     = 200

	// maxWindowLimit 是「窗口查询」的独立上限，比列表的 maxLimit 宽一个量级。
	//
	// 两者要分开是因为语义不同：列表查询的分页是正常形态，把上限压到 200
	// 是在逼调用方翻页；而窗口查询根本不分页——日历一次要一整个时间窗口，
	// 窗口里漏一天的内容，用户看到的就是「那天凭空没任务」，而且没有任何
	// 提示可以让他察觉。三个月到半年的窗口里堆到几百条任务是很正常的量级，
	// 拿列表的上限去截它，等于给日历埋一个静默丢数据的坑。
	//
	// 不直接把 maxLimit 调大的原因：那会让 /tasks 这类列表也能一次拉 2000 条，
	// 分页约束形同虚设。上限该跟着「这个接口的调用形态」走，不是全局一个数。
	maxWindowLimit = 2000
)

// ListResult 是分页结果。
type ListResult struct {
	Items      []Task `json:"items"`
	NextCursor string `json:"nextCursor,omitempty"`
	Total      int    `json:"total"`
}

// List 按筛选条件分页查询任务。
//
// 分页使用 (排序键, id) 复合游标而不是偏移量：编辑过程中条目的排序键会变，
// 用 OFFSET 会让同一条记录在两页里重复出现或被跳过。
func (s *Store) List(f ListFilter) (ListResult, error) {
	limit := f.Limit
	if limit <= 0 {
		limit = defaultLimit
	}
	if limit > maxLimit {
		limit = maxLimit
	}

	// 排序字段留空表示使用缺省顺序：未完成优先、计划完成升序。
	// 显式传入 plannedEnd 则是纯按计划完成排序，不带状态前缀。
	defaultOrder := f.Sort == ""
	if defaultOrder {
		f.Sort = SortPlannedEnd
	}
	field, err := ParseSort(string(f.Sort))
	if err != nil {
		return ListResult{}, err
	}
	sortExpr := sortable[field]

	where := []string{"t.deleted_at IS NULL"}
	args := []any{}

	if f.Search != "" {
		// 关键词先转成短语查询；切不出 token 时直接返回空结果。
		expr := search.MatchQuery(f.Search)
		if expr == "" {
			return ListResult{Items: []Task{}}, nil
		}
		where = append(where, "t.rowid IN (SELECT rowid FROM task_fts WHERE task_fts MATCH ?)")
		args = append(args, expr)
	}

	if f.ProjectID != "" {
		if f.IncludeSub {
			ids, err := s.descendantProjects(f.ProjectID)
			if err != nil {
				return ListResult{}, err
			}
			all := append([]string{f.ProjectID}, ids...)
			where = append(where, "t.project_id IN ("+placeholders(len(all))+")")
			for _, id := range all {
				args = append(args, id)
			}
		} else {
			where = append(where, "t.project_id = ?")
			args = append(args, f.ProjectID)
		}
	}

	if len(f.Statuses) > 0 {
		for _, st := range f.Statuses {
			if !st.Valid() {
				return ListResult{}, apierr.New(apierr.InvalidArgument, "状态值无效")
			}
		}
		where = append(where, "t.status IN ("+placeholders(len(f.Statuses))+")")
		for _, st := range f.Statuses {
			args = append(args, string(st))
		}
	}
	if f.Priority != nil {
		where = append(where, "t.priority = ?")
		args = append(args, *f.Priority)
	}
	if len(f.LabelIDs) > 0 {
		where = append(where,
			"EXISTS (SELECT 1 FROM task_labels tl WHERE tl.task_id = t.id AND tl.label_id IN ("+
				placeholders(len(f.LabelIDs))+"))")
		for _, id := range f.LabelIDs {
			args = append(args, id)
		}
	}
	// 日期窗口按计划完成的绝对时刻比较，from 包含、to 排除。
	// 边界用 UTC 零点，调用方负责把用户时区的日期换算好再传。
	if f.FromDate != "" {
		b, err := dateBound(f.FromDate)
		if err != nil {
			return ListResult{}, err
		}
		where = append(where, "t.end_sort >= ?")
		args = append(args, b)
	}
	if f.ToDate != "" {
		b, err := dateBound(f.ToDate)
		if err != nil {
			return ListResult{}, err
		}
		where = append(where, "t.end_sort < ?")
		args = append(args, b)
	}
	if f.OnlyOverdue {
		// 逾期：未完成、有截止时间、已过截止点。
		where = append(where,
			"t.open_first = 1 AND t.end_sort IS NOT NULL AND t.end_sort < ?")
		args = append(args, time.Now().UTC().Unix())
	}

	whereSQL := strings.Join(where, " AND ")

	// 先算总数，供界面显示「共 N 条」。条件与页查询一致。
	var total int
	if err := s.pools.Read().QueryRow(
		`SELECT count(*) FROM tasks t WHERE `+whereSQL, args...).Scan(&total); err != nil {
		return ListResult{}, fmt.Errorf("统计任务: %w", err)
	}

	orderBy, cursorSQL, cursorArgs := buildOrder(sortExpr, f.Desc, defaultOrder, f.Cursor)
	if cursorSQL != "" {
		where = append(where, cursorSQL)
		args = append(args, cursorArgs...)
		whereSQL = strings.Join(where, " AND ")
	}

	q := `SELECT t.id, t.project_id, t.parent_id, t.title, t.body, t.status, t.priority,
	             t.start_kind, t.start_date, t.start_at, t.start_tz,
	             t.end_kind, t.end_date, t.end_at, t.end_tz,
	             t.completed_at, t.completed_due_at, t.canceled_at, t.estimate_minutes,
	             t.version, t.created_at, t.updated_at,
	             ` + sortExpr + ` AS sort_key
	        FROM tasks t
	       WHERE ` + whereSQL + ` ORDER BY ` + orderBy + ` LIMIT ?`
	args = append(args, limit+1)

	rows, err := s.pools.Read().Query(q, args...)
	if err != nil {
		return ListResult{}, fmt.Errorf("查询任务: %w", err)
	}
	defer rows.Close()

	items, keys, err := scanTasks(rows)
	if err != nil {
		return ListResult{}, err
	}

	out := ListResult{Total: total}
	if len(items) > limit {
		items = items[:limit]
		keys = keys[:limit]
		out.NextCursor = encodeCursor(items[len(items)-1], keys[len(keys)-1])
	}
	out.Items = items

	// 一次性把本页所有任务的标签查出来，避免每条一次查询。
	if err := s.attachLabels(out.Items); err != nil {
		return ListResult{}, err
	}

	nowTime := time.Now()
	for i := range out.Items {
		out.Items[i].Overdue = isOverdue(out.Items[i], nowTime)
	}
	return out, nil
}

// WindowQuery 是按时间区间取任务的入参，左闭右开。
//
// 与 List 的 FromDate/ToDate 不同：那两个按「截止点」筛，适合「这段时间
// 到期的任务」；日历和甘特图要的是「这段时间里出现过的任务」，包括
// 起止都在窗口外但跨过窗口的那些。两种语义不能共用一个参数。
type WindowQuery struct {
	// ProjectID 为空表示不限项目。
	ProjectID  string
	IncludeSub bool
	From       time.Time
	To         time.Time
	Limit      int
}

// InWindow 返回与 [From, To) 有交集的任务。
//
// 三种排期情形分开处理，因为它们的比较列不同：
//
//   - 两端都有：区间重叠，start_sort < to AND end_sort > from；
//   - 只有截止：落在那一格，end_sort > from AND end_sort <= to；
//   - 只有开始：同样落在那一格，start_sort >= from AND start_sort < to。
//
// 只用 end_sort 一条区间条件会把「只有开始」的任务整批漏掉
// ——在日历上它们本该显示在开始那一天。
func (s *Store) InWindow(q WindowQuery) ([]Task, error) {
	if !q.From.Before(q.To) {
		return nil, apierr.New(apierr.InvalidArgument, "窗口的起点必须早于终点")
	}
	limit := q.Limit
	if limit <= 0 {
		limit = defaultLimit
	}
	if limit > maxWindowLimit {
		limit = maxWindowLimit
	}

	fromSec := q.From.UTC().Unix()
	toSec := q.To.UTC().Unix()

	where := []string{
		"t.deleted_at IS NULL",
		`((t.start_sort IS NOT NULL AND t.end_sort IS NOT NULL
		   AND t.start_sort < ? AND t.end_sort > ?)
		  OR (t.start_sort IS NULL AND t.end_sort IS NOT NULL
		      AND t.end_sort > ? AND t.end_sort <= ?)
		  OR (t.start_sort IS NOT NULL AND t.end_sort IS NULL
		      AND t.start_sort >= ? AND t.start_sort < ?))`,
	}
	args := []any{toSec, fromSec, fromSec, toSec, fromSec, toSec}

	ids, err := s.projectScope(q.ProjectID, q.IncludeSub)
	if err != nil {
		return nil, err
	}
	if len(ids) > 0 {
		where = append(where, "t.project_id IN ("+placeholders(len(ids))+")")
		for _, id := range ids {
			args = append(args, id)
		}
	}

	whereSQL := strings.Join(where, " AND ")
	orderBy := `ORDER BY COALESCE(t.start_sort, t.end_sort) ASC, t.id ASC`

	q2 := `SELECT t.id, t.project_id, t.parent_id, t.title, t.body, t.status, t.priority,
	              t.start_kind, t.start_date, t.start_at, t.start_tz,
	              t.end_kind, t.end_date, t.end_at, t.end_tz,
	              t.completed_at, t.completed_due_at, t.canceled_at, t.estimate_minutes,
	              t.version, t.created_at, t.updated_at,
	              COALESCE(t.start_sort, t.end_sort) AS sort_key
	         FROM tasks t
	        WHERE ` + whereSQL + ` ` + orderBy + ` LIMIT ?`
	args = append(args, limit)

	rows, err := s.pools.Read().Query(q2, args...)
	if err != nil {
		return nil, fmt.Errorf("查询窗口任务: %w", err)
	}
	defer rows.Close()

	items, _, err := scanTasks(rows)
	if err != nil {
		return nil, err
	}
	if err := s.attachLabels(items); err != nil {
		return nil, err
	}
	nowTime := time.Now()
	for i := range items {
		items[i].Overdue = isOverdue(items[i], nowTime)
	}
	return items, nil
}

// projectScope 返回要筛的项目 id 列表。空表示不过滤。
func (s *Store) projectScope(projectID string, includeSub bool) ([]string, error) {
	if projectID == "" {
		return nil, nil
	}
	if !includeSub {
		return []string{projectID}, nil
	}
	ids, err := s.descendantProjects(projectID)
	if err != nil {
		return nil, err
	}
	return append([]string{projectID}, ids...), nil
}

// attachLabels 为一批任务填充标签。用一条 JOIN 查询代替逐条读取。
func (s *Store) attachLabels(items []Task) error {
	if len(items) == 0 {
		return nil
	}
	args := make([]any, len(items))
	index := make(map[string]int, len(items))
	for i, it := range items {
		args[i] = it.ID
		index[it.ID] = i
	}

	rows, err := s.pools.Read().Query(
		`SELECT tl.task_id, l.id, l.name, IFNULL(l.color,''), l.version
		   FROM task_labels tl JOIN labels l ON l.id = tl.label_id
		  WHERE tl.task_id IN (`+placeholders(len(items))+`)
		  ORDER BY l.name`, args...)
	if err != nil {
		return fmt.Errorf("读取标签: %w", err)
	}
	defer rows.Close()

	for rows.Next() {
		var taskID string
		var l Label
		if err := rows.Scan(&taskID, &l.ID, &l.Name, &l.Color, &l.Version); err != nil {
			return fmt.Errorf("读取标签行: %w", err)
		}
		if i, ok := index[taskID]; ok {
			items[i].Labels = append(items[i].Labels, l)
		}
	}
	return rows.Err()
}

// buildOrder 生成 ORDER BY 与游标过滤条件。
//
// defaultOrder 为真时在排序前加「未完成优先」。这个前缀只在调用方
// 没有指定排序字段时使用；用户显式选了 plannedEnd 就不该再被状态分组打断。
func buildOrder(sortExpr string, desc, defaultOrder bool, rawCursor string) (orderBy, cursorSQL string, cursorArgs []any) {
	dir := "ASC"
	cmp := ">"
	if desc {
		dir = "DESC"
		cmp = "<"
	}

	parts := []string{sortExpr + " " + dir, "t.id " + dir}
	if defaultOrder {
		// open_first 为 1 表示未完成，用 DESC 让它排在前面。
		parts = append([]string{"t.open_first DESC"}, parts...)
	}
	orderBy = strings.Join(parts, ", ")

	if rawCursor == "" {
		return orderBy, "", nil
	}
	cur, err := decodeCursor(rawCursor)
	if err != nil {
		// 游标非法时忽略它，从头开始，而不是让整页请求失败。
		return orderBy, "", nil
	}

	// (k > v) OR (k = v AND id > i)。sortExpr 已用 COALESCE 处理空值，无需再判 NULL。
	if defaultOrder {
		cursorSQL = "(t.open_first = ? AND (" + sortExpr + " " + cmp + " ? OR (" +
			sortExpr + " = ? AND t.id " + cmp + " ?)))"
		cursorArgs = []any{cur.OpenFirst, cur.Value, cur.Value, cur.ID}
	} else {
		cursorSQL = "(" + sortExpr + " " + cmp + " ? OR (" + sortExpr + " = ? AND t.id " + cmp + " ?))"
		cursorArgs = []any{cur.Value, cur.Value, cur.ID}
	}
	return orderBy, cursorSQL, cursorArgs
}

// ---- 内部辅助 ----

// sortColumns 是写入 start_sort/end_sort 的绝对秒数。
// 日期型按本地零点与次日零点换算，分钟型取精确时刻。
type sortPair struct {
	start any
	end   any
}

func sortColumns(start, end *plan.Value) sortPair {
	var p sortPair
	if start != nil {
		if t, err := start.StartInstant(); err == nil {
			p.start = t.UTC().Unix()
		}
	}
	if end != nil {
		if t, err := end.DueInstant(); err == nil {
			p.end = t.UTC().Unix()
		}
	}
	return p
}

func dateBound(date string) (int64, error) {
	t, err := time.Parse("2006-01-02", date)
	if err != nil {
		return 0, apierr.New(apierr.InvalidArgument, "日期格式应为 YYYY-MM-DD: "+date).
			WithFields(map[string]string{"date": "格式应为 YYYY-MM-DD"})
	}
	return t.Unix(), nil
}

func kindOf(v *plan.Value) any {
	if v == nil {
		return nil
	}
	return string(v.Kind)
}
func dateOf(v *plan.Value) any {
	if v == nil || v.Date == "" {
		return nil
	}
	return v.Date
}
func atOf(v *plan.Value) any {
	if v == nil || v.At == "" {
		return nil
	}
	return v.At
}
func tzOf(v *plan.Value) any {
	if v == nil {
		return nil
	}
	return v.TZ
}

func normalizeTitle(raw string) (string, error) {
	title := strings.TrimSpace(raw)
	if title == "" {
		return "", apierr.New(apierr.TaskTitleRequired, "任务标题不能为空").
			WithFields(map[string]string{"title": "必填"})
	}
	if len([]rune(title)) > 500 {
		return "", apierr.New(apierr.InvalidArgument, "任务标题不能超过 500 字").
			WithFields(map[string]string{"title": "最多 500 字"})
	}
	return title, nil
}

// validateRange 校验起止顺序。日期与分钟两种精度混用时按绝对时刻比较。
func validateRange(start, end *plan.Value) (*plan.Value, *plan.Value, error) {
	if start == nil || end == nil {
		return start, end, nil
	}
	st, err := start.StartInstant()
	if err != nil {
		return nil, nil, apierr.Wrap(apierr.TaskInvalidRange, "计划开始时间无效", err)
	}
	en, err := end.DueInstant()
	if err != nil {
		return nil, nil, apierr.Wrap(apierr.TaskInvalidRange, "计划完成时间无效", err)
	}
	if en.Before(st) {
		return nil, nil, apierr.New(apierr.TaskInvalidRange, "计划完成时间不能早于计划开始时间").
			WithFields(map[string]string{"plannedEnd": "不能早于计划开始时间"})
	}
	return start, end, nil
}

func ensureLiveProject(tx *sql.Tx, projectID string) error {
	var deleted sql.NullString
	err := tx.QueryRow(`SELECT deleted_at FROM projects WHERE id = ?`, projectID).Scan(&deleted)
	if errors.Is(err, sql.ErrNoRows) {
		return apierr.New(apierr.ProjectNotFound, "项目不存在")
	}
	if err != nil {
		return fmt.Errorf("读取项目: %w", err)
	}
	if deleted.Valid {
		return apierr.New(apierr.ProjectNotFound, "项目已在回收站")
	}
	return nil
}

// ensureSubtachable 校验父任务：存在、未删除、同项目、且本身不是子任务。
func ensureSubtachable(tx *sql.Tx, parentID, projectID string) error {
	var (
		parentProject string
		parentParent  sql.NullString
		deleted       sql.NullString
	)
	err := tx.QueryRow(
		`SELECT project_id, parent_id, deleted_at FROM tasks WHERE id = ?`, parentID).
		Scan(&parentProject, &parentParent, &deleted)
	if errors.Is(err, sql.ErrNoRows) {
		return apierr.New(apierr.TaskNotFound, "父任务不存在")
	}
	if err != nil {
		return fmt.Errorf("读取父任务: %w", err)
	}
	if deleted.Valid {
		return apierr.New(apierr.TaskNotFound, "父任务已在回收站")
	}
	if parentProject != projectID {
		return apierr.New(apierr.TaskParentCrossProject, "父子任务必须属于同一个项目")
	}
	if parentParent.Valid {
		// 只允许一级子任务。
		return apierr.New(apierr.TaskNestedSubtask, "子任务下不能再建子任务")
	}
	return nil
}

// getWith 用一个可复用的事务或连接读取任务。
func (s *Store) getWith(q queryer, id string, includeDeleted bool) (Task, error) {
	sqlText := `SELECT id, project_id, parent_id, title, body, status, priority,
	                   start_kind, start_date, start_at, start_tz,
	                   end_kind, end_date, end_at, end_tz,
	                   completed_at, completed_due_at, canceled_at, estimate_minutes,
	                   version, created_at, updated_at
	              FROM tasks WHERE id = ?`
	if !includeDeleted {
		sqlText += ` AND deleted_at IS NULL`
	}

	var (
		t                           Task
		status                      string
		parentID                    sql.NullString
		sk, sd, sa, stz             sql.NullString
		ek, ed, ea, etz             sql.NullString
		completedAt, completedDueAt sql.NullString
		canceledAt                  sql.NullString
		estimate                    sql.NullInt64
	)
	err := q.QueryRow(sqlText, id).Scan(
		&t.ID, &t.ProjectID, &parentID, &t.Title, &t.Body, &status, &t.Priority,
		&sk, &sd, &sa, &stz,
		&ek, &ed, &ea, &etz,
		&completedAt, &completedDueAt, &canceledAt, &estimate,
		&t.Version, &t.CreatedAt, &t.UpdatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return Task{}, apierr.New(apierr.TaskNotFound, "任务不存在")
	}
	if err != nil {
		return Task{}, fmt.Errorf("读取任务: %w", err)
	}

	t.Status = Status(status)
	if parentID.Valid {
		v := parentID.String
		t.ParentID = &v
	}
	t.PlannedStart = makePlan(sk, sd, sa, stz)
	t.PlannedEnd = makePlan(ek, ed, ea, etz)
	if completedAt.Valid {
		v := completedAt.String
		t.CompletedAt = &v
	}
	if completedDueAt.Valid {
		v := completedDueAt.String
		t.CompletedDueAt = &v
	}
	if canceledAt.Valid {
		v := canceledAt.String
		t.CanceledAt = &v
	}
	if estimate.Valid {
		v := int(estimate.Int64)
		t.EstimateMinutes = &v
	}
	return t, nil
}

type queryer interface {
	QueryRow(query string, args ...any) *sql.Row
	Query(query string, args ...any) (*sql.Rows, error)
	Exec(query string, args ...any) (sql.Result, error)
}

func makePlan(kind, date, at, tz sql.NullString) *plan.Value {
	if !kind.Valid || kind.String == "" {
		return nil
	}
	v := plan.Value{Kind: plan.Kind(kind.String), Date: date.String, At: at.String, TZ: tz.String}
	return &v
}

// MakePlan 供其它包从数据库列还原计划时间，避免各写一份扫描逻辑。
func MakePlan(kind, date, at, tz string) *plan.Value {
	if kind == "" {
		return nil
	}
	v := plan.Value{Kind: plan.Kind(kind), Date: date, At: at, TZ: tz}
	return &v
}

// IsOverdue 判断任务在给定时刻是否逾期：未完成且有截止点、且已过截止时刻。
// 导出是为了让「我的一天」和列表用同一套判定，避免两处口径漂移。
func IsOverdue(t Task, at time.Time) bool { return isOverdue(t, at) }

func scanTasks(rows *sql.Rows) ([]Task, []any, error) {
	out := []Task{}
	keys := []any{}
	for rows.Next() {
		var (
			t                           Task
			status                      string
			parentID                    sql.NullString
			sk, sd, sa, stz             sql.NullString
			ek, ed, ea, etz             sql.NullString
			completedAt, completedDueAt sql.NullString
			canceledAt                  sql.NullString
			estimate                    sql.NullInt64
			sortKey                     any
		)
		if err := rows.Scan(
			&t.ID, &t.ProjectID, &parentID, &t.Title, &t.Body, &status, &t.Priority,
			&sk, &sd, &sa, &stz,
			&ek, &ed, &ea, &etz,
			&completedAt, &completedDueAt, &canceledAt, &estimate,
			&t.Version, &t.CreatedAt, &t.UpdatedAt, &sortKey); err != nil {
			return nil, nil, fmt.Errorf("读取任务行: %w", err)
		}
		t.Status = Status(status)
		if parentID.Valid {
			v := parentID.String
			t.ParentID = &v
		}
		t.PlannedStart = makePlan(sk, sd, sa, stz)
		t.PlannedEnd = makePlan(ek, ed, ea, etz)
		if completedAt.Valid {
			v := completedAt.String
			t.CompletedAt = &v
		}
		if completedDueAt.Valid {
			v := completedDueAt.String
			t.CompletedDueAt = &v
		}
		if canceledAt.Valid {
			v := canceledAt.String
			t.CanceledAt = &v
		}
		if estimate.Valid {
			v := int(estimate.Int64)
			t.EstimateMinutes = &v
		}
		out = append(out, t)
		keys = append(keys, sortKey)
	}
	return out, keys, rows.Err()
}

func (s *Store) descendantProjects(id string) ([]string, error) {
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

// isOverdue 判断任务是否逾期：未完成、有截止时间、已过截止点。
func isOverdue(t Task, at time.Time) bool {
	if !t.Status.IsOpen() || t.PlannedEnd == nil {
		return false
	}
	due, err := t.PlannedEnd.DueInstant()
	if err != nil {
		return false
	}
	return at.After(due)
}

func (s *Store) labelsOf(taskID string) ([]Label, error) {
	rows, err := s.pools.Read().Query(
		`SELECT l.id, l.name, IFNULL(l.color,''), l.version
		   FROM labels l JOIN task_labels tl ON tl.label_id = l.id
		  WHERE tl.task_id = ? ORDER BY l.name`, taskID)
	if err != nil {
		return nil, fmt.Errorf("读取标签: %w", err)
	}
	defer rows.Close()

	out := []Label{}
	for rows.Next() {
		var l Label
		if err := rows.Scan(&l.ID, &l.Name, &l.Color, &l.Version); err != nil {
			return nil, err
		}
		out = append(out, l)
	}
	return out, rows.Err()
}

func setLabels(tx *sql.Tx, taskID string, ids []string) error {
	if _, err := tx.Exec(`DELETE FROM task_labels WHERE task_id = ?`, taskID); err != nil {
		return fmt.Errorf("清除标签: %w", err)
	}
	if len(ids) == 0 {
		return nil
	}
	seen := map[string]bool{}
	for _, id := range ids {
		if seen[id] {
			continue
		}
		seen[id] = true
		if _, err := tx.Exec(
			`INSERT INTO task_labels(task_id, label_id) VALUES (?, ?)
			 ON CONFLICT DO NOTHING`, taskID, id); err != nil {
			return apierr.New(apierr.InvalidArgument, "标签不存在: "+id)
		}
	}
	return nil
}

// indexTask 在同一事务内更新搜索索引，保证索引与正文不会出现不一致的窗口。
func indexTask(tx *sql.Tx, taskID, title, body string) error {
	var rowid int64
	if err := tx.QueryRow(`SELECT rowid FROM tasks WHERE id = ?`, taskID).Scan(&rowid); err != nil {
		return fmt.Errorf("读取任务 rowid: %w", err)
	}
	if _, err := tx.Exec(`DELETE FROM task_fts WHERE rowid = ?`, rowid); err != nil {
		return fmt.Errorf("清理旧索引: %w", err)
	}
	if _, err := tx.Exec(`INSERT INTO task_fts(rowid, content) VALUES (?, ?)`,
		rowid, search.Index(title, body)); err != nil {
		return fmt.Errorf("写入搜索索引: %w", err)
	}
	return nil
}

// fillChildCounts 填入子任务统计，供详情页显示「3/5 已完成」。
func (s *Store) fillChildCounts(t *Task) {
	var total, done int
	err := s.pools.Read().QueryRow(
		`SELECT count(*), IFNULL(SUM(CASE WHEN status = 'completed' THEN 1 ELSE 0 END), 0)
		   FROM tasks WHERE parent_id = ? AND deleted_at IS NULL`, t.ID).Scan(&total, &done)
	if err != nil {
		return
	}
	t.ChildCount = total
	t.DoneChildCount = done
}

func placeholders(n int) string {
	if n <= 0 {
		return ""
	}
	return strings.TrimSuffix(strings.Repeat("?,", n), ",")
}

// ---- 游标 ----

type cursor struct {
	OpenFirst int
	Value     any
	ID        string
}

// encodeCursor 把当前行的排序键与 ID 编成不透明字符串。
// 排序键直接取自查询里算出的 sort_key，避免客户端和数据库各算一遍导致不一致。
//
// 需保留类型信息：priority 与两个时间列是整数，标题是字符串。
// 若统一转成字符串回传，SQLite 在 (整数列 > '字符串') 时按类型序比较，
// 会得到恒真或恒假的结果，翻页就停住或跳过整段。
func encodeCursor(t Task, sortKey any) string {
	openFirst := 1
	if !t.Status.IsOpen() {
		openFirst = 0
	}

	var kind, val string
	switch v := sortKey.(type) {
	case int64:
		kind, val = "i", fmt.Sprint(v)
	case float64:
		kind, val = "i", fmt.Sprint(int64(v))
	case string:
		kind, val = "s", v
	case []byte:
		kind, val = "s", string(v)
	default:
		kind, val = "s", fmt.Sprint(v)
	}

	// 拼好后整体做 URL 安全的 base64，游标会出现在查询参数里，
	// 不能带分隔符或控制字符。编码后只含字母数字与 -_，无需再次转义。
	raw := fmt.Sprintf("%d\x1f%s\x1f%s\x1f%s", openFirst, kind, val, t.ID)
	return base64.RawURLEncoding.EncodeToString([]byte(raw))
}

func decodeCursor(raw string) (cursor, error) {
	// 兼容未编码的原始格式，便于调试和旧数据。
	decoded, err := base64.RawURLEncoding.DecodeString(raw)
	if err != nil {
		decoded = []byte(raw)
	}

	parts := strings.SplitN(string(decoded), "\x1f", 4)
	if len(parts) != 4 {
		return cursor{}, apierr.New(apierr.InvalidArgument, "分页游标格式无效")
	}
	var openFirst int
	if _, err := fmt.Sscan(parts[0], &openFirst); err != nil {
		return cursor{}, apierr.New(apierr.InvalidArgument, "分页游标格式无效")
	}

	var value any = parts[2]
	if parts[1] == "i" {
		var n int64
		if _, err := fmt.Sscan(parts[2], &n); err != nil {
			return cursor{}, apierr.New(apierr.InvalidArgument, "分页游标格式无效")
		}
		value = n
	}
	return cursor{OpenFirst: openFirst, Value: value, ID: parts[3]}, nil
}

// SortServices 返回可排序字段列表，供前端渲染排序菜单。
func SortServices() []string {
	out := make([]string, 0, len(sortable))
	for f := range sortable {
		out = append(out, string(f))
	}
	sort.Strings(out)
	return out
}
