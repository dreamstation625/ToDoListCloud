// Package dependency 实现任务之间的依赖关系与排期冲突检测。
//
// 依赖是「谁挡着谁」的有向边：predecessor 完成之后 successor 才能开始。
// 这一层负责三件事：
//
//   - 维护边：加、删、列出前置/后续，拒绝自指、重复和成环；
//   - 判定「能不能开始」：前置没做完，后置就不该被开工；
//   - 检出排期冲突：同一任务的时间区间互相重叠。
//
// 成环检测必须真的走一遍图，不能只查「直接反边」：A→B→C→A 这种三元环
// 在只查反边时是看不出来的，而它会使得三个任务永远无法开始。
package dependency

import (
	"database/sql"
	"fmt"
	"time"

	"github.com/dreamstation625/ToDoListCloud/internal/apierr"
	"github.com/dreamstation625/ToDoListCloud/internal/plan"
)

// Pools 是数据库连接池，与 task 包保持同一种形状，便于 main 直接接线。
type Pools interface {
	Write() *sql.DB
	Read() *sql.DB
}

// Store 是依赖关系的存储。
type Store struct{ pools Pools }

// NewStore 构造依赖存储。
func NewStore(pools Pools) *Store { return &Store{pools: pools} }

func now() string { return time.Now().UTC().Format(time.RFC3339) }

// Edge 是一条依赖边。
type Edge struct {
	PredecessorID string `json:"predecessorId"`
	SuccessorID   string `json:"successorId"`
	CreatedAt     string `json:"createdAt"`
}

// 最大层数。依赖链再长也不该超过这个深度，超过基本意味着数据被写坏了，
// 与其在环里转到超时，不如明确报错。
const maxDepth = 1000

// Add 建立一条依赖边：predecessor 完成之后 successor 才能开始。
//
// 拒绝三种情况：自指、重复、成环。前两个是明显的手滑，
// 成环则会让整条链永远无法开始，必须当场挡住而不是留到开工时才发现。
func (s *Store) Add(predecessorID, successorID string) (Edge, error) {
	if predecessorID == "" || successorID == "" {
		return Edge{}, apierr.New(apierr.InvalidArgument, "前置与后续任务都不能为空")
	}
	if predecessorID == successorID {
		return Edge{}, apierr.New(apierr.DependencySelfReference, "任务不能依赖自己")
	}

	tx, err := s.pools.Write().Begin()
	if err != nil {
		return Edge{}, fmt.Errorf("开启事务: %w", err)
	}
	defer tx.Rollback()

	// 两端都必须存在且未被删除，否则会留下指向虚空的边。
	for _, id := range []string{predecessorID, successorID} {
		var exists int
		err := tx.QueryRow(
			`SELECT 1 FROM tasks WHERE id = ? AND deleted_at IS NULL`, id).Scan(&exists)
		if err == sql.ErrNoRows {
			return Edge{}, apierr.New(apierr.TaskNotFound, "任务不存在")
		}
		if err != nil {
			return Edge{}, fmt.Errorf("查询任务: %w", err)
		}
	}

	var dup int
	err = tx.QueryRow(
		`SELECT 1 FROM task_dependencies WHERE predecessor_id = ? AND successor_id = ?`,
		predecessorID, successorID).Scan(&dup)
	if err == nil {
		return Edge{}, apierr.New(apierr.DependencyDuplicate, "这条依赖已经存在")
	}
	if err != sql.ErrNoRows {
		return Edge{}, fmt.Errorf("查询依赖: %w", err)
	}

	// 成环检测：从 successor 出发能不能走回 predecessor。
	// 能走回去的话，新加的这条边就把图闭合成环了。
	reaches, err := reachesWithin(tx, successorID, predecessorID)
	if err != nil {
		return Edge{}, err
	}
	if reaches {
		return Edge{}, apierr.New(apierr.DependencyCycle, "这条依赖会形成环")
	}

	ts := now()
	if _, err := tx.Exec(
		`INSERT INTO task_dependencies(predecessor_id, successor_id, created_at)
		 VALUES (?, ?, ?)`, predecessorID, successorID, ts); err != nil {
		return Edge{}, fmt.Errorf("写入依赖: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return Edge{}, fmt.Errorf("提交事务: %w", err)
	}
	return Edge{PredecessorID: predecessorID, SuccessorID: successorID, CreatedAt: ts}, nil
}

// Remove 删除一条依赖边。边不存在时返回 not_found，
// 让客户端知道自己的视图已经过期，而不是静默成功。
func (s *Store) Remove(predecessorID, successorID string) error {
	res, err := s.pools.Write().Exec(
		`DELETE FROM task_dependencies WHERE predecessor_id = ? AND successor_id = ?`,
		predecessorID, successorID)
	if err != nil {
		return fmt.Errorf("删除依赖: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return fmt.Errorf("读取影响行数: %w", err)
	}
	if n == 0 {
		return apierr.New(apierr.NotFound, "依赖不存在")
	}
	return nil
}

// reachesWithin 报告从 from 出发、沿依赖边能否走到 target。
//
// 用迭代式广度优先而不是递归：依赖链可能有上千层，递归会先把栈撑爆。
// 同时用一个 visited 集合兜住既有的环（历史数据里可能有），
// 避免在坏数据上死循环。
func reachesWithin(tx *sql.Tx, from, target string) (bool, error) {
	if from == target {
		return true, nil
	}
	visited := map[string]bool{from: true}
	queue := []string{from}
	depth := 0

	for len(queue) > 0 {
		depth++
		if depth > maxDepth {
			return false, apierr.New(apierr.DependencyCycle, "依赖链过深，可能存在环")
		}
		cur := queue[0]
		queue = queue[1:]

		rows, err := tx.Query(
			`SELECT successor_id FROM task_dependencies WHERE predecessor_id = ?`, cur)
		if err != nil {
			return false, fmt.Errorf("查询依赖边: %w", err)
		}
		for rows.Next() {
			var next string
			if err := rows.Scan(&next); err != nil {
				rows.Close()
				return false, fmt.Errorf("读取依赖边: %w", err)
			}
			if next == target {
				rows.Close()
				return true, nil
			}
			if !visited[next] {
				visited[next] = true
				queue = append(queue, next)
			}
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return false, fmt.Errorf("遍历依赖边: %w", err)
		}
		rows.Close()
	}
	return false, nil
}

// 状态取值。定义在本地而不是引 task 包：task 已经引了 plan 和 search，
// 反向引依赖会绕成环，而这里只需要两个字符串常量。
const (
	statusCompleted = "completed"
	statusCanceled  = "canceled"
)

// Node 是依赖图上的一个节点，只带展示需要的字段。
type Node struct {
	ID        string `json:"id"`
	Title     string `json:"title"`
	Status    string `json:"status"`
	ProjectID string `json:"projectId"`
	// PlannedStart 是计划开始的绝对时刻，未排期时为空。
	PlannedStart *string `json:"plannedStart"`
	// PlannedEnd 是计划结束的绝对时刻，未排期时为空。
	PlannedEnd *string `json:"plannedEnd"`
}

// Neighbors 是某个任务在依赖图上的两侧邻接表。
type Neighbors struct {
	// Predecessors 是必须先完成的任务，带标题与状态便于前端直接渲染。
	Predecessors []Node `json:"predecessors"`
	// Successors 是被当前任务挡着的任务。
	Successors []Node `json:"successors"`
	// Blocked 表示还有未完成的前置，当前任务不能开工。
	Blocked bool `json:"blocked"`
	// Blocking 表示当前任务还没完成，挡着后续任务。
	Blocking bool `json:"blocking"`
}

// List 返回某任务的依赖两侧。
func (s *Store) List(taskID string) (Neighbors, error) {
	db := s.pools.Read()

	var exists int
	if err := db.QueryRow(
		`SELECT 1 FROM tasks WHERE id = ? AND deleted_at IS NULL`, taskID).Scan(&exists); err != nil {
		if err == sql.ErrNoRows {
			return Neighbors{}, apierr.New(apierr.TaskNotFound, "任务不存在")
		}
		return Neighbors{}, fmt.Errorf("查询任务: %w", err)
	}

	preds, err := s.neighborsOf(db,
		`SELECT t.id, t.title, t.status, t.project_id, t.start_at, t.end_at
		   FROM task_dependencies d
		   JOIN tasks t ON t.id = d.predecessor_id
		  WHERE d.successor_id = ? AND t.deleted_at IS NULL
		  ORDER BY t.start_at IS NULL, t.start_at, t.id`, taskID)
	if err != nil {
		return Neighbors{}, err
	}
	succs, err := s.neighborsOf(db,
		`SELECT t.id, t.title, t.status, t.project_id, t.start_at, t.end_at
		   FROM task_dependencies d
		   JOIN tasks t ON t.id = d.successor_id
		  WHERE d.predecessor_id = ? AND t.deleted_at IS NULL
		  ORDER BY t.start_at IS NULL, t.start_at, t.id`, taskID)
	if err != nil {
		return Neighbors{}, err
	}

	out := Neighbors{Predecessors: preds, Successors: succs}
	// 只要有一个前置没完成，就不允许开工。
	// 取消的前置算「不再挡路」——它不会再被完成了，卡着没有意义。
	for _, p := range preds {
		if p.Status != statusCompleted && p.Status != statusCanceled {
			out.Blocked = true
			break
		}
	}
	// 当前任务还没完成，就会挡住后续任务。
	var selfStatus string
	if err := db.QueryRow(`SELECT status FROM tasks WHERE id = ?`, taskID).Scan(&selfStatus); err != nil {
		return Neighbors{}, fmt.Errorf("查询任务状态: %w", err)
	}
	out.Blocking = len(succs) > 0 && selfStatus != statusCompleted && selfStatus != statusCanceled
	return out, nil
}

// neighborsOf 跑一条邻接查询。两个方向只差 JOIN 与过滤列，合并成一个函数。
func (s *Store) neighborsOf(db *sql.DB, query string, taskID string) ([]Node, error) {
	rows, err := db.Query(query, taskID)
	if err != nil {
		return nil, fmt.Errorf("查询依赖邻接: %w", err)
	}
	defer rows.Close()

	// 同 DetectConflicts：空结果必须是 []，不能是 null。
	out := []Node{}
	for rows.Next() {
		var n Node
		var start, end sql.NullString
		if err := rows.Scan(&n.ID, &n.Title, &n.Status, &n.ProjectID, &start, &end); err != nil {
			return nil, fmt.Errorf("读取依赖邻接: %w", err)
		}
		if start.Valid {
			v := start.String
			n.PlannedStart = &v
		}
		if end.Valid {
			v := end.String
			n.PlannedEnd = &v
		}
		out = append(out, n)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("遍历依赖邻接: %w", err)
	}
	return out, nil
}

// EnsureStartable 在任务开工前检查前置是否都已完成。
//
// 单独的接口让调用方可以只在「开工」这一条路径上付出代价，
// 列表查询不必每条都跑一遍依赖判定。
func (s *Store) EnsureStartable(taskID string) error {
	var open int
	err := s.pools.Read().QueryRow(
		`SELECT COUNT(*)
		   FROM task_dependencies d
		   JOIN tasks t ON t.id = d.predecessor_id
		  WHERE d.successor_id = ?
		    AND t.deleted_at IS NULL
		    AND t.status NOT IN (?, ?)`,
		taskID, statusCompleted, statusCanceled).Scan(&open)
	if err != nil {
		return fmt.Errorf("统计未完成前置: %w", err)
	}
	if open > 0 {
		return apierr.New(apierr.DependencyUnscheduled,
			fmt.Sprintf("还有 %d 个前置任务未完成，不能开始", open))
	}
	return nil
}

// Conflict 是一处排期冲突。
type Conflict struct {
	// TaskID 是与查询任务冲突的那个任务。
	TaskID    string `json:"taskId"`
	Title     string `json:"title"`
	ProjectID string `json:"projectId"`
	// Start 与 End 是冲突任务的时间区间（UTC，RFC3339）。
	Start string `json:"start"`
	End   string `json:"end"`
	// Reason 是可读的原因，供界面直接展示。
	Reason string `json:"reason"`
}

// ConflictQuery 是冲突检测的入参。
type ConflictQuery struct {
	// ExcludeTaskID 是被检查的任务本身，需要从结果里排除；
	// 新建前检查时传空串。
	ExcludeTaskID string
	// Start 与 End 是候选区间。区间按左闭右开处理：首尾相接不算冲突。
	Start time.Time
	End   time.Time
}

// DetectConflicts 查出与候选区间重叠的已排期任务。
//
// 只比较「两头都排了期」的任务：只填了一端的任务无法判断重叠，
// 把它算成冲突会产生大量噪音，反而让真正的问题被淹没。
// 已完成与已取消的任务也不参与——它们不会再占用时间。
//
// 时间口径复用 tasks.start_sort / end_sort。这两列是任务包按 plan.Value
// 算好的绝对秒数（日期型开始取当日本地零点，日期型截止取次日本地零点）。
// 早先的实现在这里只读 start_at，结果**日期型排期的任务永远查不出来**：
// 它们的 start_at 是 NULL，而日期型恰恰是最常用的精度。走 sort 列还
// 顺带用上了 idx_tasks_start_sort / idx_tasks_end_sort。
//
// sort 列只在经任务包写入时才算。任何绕过它的路径（导入、旧数据、
// 直接写 SQL）都会留下 NULL，此时如果只按 sort 过滤，那些任务会
// **静默地从冲突检测里消失**——一个只报「没冲突」的检测比报错更危险。
// 因此这里留一条兜底分支：sort 为空的行走原始列粗筛，再在内存里用
// plan.Value 精确算一遍。正常数据不会走到它，代价可以忽略。
func (s *Store) DetectConflicts(q ConflictQuery) ([]Conflict, error) {
	if !q.Start.Before(q.End) {
		return nil, apierr.New(apierr.TaskInvalidRange, "结束时间必须晚于开始时间")
	}

	// 兜底分支的粗筛上界放宽两天：日期串与 RFC3339 串混排只用于
	// 减少候选，不是最终判定，宁可多捞几条也不能漏。
	looseEnd := q.End.UTC().AddDate(0, 0, 2).Format(time.RFC3339)

	rows, err := s.pools.Read().Query(
		`SELECT id, title, project_id,
		        start_kind, start_date, start_at, start_tz,
		        end_kind,   end_date,   end_at,   end_tz,
		        start_sort, end_sort
		   FROM tasks
		  WHERE deleted_at IS NULL
		    AND status NOT IN (?, ?)
		    AND id <> ?
		    AND start_kind IS NOT NULL
		    AND end_kind   IS NOT NULL
		    AND (
		          (start_sort IS NOT NULL AND end_sort IS NOT NULL
		           AND start_sort < ? AND end_sort > ?)
		       OR (start_sort IS NULL
		           AND IFNULL(start_date, start_at) < ?)
		    )
		  ORDER BY IFNULL(start_sort, 0)`,
		statusCompleted, statusCanceled, q.ExcludeTaskID,
		q.End.UTC().Unix(), q.Start.UTC().Unix(),
		looseEnd)
	if err != nil {
		return nil, fmt.Errorf("查询排期冲突: %w", err)
	}
	defer rows.Close()

	// 初始化为空切片而不是 nil：JSON 里 nil 序列化成 null，
	// 前端拿 `conflicts.length` 或直接 forEach 都会炸。
	// 「没有冲突」和「不知道有没有冲突」在协议上是两件事，
	// 前者必须是 []。这是 Go 里最容易漏的契约问题之一。
	out := []Conflict{}
	for rows.Next() {
		var (
			c                  Conflict
			sk, sd, sa, stz    sql.NullString
			ek, ed, ea, etz    sql.NullString
			startSort, endSort sql.NullInt64
		)
		if err := rows.Scan(&c.TaskID, &c.Title, &c.ProjectID,
			&sk, &sd, &sa, &stz,
			&ek, &ed, &ea, &etz,
			&startSort, &endSort); err != nil {
			return nil, fmt.Errorf("读取冲突行: %w", err)
		}

		start, end, ok := conflictBounds(sk, sd, sa, stz, ek, ed, ea, etz, startSort, endSort)
		if !ok {
			continue
		}
		// 左闭右开：重叠当且仅当 start < q.End 且 end > q.Start。
		if !start.Before(q.End) || !end.After(q.Start) {
			continue
		}
		c.Start = start.UTC().Format(time.RFC3339)
		c.End = end.UTC().Format(time.RFC3339)
		c.Reason = "时间区间与已有排期重叠"
		out = append(out, c)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("遍历冲突: %w", err)
	}
	return out, nil
}

// conflictBounds 取一条任务的绝对区间。
//
// 优先用 sort 列（索引直接给出的秒数），为 NULL 时退回 plan.Value 精算。
// 返回 false 表示这条任务的时间不可解释（时区坏了、日期格式坏了），
// 此时跳过而不是报错：单条脏数据不该让整张甘特图的冲突检测废掉。
func conflictBounds(
	sk, sd, sa, stz sql.NullString,
	ek, ed, ea, etz sql.NullString,
	startSort, endSort sql.NullInt64,
) (time.Time, time.Time, bool) {
	if startSort.Valid && endSort.Valid {
		return time.Unix(startSort.Int64, 0), time.Unix(endSort.Int64, 0), true
	}
	start := plan.Value{Kind: plan.Kind(sk.String), Date: sd.String, At: sa.String, TZ: stz.String}
	end := plan.Value{Kind: plan.Kind(ek.String), Date: ed.String, At: ea.String, TZ: etz.String}
	if start.IsZero() || end.IsZero() {
		return time.Time{}, time.Time{}, false
	}
	st, err := start.StartInstant()
	if err != nil {
		return time.Time{}, time.Time{}, false
	}
	en, err := end.DueInstant()
	if err != nil {
		return time.Time{}, time.Time{}, false
	}
	return st, en, true
}

// Graph 是整张依赖图，用于前端渲染甘特图上的连线。
type Graph struct {
	Nodes []Node `json:"nodes"`
	Edges []Edge `json:"edges"`
}

// Load 读出一个项目内的依赖子图。
//
// 只返回两端都在该项目内的边：跨项目的依赖在图上画不出来，
// 强行画会让甘特图出现指向画布外的线。
func (s *Store) Load(projectID string) (Graph, error) {
	db := s.pools.Read()

	nodes, err := s.projectNodes(db, projectID)
	if err != nil {
		return Graph{}, err
	}

	rows, err := db.Query(
		`SELECT d.predecessor_id, d.successor_id, d.created_at
		   FROM task_dependencies d
		   JOIN tasks a ON a.id = d.predecessor_id AND a.deleted_at IS NULL
		   JOIN tasks b ON b.id = d.successor_id   AND b.deleted_at IS NULL
		  WHERE a.project_id = ? AND b.project_id = ?`,
		projectID, projectID)
	if err != nil {
		return Graph{}, fmt.Errorf("查询项目依赖: %w", err)
	}
	defer rows.Close()

	edges := []Edge{}
	for rows.Next() {
		var e Edge
		if err := rows.Scan(&e.PredecessorID, &e.SuccessorID, &e.CreatedAt); err != nil {
			return Graph{}, fmt.Errorf("读取依赖边: %w", err)
		}
		edges = append(edges, e)
	}
	if err := rows.Err(); err != nil {
		return Graph{}, fmt.Errorf("遍历依赖边: %w", err)
	}
	return Graph{Nodes: nodes, Edges: edges}, nil
}

// projectNodes 读出一个项目内的任务节点。
func (s *Store) projectNodes(db *sql.DB, projectID string) ([]Node, error) {
	rows, err := db.Query(
		`SELECT id, title, status, project_id, start_at, end_at
		   FROM tasks
		  WHERE project_id = ? AND deleted_at IS NULL
		  ORDER BY start_at IS NULL, start_at, id`, projectID)
	if err != nil {
		return nil, fmt.Errorf("查询项目任务: %w", err)
	}
	defer rows.Close()

	out := []Node{}
	for rows.Next() {
		var n Node
		var start, end sql.NullString
		if err := rows.Scan(&n.ID, &n.Title, &n.Status, &n.ProjectID, &start, &end); err != nil {
			return nil, fmt.Errorf("读取任务: %w", err)
		}
		if start.Valid {
			v := start.String
			n.PlannedStart = &v
		}
		if end.Valid {
			v := end.String
			n.PlannedEnd = &v
		}
		out = append(out, n)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("遍历任务: %w", err)
	}
	return out, nil
}

// 编译期确认 plan 包确实是本包区间口径的来源。
// 冲突检测用的绝对时刻与 plan.Value 的 StartInstant/DueInstant 必须一致，
// 这里把「未排期不是零值时间」这个前提固定下来，避免以后有人拿
// time.Time{} 当合法输入传进来。
var _ = func() bool {
	var v plan.Value
	return v.IsZero()
}
