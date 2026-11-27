package probe

import (
	"context"
	"database/sql"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	_ "modernc.org/sqlite"
)

// Result 是一项验证的结论。
type Result struct {
	Name   string
	OK     bool
	Detail string
}

// Run 执行第 0 阶段的技术验证。
func Run(dir string, concurrentWriters int) ([]Result, error) {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, err
	}
	base := filepath.Join(dir, "probe.sqlite")

	return []Result{
		probeFTS5(base + ".fts"),
		probePragma(base + ".pragma"),
		probeConcurrent(base+".conc", concurrentWriters),
	}, nil
}

// bigrams 把文本切成索引 token：ASCII 字母数字按词保留，中文按相邻两字切分。
// 中文单字成词时保留单字本身，避免孤立字符丢失。
func bigrams(s string) []string {
	var out []string
	var ascii, cjk []rune

	flushASCII := func() {
		if len(ascii) > 0 {
			out = append(out, string(ascii))
			ascii = ascii[:0]
		}
	}
	flushCJK := func() {
		if len(cjk) == 1 {
			out = append(out, string(cjk))
		}
		for i := 0; i+1 < len(cjk); i++ {
			out = append(out, string(cjk[i:i+2]))
		}
		cjk = cjk[:0]
	}

	for _, r := range []rune(strings.ToLower(s)) {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9':
			flushCJK()
			ascii = append(ascii, r)
		case r > 127:
			flushASCII()
			cjk = append(cjk, r)
		default:
			flushASCII()
			flushCJK()
		}
	}
	flushASCII()
	flushCJK()
	return out
}

// indexed 生成写入索引的文本：token 用空格分隔。
func indexed(s string) string { return strings.Join(bigrams(s), " ") }

// matchQuery 生成 FTS5 短语查询，保证 token 相邻，等价于有序子串匹配。
func matchQuery(s string) string { return `"` + indexed(s) + `"` }

// probeFTS5 检查编译期是否带 FTS5，并验证中文二元组索引的检索效果。
func probeFTS5(path string) Result {
	name := "FTS5 与中文二元组检索"
	_ = os.Remove(path)

	db, err := sql.Open("sqlite", "file:"+path)
	if err != nil {
		return Result{name, false, err.Error()}
	}
	defer db.Close()

	if _, err := db.Exec(`CREATE VIRTUAL TABLE t USING fts5(body)`); err != nil {
		return Result{name, false, "创建 FTS5 虚拟表失败（编译期可能未启用 FTS5）: " + err.Error()}
	}

	docs := []string{
		"整理第三季度发布说明",
		"评审需求文档与开发文档的缺口",
		"修复附件预览失败的问题",
		"quantum release notes for Q3",
		"每周例会准备材料",
	}
	for i, body := range docs {
		if _, err := db.Exec(`INSERT INTO t(rowid, body) VALUES (?, ?)`, i+1, indexed(body)); err != nil {
			return Result{name, false, "写入索引失败: " + err.Error()}
		}
	}

	// 每条查询的期望命中数由人工核对：均只应命中 1 条。
	cases := []struct {
		q    string
		want int
	}{
		{"文档", 1},
		{"附件", 1},
		{"发布", 1},
		{"例会", 1},
		{"quantum", 1},
		{"材料准备", 0}, // 顺序不同，短语查询不应命中
	}

	var pass int
	var notes []string
	for _, c := range cases {
		var n int
		if err := db.QueryRow(`SELECT count(*) FROM t WHERE t MATCH ?`, matchQuery(c.q)).Scan(&n); err != nil {
			return Result{name, false, fmt.Sprintf("查询 %q 失败: %v", c.q, err)}
		}
		if n == c.want {
			pass++
		} else {
			notes = append(notes, fmt.Sprintf("%q 命中 %d 条(期望 %d)", c.q, n, c.want))
		}
	}

	detail := fmt.Sprintf("%d/%d 组查询符合预期", pass, len(cases))
	if len(notes) > 0 {
		detail += "；偏差: " + strings.Join(notes, "；")
	}
	return Result{name, pass == len(cases), detail}
}

// probePragma 确认 pragma 与事务锁模式确实落到了连接上。
func probePragma(path string) Result {
	name := "WAL 与 pragma 生效"
	_ = os.Remove(path)

	dsn := "file:" + path + "?_pragma=journal_mode(WAL)&_pragma=busy_timeout(5000)&_pragma=foreign_keys(1)&_pragma=query_only(0)"
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return Result{name, false, err.Error()}
	}
	defer db.Close()
	db.SetMaxOpenConns(1)

	var journal string
	if err := db.QueryRow(`PRAGMA journal_mode`).Scan(&journal); err != nil {
		return Result{name, false, "读取 journal_mode 失败: " + err.Error()}
	}
	var timeout, fk int
	_ = db.QueryRow(`PRAGMA busy_timeout`).Scan(&timeout)
	_ = db.QueryRow(`PRAGMA foreign_keys`).Scan(&fk)

	ok := strings.EqualFold(journal, "wal") && timeout == 5000 && fk == 1
	return Result{name, ok, fmt.Sprintf("journal_mode=%s busy_timeout=%d foreign_keys=%d", journal, timeout, fk)}
}

// probeConcurrent 用写句柄（单连接 + immediate 锁）与读句柄（多连接 + query_only）
// 并发读写，观察是否出现锁错误，以及读是否被写阻塞。
func probeConcurrent(path string, writers int) Result {
	name := "读写双句柄并发"
	_ = os.Remove(path)

	const base = "file:" + "" // 占位，真实 DSN 在下方拼接
	_ = base

	writeDSN := "file:" + path + "?_pragma=journal_mode(WAL)&_pragma=busy_timeout(5000)&_txlock=immediate"
	wdb, err := sql.Open("sqlite", writeDSN)
	if err != nil {
		return Result{name, false, err.Error()}
	}
	defer wdb.Close()
	wdb.SetMaxOpenConns(1)

	readDSN := "file:" + path + "?_pragma=journal_mode(WAL)&_pragma=busy_timeout(5000)&_pragma=query_only(1)"
	rdb, err := sql.Open("sqlite", readDSN)
	if err != nil {
		return Result{name, false, err.Error()}
	}
	defer rdb.Close()
	rdb.SetMaxOpenConns(4)

	if _, err := wdb.Exec(`CREATE TABLE tasks(id INTEGER PRIMARY KEY, title TEXT)`); err != nil {
		return Result{name, false, "建表失败: " + err.Error()}
	}

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	var wg sync.WaitGroup
	var mu sync.Mutex
	var lockedErrs, written, writes int
	var readErrs, reads int
	var firstLockErr string

	for i := 0; i < writers; i++ {
		wg.Add(1)
		go func(worker int) {
			defer wg.Done()
			for j := 0; j < 40; j++ {
				err := func() error {
					tx, err := wdb.BeginTx(ctx, nil)
					if err != nil {
						return err
					}
					if _, err := tx.ExecContext(ctx, `INSERT INTO tasks(title) VALUES (?)`,
						fmt.Sprintf("task-%d-%d", worker, j)); err != nil {
						_ = tx.Rollback()
						return err
					}
					return tx.Commit()
				}()
				mu.Lock()
				writes++
				if err != nil {
					if strings.Contains(err.Error(), "locked") || strings.Contains(err.Error(), "busy") {
						lockedErrs++
						if firstLockErr == "" {
							firstLockErr = err.Error()
						}
					}
				} else {
					written++
				}
				mu.Unlock()
			}
		}(i)
	}

	wg.Add(1)
	go func() {
		defer wg.Done()
		for {
			select {
			case <-ctx.Done():
				return
			default:
			}
			var n int
			err := rdb.QueryRowContext(ctx, `SELECT count(*) FROM tasks`).Scan(&n)
			mu.Lock()
			if err != nil {
				readErrs++
			} else {
				reads++
			}
			mu.Unlock()
			time.Sleep(2 * time.Millisecond)
		}
	}()

	wg.Wait()

	ok := lockedErrs == 0 && written == writes && readErrs == 0 && reads > 0
	detail := fmt.Sprintf("写入 %d/%d 成功，锁错误 %d 次；并发读 %d 次，读错误 %d 次",
		written, writes, lockedErrs, reads, readErrs)
	if firstLockErr != "" {
		detail += "；首个锁错误: " + firstLockErr
	}
	return Result{name, ok, detail}
}