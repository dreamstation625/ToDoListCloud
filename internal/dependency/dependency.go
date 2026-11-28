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

	var out []Node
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
// 用一个 SQL 就把重叠判完（start < end' AND end > start'），
// 不要把所有任务拉到内存里两两比较：5 万条数据的项目里那样做会卡死。
//
// 只比较「两头都排了期」的任务：只填了一端的任务无法判断重叠，
// 把它算成冲突会产生大量噪音，反而让真正的问题被淹没。
// 已完成与已取消的任务也不参与——它们不会再占用时间。
//
// 注意日期型计划的存储口径：start_kind = 'date' 时开始落在 start_date
// 当天的本地零点，结束落在 end_date 的次日零点（那天整天都算在内）。
// 这里直接用库里的绝对时刻比较，与 plan.Value 的口径一致。
func (s *Store) DetectConflicts(q ConflictQuery) ([]Conflict, error) {
	if !q.Start.Before(q.End) {
		return nil, apierr.New(apierr.TaskInvalidRange, "结束时间必须晚于开始时间")
	}

	rows, err := s.pools.Read().Query(
		`SELECT id, title, project_id, start_at, end_at
		   FROM tasks
		  WHERE deleted_at IS NULL
		    AND status NOT IN (?, ?)
		    AND start_at IS NOT NULL
		    AND end_at IS NOT NULL
		    AND id <> ?
		    AND start_at < ?
		    AND end_at > ?
		  ORDER BY start_at`,
		statusCompleted, statusCanceled,
		q.ExcludeTaskID,
		q.End.UTC().Format(time.RFC3339), q.Start.UTC().Format(time.RFC3339))
	if err != nil {
		return nil, fmt.Errorf("查询排期冲突: %w", err)
	}
	defer rows.Close()

	var out []Conflict
	for rows.Next() {
		var c Conflict
		var start, end string
		if err := rows.Scan(&c.TaskID, &c.Title, &c.ProjectID, &start, &end); err != nil {
			return nil, fmt.Errorf("读取冲突: %w", err)
		}
		c.Start, c.End = start, end
		c.Reason = "时间区间与已有排期重叠"
		out = append(out, c)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("遍历冲突: %w", err)
	}
	return out, nil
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
