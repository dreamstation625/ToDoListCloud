package attachment

import (
	"errors"
	"fmt"
	"os"
	"strings"
)

// Reclaim 清理已经没有任何记录的物理文件。
//
// 触发时机是任务彻底删除之后，调用方已把对应的附件记录删掉。
// 每个附件独占一份文件（storage_key 里带 attachment id），
// 所以这里不需要引用计数：记录没了，文件就可以删。
//
// 删不掉不报错：文件残留比误删安全得多，留下错误让调用方记日志，
// 后续的清理任务还能再试一次。
func (s *Store) Reclaim(keys []string) (removed int, errs []error) {
	seen := make(map[string]bool, len(keys))
	for _, k := range keys {
		if k == "" || seen[k] {
			continue
		}
		seen[k] = true

		// 保守起见仍查一次记录是否还在：万一调用方顺序写反了，
		// 这一步能挡住「记录还在但文件被删」的死链。
		var n int
		if err := s.pools.Read().QueryRow(
			`SELECT COUNT(*) FROM attachments WHERE storage_key = ?`, k).Scan(&n); err != nil {
			errs = append(errs, fmt.Errorf("检查引用 %s: %w", k, err))
			continue
		}
		if n > 0 {
			continue // 记录还在，不能删
		}

		// 备份流程持写锁期间这里会阻塞。粒度是「删一个文件」而不是
		// 整个循环：25 GB 附件的备份可能跑几分钟，把锁放大到整个批次
		// 会让清理长时间拿不到锁；放到单个文件粒度上，备份只需要等
		// 当前这一个文件删完，之后就能拿到写锁。
		if s.pause != nil {
			release := s.pause.Allow()
			err := os.Remove(s.RelPath(k))
			release()
			if err != nil && !os.IsNotExist(err) {
				errs = append(errs, fmt.Errorf("删除文件 %s: %w", k, err))
				continue
			}
		} else if err := os.Remove(s.RelPath(k)); err != nil && !os.IsNotExist(err) {
			errs = append(errs, fmt.Errorf("删除文件 %s: %w", k, err))
			continue
		}
		removed++
	}

	// 记录都清干净了，顺手把空的分片目录收掉，否则长期使用会留下
	// 一大堆只有目录没有文件的碎片。只往上收一层，不做递归删除。
	for k := range seen {
		dir := s.RelPath(k)
		if i := strings.LastIndexAny(dir, `\/`); i > 0 {
			_ = os.Remove(dir[:i])
		}
	}
	return removed, errs
}

// PurgeDeleted 物理清理所有已标记删除的附件记录，返回清理条数与文件数。
//
// 覆盖两种来源：任务彻底删除时产生的孤儿，用户手动移除的附件。
// 保留期由调用方决定（这里按 deleted_at 早于 before 判定），
// 这样「刚删掉、想反悔」的短窗口里文件还在。
func (s *Store) PurgeDeleted(before string) (records, files int, err error) {
	rows, err := s.pools.Read().Query(
		`SELECT id, storage_key FROM attachments WHERE deleted_at IS NOT NULL AND deleted_at < ?`, before)
	if err != nil {
		return 0, 0, fmt.Errorf("读取待清理附件: %w", err)
	}
	type row struct{ id, key string }
	var batch []row
	for rows.Next() {
		var r row
		if err := rows.Scan(&r.id, &r.key); err != nil {
			rows.Close()
			return 0, 0, fmt.Errorf("读取附件行: %w", err)
		}
		batch = append(batch, r)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return 0, 0, err
	}
	if len(batch) == 0 {
		return 0, 0, nil
	}

	keys := make([]string, 0, len(batch))
	for _, r := range batch {
		keys = append(keys, r.key)
		if _, err := s.pools.Write().Exec(`DELETE FROM attachments WHERE id = ?`, r.id); err != nil {
			return records, files, fmt.Errorf("删除附件记录: %w", err)
		}
		records++
	}

	n, reclaimErrs := s.Reclaim(keys)
	files = n
	if len(reclaimErrs) > 0 {
		return records, files, errors.Join(reclaimErrs...)
	}
	return records, files, nil
}

// CountReferences 统计正文里引用该附件的次数。
//
// 正文引用约定写成 attachment://<id>。用逐个子串计数而不是正则：
// 附件 id 是不透明随机串，不含正则元字符，子串匹配足够且更快。
func CountReferences(body, id string) int {
	if body == "" || id == "" {
		return 0
	}
	return strings.Count(body, "attachment://"+id)
}
