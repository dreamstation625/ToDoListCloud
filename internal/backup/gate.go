package backup

import "sync"

// Gate 用来在取快照与打包附件期间暂停「原始附件的物理删除」。
//
// 为什么需要它：备份的数据库快照与附件文件不是同一个原子动作。
// 先用 SQLite 在线备份拿到 t0 时刻的一致快照，再按快照里的附件索引
// 去磁盘读文件，这中间可能已经过了几秒到几十秒。如果这段时间里有
// 任务被彻底删除、附件文件被清理掉，备份包里就会出现「索引里有这条
// 附件、zip 里没有对应文件」的包——而它下载下来、恢复到新实例之后
// 才会暴露，届时要追溯是哪一次备份出的问题已经很困难。
//
// 用 RWMutex 而不是计数器 + 条件变量：清理方拿读锁（可并发），
// 备份方拿写锁（独占）。写锁一拿，新来的清理会阻塞在 RLock 上，
// 已经开始的清理会在 Write 返回前跑完，正好是「暂停新删除 + 等在途
// 删除结束」两个语义。
//
// 代价是清理会被大备份拖住（25 GB 附件的包可能以分钟计）。这是
// 有意选的方向：删除被推迟只是文件晚一点消失，删除没被推迟则可能
// 产出一个残缺的备份。两者不对称，当然选前者。
type Gate struct {
	mu sync.RWMutex
}

// NewGate 构造一个默认放行的门控。
func NewGate() *Gate { return &Gate{} }

// Pause 暂停物理删除，返回恢复函数。恢复函数可重复调用。
//
// 用法固定为 defer：
//
//	release := gate.Pause()
//	defer release()
func (g *Gate) Pause() func() {
	g.mu.Lock()
	var once sync.Once
	return func() { once.Do(g.mu.Unlock) }
}

// Allow 在两侧都有清理动作时使用：进入时若处于暂停状态就等到恢复为止。
//
// 注意它必须与 release 成对，且中间不要做长时间 IO ——
// 持读锁期间备份方的 Pause 会一直等。当前唯一的使用点是「删文件」
// 这一个动作本身，不跨越整个清理批次。
func (g *Gate) Allow() (release func()) {
	g.mu.RLock()
	var once sync.Once
	return func() { once.Do(g.mu.RUnlock) }
}
