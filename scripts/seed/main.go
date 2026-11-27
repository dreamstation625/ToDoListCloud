// 生成 5 万条任务的样本数据，用于验证搜索与列表的响应目标。
//
// 直接写 SQLite 而不是走 HTTP：走接口一条条建要几分钟，而且
// 会污染服务端日志。这里必须在服务停掉之后运行。
package main

import (
	"database/sql"
	"flag"
	"fmt"
	"log"
	"math/rand"
	"os"
	"strings"
	"time"

	_ "modernc.org/sqlite"
)

func main() {
	dbPath := flag.String("db", "", "app.sqlite 路径")
	n := flag.Int("n", 50000, "任务数量")
	flag.Parse()

	if *dbPath == "" {
		log.Fatal("必须提供 -db")
	}
	if _, err := os.Stat(*dbPath); err != nil {
		log.Fatalf("数据库不存在: %v", err)
	}

	db, err := sql.Open("sqlite", *dbPath)
	if err != nil {
		log.Fatal(err)
	}
	defer db.Close()

	if _, err := db.Exec(`PRAGMA foreign_keys = ON`); err != nil {
		log.Fatal(err)
	}
	if _, err := db.Exec(`PRAGMA journal_mode = WAL`); err != nil {
		log.Fatal(err)
	}

	// 取收件箱与已存在的项目，把任务摊到它们上面。
	projectIDs := []string{}
	rows, err := db.Query(`SELECT id FROM projects WHERE deleted_at IS NULL`)
	if err != nil {
		log.Fatal(err)
	}
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			log.Fatal(err)
		}
		projectIDs = append(projectIDs, id)
	}
	rows.Close()
	if len(projectIDs) == 0 {
		log.Fatal("没有任何可用的项目，先跑一次 init-user")
	}
	fmt.Printf("可用项目 %d 个\n", len(projectIDs))

	// 中文词表。全文搜索按字符二元组建索引，样本必须覆盖真实的
	// 中文组合，只放随机英文字符串测不出中文检索的实际表现。
	subjects := []string{
		"整理发布说明", "修复登录态丢失", "季度报告汇总", "设计评审准备",
		"接口联调记录", "客户反馈整理", "性能压测报告", "数据库迁移演练",
		"文档校对", "需求二次确认", "预算复核", "周会材料",
		"移动端适配检查", "错误日志清理", "备份恢复演练", "权限矩阵梳理",
		"搜索索引优化", "甘特图排期", "附件上传限制", "主题切换验收",
	}
	verbs := []string{"处理", "完成", "跟进", "复核", "归档", "评审", "补充", "确认"}
	nouns := []string{"客户", "供应商", "内部", "线上", "预发", "第三季度", "移动端", "桌面端"}

	statuses := []string{"not_started", "in_progress", "completed", "canceled"}
	// 加权：大部分任务未完成，这样逾期与今日任务才有足够样本。
	statusWeights := []int{55, 20, 20, 5}

	est := func() int {
		switch r := rand.Intn(10); {
		case r < 5:
			return 0
		case r < 9:
			return 1
		default:
			return 2
		}
	}
	_ = est

	rnd := rand.New(rand.NewSource(20261127))
	tx, err := db.Begin()
	if err != nil {
		log.Fatal(err)
	}
	defer tx.Rollback()

	// 逐条 INSERT 太慢（5 万条要几分钟）。这里批量拼语句，
	// 每 500 条提交一次。
	const batch = 500
	stmtPrefix := `INSERT INTO tasks(
		id, project_id, parent_id, title, body, status, priority,
		start_kind, start_date, start_at, start_tz, start_sort,
		end_kind, end_date, end_at, end_tz, end_sort,
		completed_at, completed_due_at, canceled_at,
		estimate_minutes, open_first, version, created_at, updated_at)
		VALUES `

	now := time.Now().UTC()
	base := now.AddDate(0, 0, -120)

	total := 0
	for start := 0; start < *n; start += batch {
		count := batch
		if start+count > *n {
			count = *n - start
		}

		var sb strings.Builder
		sb.WriteString(stmtPrefix)
		args := make([]any, 0, count*25)

		for i := 0; i < count; i++ {
			if i > 0 {
				sb.WriteString(",")
			}
			sb.WriteString("(?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)")

			id := fmt.Sprintf("sample%06d", start+i)
			proj := projectIDs[rnd.Intn(len(projectIDs))]

			title := fmt.Sprintf("%s%s%s-%d",
				nouns[rnd.Intn(len(nouns))],
				verbs[rnd.Intn(len(verbs))],
				subjects[rnd.Intn(len(subjects))],
				start+i)
			body := ""
			if rnd.Intn(3) == 0 {
				body = fmt.Sprintf("这是第 %d 条样本的备注，含有关键词 %s。", start+i, subjects[rnd.Intn(len(subjects))])
			}

			// 按权重抽状态。
			pick := rnd.Intn(100)
			acc, status := 0, statuses[0]
			for k, w := range statusWeights {
				acc += w
				if pick < acc {
					status = statuses[k]
					break
				}
			}

			priority := rnd.Intn(5) - 2
			created := base.Add(time.Duration(start+i) * time.Minute)
			createdStr := created.Format("2006-01-02T15:04:05Z")

			// 计划时间：40% 无计划，其余分日期型与分钟型。
			var (
				sk, sd, sa, stz sql.NullString
				startSort       sql.NullInt64
				ek, ed, ea, etz sql.NullString
				endSort         sql.NullInt64
			)
			switch r := rnd.Intn(10); {
			case r < 4:
				// 无计划
			case r < 8:
				// 日期型。分布覆盖过去（逾期）、当天（今日）与未来。
				offset := rnd.Intn(60) - 30
				d := now.AddDate(0, 0, offset)
				dateStr := d.Format("2006-01-02")
				sk = ns("date")
				sd = ns(dateStr)
				stz = ns("Asia/Shanghai")
				// 日期型开始 = 本地零点；按 UTC+8 换算成秒。
				loc := time.FixedZone("CST", 8*3600)
				ld, _ := time.ParseInLocation("2006-01-02", dateStr, loc)
				startSort = sql.NullInt64{Int64: ld.UTC().Unix(), Valid: true}

				ek = ns("date")
				ed = ns(dateStr)
				etz = ns("Asia/Shanghai")
				// 日期型截止 = 次日本地零点（与 plan.DueInstant 一致）。
				endSort = sql.NullInt64{Int64: ld.AddDate(0, 0, 1).UTC().Unix(), Valid: true}
			default:
				// 分钟型
				offset := time.Duration(rnd.Intn(60*24*40)-60*24*20) * time.Minute
				at := now.Add(offset)
				sk = ns("date_time")
				sa = ns(at.Format("2006-01-02T15:04:05Z"))
				stz = ns("Asia/Shanghai")
				startSort = sql.NullInt64{Int64: at.Unix(), Valid: true}

				endAt := at.Add(time.Duration(rnd.Intn(8*60)+30) * time.Minute)
				ek = ns("date_time")
				ea = ns(endAt.Format("2006-01-02T15:04:05Z"))
				etz = ns("Asia/Shanghai")
				endSort = sql.NullInt64{Int64: endAt.Unix(), Valid: true}
			}

			var completedAt, completedDueAt, canceledAt sql.NullString
			openFirst := 1
			switch status {
			case "completed":
				openFirst = 0
				c := created.Add(time.Duration(rnd.Intn(72)) * time.Hour)
				completedAt = ns(c.Format("2006-01-02T15:04:05Z"))
				if endSort.Valid {
					completedDueAt = ns(time.Unix(endSort.Int64, 0).UTC().Format("2006-01-02T15:04:05Z"))
				}
			case "canceled":
				openFirst = 0
				c := created.Add(time.Duration(rnd.Intn(48)) * time.Hour)
				canceledAt = ns(c.Format("2006-01-02T15:04:05Z"))
			}

			var estimate sql.NullInt64
			if rnd.Intn(3) == 0 {
				estimate = sql.NullInt64{Int64: int64(15 * (rnd.Intn(16) + 1)), Valid: true}
			}

			args = append(args,
				id, proj, nil, title, body, status, priority,
				sk, sd, sa, stz, startSort,
				ek, ed, ea, etz, endSort,
				completedAt, completedDueAt, canceledAt,
				estimate, openFirst, 1, createdStr, createdStr)
		}

		if _, err := tx.Exec(sb.String(), args...); err != nil {
			log.Fatalf("插入第 %d 批失败: %v", start/batch, err)
		}
		total += count
		if (start/batch)%20 == 0 {
			fmt.Printf("  已插入 %d / %d\n", total, *n)
		}
	}

	if err := tx.Commit(); err != nil {
		log.Fatal(err)
	}

	var cnt int
	if err := db.QueryRow(`SELECT count(*) FROM tasks`).Scan(&cnt); err != nil {
		log.Fatal(err)
	}
	fmt.Printf("完成，任务总数 %d\n", cnt)
}

func ns(s string) sql.NullString { return sql.NullString{String: s, Valid: true} }
