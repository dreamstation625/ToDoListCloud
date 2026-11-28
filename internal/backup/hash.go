package backup

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"hash"
)

// hasher 把「边写边算 sha256」封装成两行可读的代码。
type hasher struct{ h hash.Hash }

func newHash() *hasher { return &hasher{h: sha256.New()} }

func (w *hasher) Write(p []byte) (int, error) { return w.h.Write(p) }

func (w *hasher) sum() string { return hex.EncodeToString(w.h.Sum(nil)) }

// randomSuffix 给文件名加 6 位随机后缀。
//
// 时间戳只到秒。同一秒内连续点两次「立即备份」是完全可能的，
// 而两个包同名意味着第二个 Publish 会把第一个覆盖掉——用户看到
// 列表里两条备份记录指向同一个文件，点开都是后一份。
// 加随机后缀比加序号简单：序号要先扫目录，还得处理并发。
func randomSuffix() string {
	var b [3]byte
	if _, err := rand.Read(b[:]); err != nil {
		// 取不到随机数时退化成时间戳后三位。
		// 这不是安全用途，撞名的后果只是多一个覆盖风险，
		// 不值得让整个备份失败。
		return "000"
	}
	return hex.EncodeToString(b[:])
}
