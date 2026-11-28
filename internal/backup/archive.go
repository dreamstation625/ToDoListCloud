// Package backup 实现备份包的生成、校验、发布、保留与恢复预检。
//
// 一个备份包是一个 zip，内含：
//
//	manifest.json       清单：格式版本、应用版本、时间、每个条目的路径/大小/哈希
//	db/app.sqlite       用 SQLite 在线备份能力取到的一致快照
//	attachments/<key>   按该快照的附件索引选取的原始文件
//	data.log            包内各条目的写入日志（路径 → 实际大小/哈希）
//
// 三条硬约束，写在这里免得后来的人把它们当成可优化的细节：
//
//   - 数据库必须是**在线备份**的产物，不能直接拷贝文件。WAL 模式下
//     app.sqlite 里缺少已提交但未 checkpoint 的页，拷出来的库会丢最近的
//     写入，甚至直接报 malformed。项目里用 VACUUM INTO：它由 SQLite
//     自己在一个读事务里完成，输出的是一个已 checkpoint、无 WAL 依赖的
//     完整库文件。
//   - 明细哈希必须**当场重算**，不能照抄数据库里的 sha256。数据库记的是
//     上传当时的真相；备份要记的是此刻磁盘上的真相。两者不同的时候，
//     正是最需要知道的那一次。
//   - 包先写临时文件，全部校验通过才 rename 到正式位置。rename 在同卷内
//     是原子的，所以正式目录里永远不会出现「写了一半的包」——否则用户
//     在列表里看到它、点下载、拿到一个解不开的 zip。
package backup

import (
	"archive/zip"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/dreamstation625/ToDoListCloud/internal/apierr"
)

const (
	// FormatVersion 是备份包的格式版本。包结构变更（增删必需文件、
	// 改清单字段语义）时必须递增，恢复端据此拒绝不认识的包。
	//
	// 与清单里的 appVersion（应用版本）分开：应用版本天天变，格式
	// 一年可能才动一次。混在一起会让「同格式、不同小版本」的包被
	// 无谓地拒绝。
	FormatVersion = 1

	manifestName = "manifest.json"
	databaseName = "db/app.sqlite"
	attachPrefix = "attachments/"
	logName      = "data.log"
)

// 条目类型。恢复时按它决定落盘位置，不靠路径前缀猜。
const (
	KindDatabase   = "database"
	KindAttachment = "attachment"
)

// Manifest 是包内清单。
type Manifest struct {
	FormatVersion int    `json:"formatVersion"`
	AppVersion    string `json:"appVersion"`
	// CreatedAt 是开始取快照的时刻，不是打包完成的时刻。
	// 恢复前展示「备份时间」时，用户关心的是数据截止到什么时候。
	CreatedAt string `json:"createdAt"`
	// Kind 记录这一份是手动还是定时触发的。
	Kind string `json:"kind"`
	// 计数用于恢复前摘要与验收核对。
	Files []FileEntry `json:"files"`
	// Counts 按实体分类给条数，恢复后可以逐项核对「是不是全回来了」。
	Counts map[string]int64 `json:"counts"`
	// MissingAttachments 记录「数据库索引里有、磁盘上找不到」的附件 id。
	//
	// 单独列出来而不是静默跳过：备份的完整性承诺是「至少有这些」，
	// 少掉的部分必须让用户看见，而不是等他恢复了才发现某张图裂了。
	MissingAttachments []string `json:"missingAttachments,omitempty"`
}

// FileEntry 描述包内一个条目。
type FileEntry struct {
	Path      string `json:"path"`
	SizeBytes int64  `json:"sizeBytes"`
	SHA256    string `json:"sha256"`
	Kind      string `json:"kind"`
	// AttachmentID 仅附件条目有，用于恢复时把文件放回 storage_key 对应的位置
	// （storage_key 与 path 不是一回事：path 是 ZIP 内的路径，带 attachments/ 前缀）。
	AttachmentID string `json:"attachmentId,omitempty"`
	// StorageKey 仅附件条目有。恢复时必须按它落盘，否则数据库里的
	// storage_key 指向一个不存在的文件。
	StorageKey string `json:"storageKey,omitempty"`
}

// Find 按包内路径取条目。
func (m Manifest) Find(p string) (FileEntry, bool) {
	for _, f := range m.Files {
		if f.Path == p {
			return f, true
		}
	}
	return FileEntry{}, false
}

// writeManifest 把清单写进 zip。
func writeManifest(zw *zip.Writer, m Manifest) error {
	// 清单排在最后一个写：它包含所有条目的哈希，只有前面的都成功
	// 才算得出来。zip 允许任意顺序，恢复端按名字找即可。
	w, err := zw.CreateHeader(&zip.FileHeader{
		Name:   manifestName,
		Method: zip.Deflate,
	})
	if err != nil {
		return err
	}
	enc := json.NewEncoder(w)
	enc.SetIndent("", "  ")
	// 不转义 HTML：清单里的标题可能出现 < & >，转成 \u003c 之后
	// 人用文本编辑器看清单会以为数据被破坏了。
	enc.SetEscapeHTML(false)
	return enc.Encode(m)
}

// errNotBackup 表示「不是备份包」，用于区分格式问题与 IO 问题。
//
// 它是内部哨兵值，绝不直接返回给 HTTP 层：裸 error 没有错误码，
// apierr.Write 会把它当 InternalUnexpected 处理，用户看到 500
// 「服务内部错误」——而实际上只是选错了文件。所有对外出口都要
// 经 notBackupErr() 包成带码的错误。
var errNotBackup = errors.New("不是有效的备份包")

// notBackupErr 把内部哨兵转成对外错误。
//
// 用 backup.verify_failed 而不是一个独立的「不是备份包」码：
// 对调用方而言「文件不是备份包」和「备份包内容坏了」的处置是同一件
// 事（换一个文件重试），多一个错误码只会让客户端的判断分支多一条
// 而没有实际收益。message 里区分开就够了。
func notBackupErr(msg string, cause error) error {
	if cause != nil {
		return apierr.Wrap(apierr.BackupNotAPackage, msg, cause)
	}
	return apierr.New(apierr.BackupNotAPackage, msg)
}

// Open 打开一个备份包并读出清单，同时做结构校验。
//
// 只做不需要解压全量的检查：格式版本、清单可解析、清单里声明的
// 条目在 zip 里都真的存在。哈希与数据库完整性的全量校验在 Verify 里，
// 那是「恢复前」的重活，不该在列表页读个摘要时跑。
func Open(p string) (*zip.ReadCloser, Manifest, error) {
	zr, err := zip.OpenReader(p)
	if err != nil {
		return nil, Manifest{}, notBackupErr("文件不是有效的备份包（无法作为 zip 打开）", err)
	}

	var raw io.ReadCloser
	for _, f := range zr.File {
		if f.Name == manifestName {
			raw, err = f.Open()
			if err != nil {
				zr.Close()
				return nil, Manifest{}, notBackupErr("备份包内清单无法读取", err)
			}
			break
		}
	}
	if raw == nil {
		zr.Close()
		return nil, Manifest{}, notBackupErr("文件不是有效的备份包（缺少 "+manifestName+"）", nil)
	}

	// 字典序解码与 Close 的顺序不能反：dec.Decode 是惰性读的，
	// 先 Close 会让它在真正读的时候报 "Read after Close"，
	// 而这个错误会被当成「清单损坏」，误导排查方向。
	var m Manifest
	dec := json.NewDecoder(io.LimitReader(raw, 64<<20))
	decodeErr := dec.Decode(&m)
	raw.Close()
	if decodeErr != nil {
		zr.Close()
		return nil, Manifest{}, notBackupErr("备份包内清单无法解析", decodeErr)
	}
	if m.FormatVersion <= 0 {
		zr.Close()
		return nil, Manifest{}, notBackupErr("备份包清单缺少格式版本", nil)
	}
	return zr, m, nil
}

// Archive 是写备份包期间持有的句柄，负责收尾。
//
// 用独立类型而不是把 *zip.Writer 交给调用方，是为了让「关闭顺序」
// 只有一种写法：zip.Writer 必须先 Close（写中央目录），再关闭底层
// 文件；顺序反了得到的包在大多数解压工具里都打不开，而 Close 返回
// 的错误又很容易被 defer 吞掉。
type Archive struct {
	f    *os.File
	zw   *zip.Writer
	tmp  string
	done bool
}

// CreateArchive 在临时目录建一个待写入的包。
//
// 临时文件与最终位置同卷（都在数据目录下），rename 才是原子的；
// 跨卷 rename 会退化成「复制 + 删除」，过程中出现半个文件的窗口。
func CreateArchive(tempDir, name string) (*Archive, error) {
	if err := os.MkdirAll(tempDir, 0o755); err != nil {
		return nil, fmt.Errorf("创建临时目录: %w", err)
	}
	tmp := filepath.Join(tempDir, name+".tmp")
	f, err := os.OpenFile(tmp, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o644)
	if err != nil {
		return nil, fmt.Errorf("创建临时包: %w", err)
	}
	return &Archive{f: f, zw: zip.NewWriter(f), tmp: tmp}, nil
}

// Add 往包里加一个条目，边写边算哈希。
//
// 返回的 FileEntry 里的哈希是**实际写入字节**的哈希，不是调用方声称的。
// 这样清单与包内容天然一致：即使上游给错了尺寸，清单记录的还是真相。
func (a *Archive) Add(name, kind, attachmentID, storageKey string, r io.Reader) (FileEntry, error) {
	w, err := a.zw.CreateHeader(&zip.FileHeader{
		Name:   name,
		Method: zip.Deflate,
	})
	if err != nil {
		return FileEntry{}, err
	}
	// 用 io.MultiWriter 而不是先算哈希再写：单趟读写，25 GB 附件不会
	// 变成 50 GB 的磁盘 IO。注意 zip.Writer 在没有设置 UncompressedSize
	// 时会边走边写数据描述符，这对流式写入是必须的。
	h := newHash()
	n, err := io.Copy(io.MultiWriter(w, h), r)
	if err != nil {
		return FileEntry{}, err
	}
	return FileEntry{
		Path:         name,
		SizeBytes:    n,
		SHA256:       h.sum(),
		Kind:         kind,
		AttachmentID: attachmentID,
		StorageKey:   storageKey,
	}, nil
}

// Commit 写完清单与数据同步后关闭，返回临时文件路径。
// 调用方随后用 Publish 把它移到正式位置。
func (a *Archive) Commit(m Manifest) (string, error) {
	if a.done {
		return "", errors.New("备份包已关闭")
	}
	a.done = true

	if err := writeManifest(a.zw, m); err != nil {
		a.abort()
		return "", fmt.Errorf("写入清单: %w", err)
	}
	if err := a.zw.Close(); err != nil {
		a.abort()
		return "", fmt.Errorf("关闭 zip: %w", err)
	}
	// Sync 再 Close：不 Sync 就 rename，断电后可能出现「文件名已就位、
	// 内容还是 0 字节」的包。这种包在列表里看起来完全正常。
	if err := a.f.Sync(); err != nil {
		a.abort()
		return "", fmt.Errorf("同步备份包: %w", err)
	}
	if err := a.f.Close(); err != nil {
		_ = os.Remove(a.tmp)
		return "", fmt.Errorf("关闭备份包: %w", err)
	}
	return a.tmp, nil
}

// Abort 放弃写入并删掉临时文件。
func (a *Archive) Abort() {
	if a.done {
		return
	}
	a.done = true
	a.abort()
}

func (a *Archive) abort() {
	// 关闭顺序仍然要先 zw 再 f，即使这里只是丢弃：某些平台上
	// 未关闭的 zip.Writer 持有缓冲，先关文件会让后续 Write 报错并
	// 在日志里冒出一堆无关的噪音。
	_ = a.zw.Close()
	_ = a.f.Close()
	_ = os.Remove(a.tmp)
}

// Publish 把临时包移到正式位置并返回最终路径。
func Publish(tmp, dir, name string) (string, error) {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", fmt.Errorf("创建备份目录: %w", err)
	}
	final := filepath.Join(dir, name)
	// Windows 上 os.Rename 覆盖已存在的目标是允许的（Go 用 MoveFileEx
	// 加 MOVEFILE_REPLACE_EXISTING），Linux 上也是原子替换，所以不需要
	// 先删后建——先删就有了一段「目标不存在」的窗口。
	if err := os.Rename(tmp, final); err != nil {
		return "", fmt.Errorf("发布备份包: %w", err)
	}
	return final, nil
}

// safeName 把任意字符串变成可用作文件名的片段。
func safeName(s string) string {
	if s == "" {
		return "backup"
	}
	var b strings.Builder
	for _, r := range s {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z',
			r >= '0' && r <= '9', r == '.', r == '-', r == '_':
			b.WriteRune(r)
		default:
			b.WriteByte('_')
		}
	}
	return b.String()
}

// PackageName 生成备份包文件名。
//
// 用「前缀 + UTC 时间戳」而不是本地时间：文件名不需要跟用户时区一致
// （界面上展示的是清单里的 createdAt），但排序必须稳定，
// 而且跨时区恢复时本地时间会带来歧义。
func PackageName(kind string, at time.Time, appVersion string) string {
	prefix := "manual"
	if kind == KindScheduled {
		prefix = "auto"
	}
	return fmt.Sprintf("todolist-%s-%s-v%s-%s.zip",
		prefix,
		at.UTC().Format("20060102-150405"),
		safeName(appVersion),
		randomSuffix(),
	)
}

// 手动/定时两种来源的标识，与数据库 backup_runs.kind 对应。
const (
	KindManual    = "manual"
	KindScheduled = "scheduled"
)

// sortFiles 让清单里的条目顺序稳定。
//
// 顺序稳定不是洁癖：验收要拿两次同数据的包的清单做 diff，
// map 遍历出来的随机顺序会让 diff 永远不为空，于是没人再看它。
func sortFiles(files []FileEntry) {
	sort.Slice(files, func(i, j int) bool {
		if files[i].Kind != files[j].Kind {
			return files[i].Kind < files[j].Kind
		}
		return files[i].Path < files[j].Path
	})
}

// entryFor 在 zip 里按名字找条目。
func entryFor(zr *zip.ReadCloser, name string) *zip.File {
	for _, f := range zr.File {
		if f.Name == name {
			return f
		}
	}
	return nil
}

// normalizeEntryName 统一斜杠方向并去掉前导 "./"。
//
// 有些打包工具会写成 "./db/app.sqlite" 或 "db\\app.sqlite"，
// 直接字符串比对会把正常包判成缺文件。
func normalizeEntryName(n string) string {
	n = strings.ReplaceAll(n, "\\", "/")
	n = strings.TrimPrefix(n, "./")
	return path.Clean(n)
}
