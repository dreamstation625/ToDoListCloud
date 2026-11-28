package server

import (
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"time"

	"github.com/dreamstation625/ToDoListCloud/internal/backup"
	"github.com/dreamstation625/ToDoListCloud/internal/db"
)

// restoreState 持有「正在恢复」这一进程内状态。
//
// 为什么需要写入门禁：恢复的最后一步是关掉数据库句柄、把新数据换进
// 数据根、再重新打开。这段窗口里任何一次写入都会写到旧库或者直接
// 报错，而且它可能已经通过了认证与版本校验——用户看到的是「刚才
// 还成功保存，刷新就没了」。
//
// 所以恢复一开始就把闸门关上：所有写请求在进入领域层之前就被挡回
// 503，等恢复完成（或回滚完成）再打开。只挡写不挡读：读请求在窗口里
// 拿到的可能是旧数据，但下一次刷新就对了，这比让整个界面空白好得多。
type restoreState struct {
	// blocked 为 1 时拒绝写入。
	blocked atomic.Bool
	// reason 用于在拒绝时告诉调用方发生了什么，而不是一个光秃秃的 503。
	mu      sync.RWMutex
	reason  string
	started time.Time
}

// begin 关门。返回一个恢复函数。
func (s *restoreState) begin(reason string) func() {
	s.mu.Lock()
	s.reason = reason
	s.started = time.Now()
	s.mu.Unlock()
	s.blocked.Store(true)
	return func() {
		s.blocked.Store(false)
		s.mu.Lock()
		s.reason = ""
		s.mu.Unlock()
	}
}

// isBlocked 报告当前是否处于恢复窗口。
func (s *restoreState) isBlocked() bool { return s.blocked.Load() }

// message 返回给用户看的原因。
func (s *restoreState) message() string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if s.reason == "" {
		return "正在恢复备份，写入暂时不可用"
	}
	return s.reason
}

// pivot 负责在进程内切换数据根并重新初始化全部组件。
//
// 这是整个恢复流程里最容易出错的一步，四条约束写死在这里：
//
//  1. **读句柄先于写句柄关闭**。db.Pools.Close 已经保证了这个顺序，
//     但调用方必须在关闭前停止后台投递，否则投递协程会在句柄关掉
//     之后继续尝试写入，得到一串 "database is closed" 日志——更糟的是，
//     它可能在新句柄打开之后才写，于是一条本该作废的提醒被投进新库。
//  2. **所有持有数据根路径的组件都要重建**，不能只重开数据库。附件
//     存储、预览缓存目录、备份目录都是绝对路径，指错了就是「任务在、
//     附件全裂」。
//  3. **健康检查失败必须切回原数据根**。没有回滚的切换比不切换更危险：
//     用户以为恢复成功了，其实正在用一份打不开的库。
//  4. **切换是文件系统层面的原子操作**。做法是：新数据先解到
//     <dataRoot>.restore-<ts>，再把当前数据根改名成 <dataRoot>.before-<ts>，
//     最后把新目录改名到 <dataRoot>。两次 rename 之间有个极短窗口
//     （毫秒级），但任何时刻都不会出现「半个数据根」。
type pivot struct {
	srv *Server
}

// pivotResult 汇报切换结果，供日志与响应使用。
type pivotResult struct {
	// RolledBack 表示健康检查失败、已切回原数据。
	RolledBack bool
	// PreviousRoot 是切换前的数据根（回滚后仍然是它）。
	PreviousRoot string
	// BackupRoot 是恢复前快照所在的天目录，排查时用得到。
	SnapshotRoot string
}

// Switch 把数据根切到 prepared（一个已经解好、校验过的数据目录）。
//
// 步骤与顺序：
//
//  1. 关门（调用方已做，这里只做断言）
//  2. 生成恢复前快照（把当前库 VACUUM INTO 到 backups 下的 snapshots）
//  3. 关闭后台循环（调用方通过 context 取消）
//  4. 关闭连接池（读先于写，由 Pools.Close 保证）
//  5. rename 现数据根 → before，rename prepared → 现数据根
//  6. 重新打开连接池、重建组件、健康检查
//  7. 失败则回滚 rename 并重新打开旧数据
func (s *Server) switchDataRoot(prepared string) (pivotResult, error) {
	var res pivotResult
	res.PreviousRoot = s.cfg.DataDir

	// 2. 恢复前快照。放在切换之前而不是之后：切换失败时这份快照
	// 就是「还能不能回去」的凭据。用 VACUUM INTO 而不是文件拷贝，
	// 理由与备份生成时相同。
	snapshotPath, snapErr := s.preRestoreSnapshot()
	if snapErr != nil {
		// 快照失败**不阻断**恢复。它是一份额外的保险，不是恢复的
		// 前提条件；而用户点下「确认恢复」之后，最不该发生的是
		// 「因为磁盘没空间存保险，所以你的数据换不了」。
		// 但要在日志里说清楚，以及响应里带上。
		s.log.Warn("生成恢复前快照失败，继续执行恢复", "error", snapErr)
	}
	res.SnapshotRoot = snapshotPath

	// 4. 关闭旧连接池。读句柄先关，顺序由 Pools.Close 保证。
	if err := s.pools.Close(); err != nil {
		// 关不掉的句柄意味着 Windows 上文件还被占着，rename 必然失败。
		// 直接报错，不要往下走成半切换状态。
		return res, fmt.Errorf("关闭数据库句柄: %w", err)
	}

	// 4b. 关闭日志文件句柄。
	//
	// 这一步在 Linux 上可以省略，在 Windows 上不能：只要数据目录里还有
	// **任何一个**打开的文件，整目录 rename 就会 Access is denied。
	// 日志默认写在 <dataRoot>/logs/app.log，恢复流程本身又在写日志，
	// 所以句柄必然开着——不关就 100% 失败，而且失败得很早（第一次
	// rename 就挂），用户看到的是「恢复失败，原有数据已保留」。
	//
	// 关掉之后这段时间的日志只走控制台；重新打开由 reinitComponents 负责。
	if s.logCloser != nil {
		if err := s.logCloser.Close(); err != nil {
			// 关不掉不阻断：失败路径上 rename 会给出真实原因，
			// 而这里若直接返回，用户会拿到一个与「恢复」无关的日志错误。
			s.logWithFallback("Warn", "关闭日志文件句柄失败，rename 可能失败", err)
		}
	}

	// 5. 两次 rename。
	oldRoot := s.cfg.DataDir
	aside := oldRoot + ".before-" + time.Now().UTC().Format("20060102-150405")

	if err := renameDir(oldRoot, aside); err != nil {
		// 第一步就失败，什么都没动过。把连接池重新打开即可回到原状。
		if rerr := s.reopenPools(oldRoot); rerr != nil {
			return res, fmt.Errorf("切换数据根失败且无法重新打开原库: %v / %w", rerr, err)
		}
		return res, fmt.Errorf("移开原数据目录: %w", err)
	}
	if err := renameDir(prepared, oldRoot); err != nil {
		// 第二步失败：原数据还在 aside 里，把它移回去。
		if rerr := renameDir(aside, oldRoot); rerr != nil {
			return res, fmt.Errorf("恢复原数据目录失败（数据在 %s）: %v / %w", aside, rerr, err)
		}
		if rerr := s.reopenPools(oldRoot); rerr != nil {
			return res, fmt.Errorf("切换失败且无法重新打开原库: %v / %w", rerr, err)
		}
		return res, fmt.Errorf("移入新数据目录: %w", err)
	}

	// 6. 重新初始化并做健康检查。
	//
	// 顺序是「打开 → 迁移 → 健康检查 → 重建组件」，每一步失败都回滚。
	//
	// 健康检查排在迁移之后是必须的：迁移会补齐缺失的表，若先查
	// healthCheck 就可能因为「旧库缺 tasks 表」而误判成坏数据。
	// 迁移之后还查不出来，那才是真的不可用。
	if err := s.reopenPools(oldRoot); err != nil {
		return s.rollback(aside, oldRoot, res, fmt.Errorf("重新打开数据库: %w", err))
	}
	if err := s.healthCheck(); err != nil {
		return s.rollback(aside, oldRoot, res, err)
	}
	if err := s.reinitComponents(); err != nil {
		return s.rollback(aside, oldRoot, res, err)
	}

	// 成功。把旧目录删掉——留着会占满磁盘，而它已经没有任何用途：
	// 真需要回退时用户应该用恢复前快照，而不是一个被换下来的目录
	// （后者里面还有旧的 WAL 和 -shm，直接拿来用并不安全）。
	if err := removeDirAll(aside); err != nil {
		s.log.Warn("清理旧数据目录失败，可手动删除", "path", aside, "error", err)
	}
	return res, nil
}

// rollback 把新数据换出去、旧数据换回来。
func (s *Server) rollback(aside, current string, res pivotResult, cause error) (pivotResult, error) {
	s.log.Error("恢复后健康检查失败，开始切回原数据", "error", cause, "aside", aside)

	_ = s.pools.Close()

	// 新数据根改名让开，再把旧的换回来。新数据保留成 .failed 目录，
	// 便于事后查看「到底那份备份有什么问题」。
	failed := current + ".failed-" + time.Now().UTC().Format("20060102-150405")
	if err := renameDir(current, failed); err != nil {
		// 连这一步都失败，只能报告：数据都在磁盘上，但需要人工介入。
		return res, fmt.Errorf("回滚失败，数据目录需人工处理（%s / %s）: %v", current, aside, err)
	}
	if err := renameDir(aside, current); err != nil {
		return res, fmt.Errorf("回滚失败，原数据在 %s: %w", aside, err)
	}

	if err := s.reopenPools(current); err != nil {
		return res, fmt.Errorf("回滚后仍无法打开原库: %w", err)
	}
	if err := s.reinitComponents(); err != nil {
		return res, fmt.Errorf("回滚后重建组件失败: %w", err)
	}

	res.RolledBack = true
	return res, cause
}

// preRestoreSnapshot 在当前数据根里取一份恢复前快照。
//
// 放在 <dataRoot>/backups/snapshots 下：它和备份包一样属于「用户
// 可找回的数据」，放在同一个可配置路径里，运维只需要管一个目录。
func (s *Server) preRestoreSnapshot() (string, error) {
	dir := s.cfg.BackupDir() + "/snapshots"
	if err := mkdirAll(dir); err != nil {
		return "", err
	}
	target := fmt.Sprintf("%s/pre-restore-%s.sqlite", dir, time.Now().UTC().Format("20060102-150405"))
	_ = removeFile(target)
	if _, err := s.pools.Write().Exec(`VACUUM INTO ?`, target); err != nil {
		return "", err
	}
	return target, nil
}

// reopenPools 按新数据根重开数据库连接池，并跑一遍迁移。
//
// 拆成「打开」与「迁移」两步，因为恢复流程对两者的失败处理不同：
// 打开失败说明文件根本不是数据库，迁移失败说明它是数据库但结构
// 不认识（更旧或更新）。不过两者都要回滚，所以这里仍然合成一个
// 错误返回，只是把阶段写进错误文本，方便日志定位。
func (s *Server) reopenPools(dataDir string) error {
	path := dataDir + "/app.sqlite"
	if err := s.pools.Reopen(db.Options{Path: path, ReadConns: 6}); err != nil {
		return fmt.Errorf("打开数据库: %w", err)
	}
	return s.migrate(path, dataDir)
}

// migrate 按当前二进制补齐数据库迁移。
//
// 恢复进来的库可能来自旧版本，不迁移的话缺表缺列会在第一次查询时
// 炸掉，而那时已经拿不到「是按哪个版本迁移的」上下文了。
func (s *Server) migrate(dbPath, dataDir string) error {
	_, err := db.Migrate(s.pools, db.MigrateOptions{
		DBPath:       dbPath,
		SnapshotDir:  dataDir + "/snapshots",
		AppVersion:   s.build.Version,
		SnapshotKeep: s.cfg.SnapshotKeep,
		Logf: func(format string, a ...any) {
			s.log.Info(fmt.Sprintf(format, a...))
		},
	})
	return err
}

// healthCheck 确认新库真的可用。
//
// 只查 SELECT 1 是不够的：那只能证明文件能打开。恢复场景关心的是
// 「我原来的数据在不在」，所以再数一遍核心表——表不存在时 QueryRow
// 会直接报错，刚好也把「库是旧版本、缺表」这类问题兜住。
func (s *Server) healthCheck() error {
	var one int
	if err := s.pools.Read().QueryRow(`SELECT 1`).Scan(&one); err != nil {
		return fmt.Errorf("健康检查: 数据库不可读: %w", err)
	}
	if one != 1 {
		return errors.New("健康检查: SELECT 1 返回了意外结果")
	}
	var n int
	if err := s.pools.Read().QueryRow(`SELECT COUNT(*) FROM tasks`).Scan(&n); err != nil {
		return fmt.Errorf("健康检查: 任务表不可读: %w", err)
	}
	if err := s.pools.Read().QueryRow(`SELECT COUNT(*) FROM projects`).Scan(&n); err != nil {
		return fmt.Errorf("健康检查: 项目表不可读: %w", err)
	}
	return nil
}

// reinitComponents 按新数据根重建所有持有路径的组件。
//
// 这一条是开发文档 1.2 的硬要求：「所有持有数据根路径的组件都要支持
// 重新初始化，不允许后台协程长期持有旧文件句柄」。附件存储、通知渠道、
// 备份管理器、Office 转换器都存了绝对路径，漏掉任何一个都会变成
// 「任务都在、附件打不开」。
func (s *Server) reinitComponents() error {
	cfg := s.cfg.WithDerivedPaths()

	// 日志先重开：后面每一步失败都要记日志，句柄没接上就只能写控制台，
	// 而那些日志恰恰是排查恢复失败最需要的。
	if err := s.reopenLog(cfg); err != nil {
		// 重开日志失败不阻断恢复：数据已经换好了，为了一个日志文件
		// 把整次恢复判成失败，用户会重试，而重试会再换一次数据。
		s.logWithFallback("Warn", "重新打开日志文件失败，后续日志仅写控制台", err)
	}

	att := newAttachmentStore(s.pools, cfg)
	// 门控是进程级的，重建时沿用同一个：它在恢复期间一直处于关闭状态，
	// 换个新的会让「暂停删除」的语义在切换瞬间失效。
	att.SetPauser(s.backupGate)
	s.attachments = att
	s.tasks.SetReclaimHook(func(keys []string) {
		removed, errs := att.Reclaim(keys)
		if len(errs) > 0 {
			s.log.Warn("附件物理清理未完全成功", "removed", removed,
				"errors", len(errs), "first", errs[0])
			return
		}
		if removed > 0 {
			s.log.Info("已清理附件文件", "count", removed)
		}
	})

	s.converter = newConverter(cfg, s.log)
	s.backupStore = backup.NewStore(s.pools, cfg.BackupDir())
	s.backups = backup.NewManager(backup.Options{
		Pools:          s.pools,
		DataDir:        cfg.DataDir,
		AttachmentsDir: cfg.AttachmentsDir(),
		TempDir:        cfg.TempDir(),
		BackupDir:      cfg.BackupDir(),
		AppVersion:     s.build.Version,
		Gate:           s.backupGate,
	})
	s.cfg = cfg
	return nil
}
