package probe

import (
	"context"
	"database/sql"
	"fmt"
	"os"
	"strings"
	"sync"
	"time"
)

// CompareTxLock 对比 DEFERRED 与 IMMEDIATE 两种事务锁模式在同一负载下的表现。
// 这是设计文档中「必须使用 _txlock=immediate」这一论断的实测依据。
type TxLockReport struct {
	Mode       string
	Writes     int
	Succeeded  int
	LockErrors int
	FirstErr   string
	Elapsed    time.Duration
}

func CompareTxLock(dir string) []TxLockReport {
	_ = os.MkdirAll(dir, 0o755)
	return []TxLockReport{
		runTxLock(dir, "deferred", ""),
		runTxLock(dir, "immediate", "&_txlock=immediate"),
	}
}

func runTxLock(dir, mode, txlock string) TxLockReport {
	path := dir + "/txlock-" + mode + ".sqlite"
	_ = os.Remove(path)
	_ = os.Remove(path + "-wal")
	_ = os.Remove(path + "-shm")

	report := TxLockReport{Mode: mode}

	// 两个独立连接池模拟「HTTP 请求」与「后台作业」两个并发写入方。
	dsn := "file:" + path + "?_pragma=journal_mode(WAL)&_pragma=busy_timeout(5000)" + txlock
	poolA, err := sql.Open("sqlite", dsn)
	if err != nil {
		report.FirstErr = err.Error()
		return report
	}
	defer poolA.Close()
	poolA.SetMaxOpenConns(1)

	poolB, err := sql.Open("sqlite", dsn)
	if err != nil {
		report.FirstErr = err.Error()
		return report
	}
	defer poolB.Close()
	poolB.SetMaxOpenConns(1)

	if _, err := poolA.Exec(`CREATE TABLE t(id INTEGER PRIMARY KEY, v TEXT)`); err != nil {
		report.FirstErr = err.Error()
		return report
	}

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	var mu sync.Mutex
	var wg sync.WaitGroup

	start := time.Now()
	for _, pool := range []*sql.DB{poolA, poolB} {
		wg.Add(1)
		go func(db *sql.DB) {
			defer wg.Done()
			for i := 0; i < 100; i++ {
				// 读后写：先开启事务并读取，再写入。这是最容易触发
				// SQLITE_BUSY_SNAPSHOT 的形态。
				err := func() error {
					tx, err := db.BeginTx(ctx, nil)
					if err != nil {
						return err
					}
					var n int
					if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM t`).Scan(&n); err != nil {
						_ = tx.Rollback()
						return err
					}
					if _, err := tx.ExecContext(ctx, `INSERT INTO t(v) VALUES (?)`, "x"); err != nil {
						_ = tx.Rollback()
						return err
					}
					return tx.Commit()
				}()
				mu.Lock()
				report.Writes++
				if err != nil {
					if strings.Contains(strings.ToLower(err.Error()), "locked") ||
						strings.Contains(strings.ToLower(err.Error()), "busy") {
						report.LockErrors++
						if report.FirstErr == "" {
							report.FirstErr = err.Error()
						}
					}
				} else {
					report.Succeeded++
				}
				mu.Unlock()
			}
		}(pool)
	}
	wg.Wait()
	report.Elapsed = time.Since(start)
	return report
}

func (r TxLockReport) String() string {
	s := fmt.Sprintf("%-9s 写入 %d，成功 %d，锁错误 %d，耗时 %v",
		r.Mode, r.Writes, r.Succeeded, r.LockErrors, r.Elapsed.Round(time.Millisecond))
	if r.FirstErr != "" {
		s += "\n          首个错误: " + r.FirstErr
	}
	return s
}
