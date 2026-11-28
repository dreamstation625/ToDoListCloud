package backup

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
)

// attachIndexEntry 是快照里一条附件记录在磁盘上的位置。
type attachIndexEntry struct {
	ID         string
	StorageKey string
}

// entryWriter 是往包里加条目的最小接口，*Archive 满足它。
// 抽成接口只是为了让 collectAttachments 能在测试里不建真 zip。
type entryWriter interface {
	Add(name, kind, attachmentID, storageKey string, r io.Reader) (FileEntry, error)
}

// collectAttachments 按快照索引从磁盘逐个读文件、算哈希、写入包。
//
// 这里**不**信任数据库里的 sha256 与 size_bytes，而是重新算一遍：
// 数据库记录的是上传当时的真相，磁盘上那份文件可能已被就地损坏
// （磁盘坏道、误操作、被别的程序改过）。备份是最后一道防线，
// 它必须记录「现在磁盘上真实是什么」，而不是「当初写进去的是什么」。
//
// 这与后面 Verify 的「比对包内哈希」是两件事，不能互相替代：
// 前者防的是源文件变了，后者防的是包写坏了。
//
// missing 收集「索引里有、磁盘上没有」的附件 id。这种情况不当作致命
// 错误：一个丢失的附件不该让整份备份作废——用户更需要的是「其余数据
// 都备下来了，并且明确知道少了哪个文件」，而不是一个也没有。调用方
// 把 missing 写进清单，恢复时如实报告。
func collectAttachments(root string, entries []attachIndexEntry, w entryWriter) (files []FileEntry, missing []string, err error) {
	for _, e := range entries {
		rel := filepath.FromSlash(e.StorageKey)
		// 拒绝任何越出附件根的路径。storage_key 由服务端生成，正常不会
		// 出问题；但它是从**数据库**读出来的，而数据库可能来自一份别处
		// 导入的备份。不做这一步就等于允许别人构造一条
		// storage_key = "../../etc/passwd" 的记录把任意文件打进包里。
		if !isInside(root, rel) {
			return files, missing, fmt.Errorf("附件路径越界: %s", e.StorageKey)
		}
		full := filepath.Join(root, rel)

		f, err := os.Open(full)
		if err != nil {
			if os.IsNotExist(err) {
				missing = append(missing, e.ID)
				continue
			}
			return files, missing, fmt.Errorf("读取附件 %s: %w", e.ID, err)
		}

		// zip 内的路径统一用正斜杠：ZIP 规范要求，且 Windows 上用反斜杠
		// 写的名字在 Linux 解压会变成一个带反斜杠的文件名。
		name := path.Join(attachPrefix, filepath.ToSlash(e.StorageKey))
		fe, addErr := w.Add(name, KindAttachment, e.ID, e.StorageKey, f)
		f.Close()
		if addErr != nil {
			return files, missing, fmt.Errorf("写入附件 %s: %w", e.ID, addErr)
		}
		files = append(files, fe)
	}
	return files, missing, nil
}

// hashReader 读到底并返回 sha256 十六进制串与字节数。
func hashReader(r io.Reader) (string, int64, error) {
	h := sha256.New()
	n, err := io.Copy(h, r)
	if err != nil {
		return "", 0, err
	}
	return hex.EncodeToString(h.Sum(nil)), n, nil
}

// hashFile 计算磁盘文件的 sha256。
func hashFile(p string) (string, int64, error) {
	f, err := os.Open(p)
	if err != nil {
		return "", 0, err
	}
	defer f.Close()
	return hashReader(f)
}

// isInside 判断 rel 拼到 root 之后是否仍在 root 之内。
//
// 不能用 strings.HasPrefix 直接比字符串：root=/data/att 时
// /data/attacker 也会通过前缀检查。先 Clean 再补分隔符才安全。
//
// 只做词法检查不做 EvalSymlinks：附件目录下不应有符号链接，
// 真有也是部署者放进来的；跟随链接去解析会把「一个软链到 /etc」
// 这种明显危险的东西变成合法路径，反而更糟。词法检查足够拦住
// 构造出来的 ../ 序列，这正是要防的那一类。
func isInside(root, rel string) bool {
	if rel == "" || filepath.IsAbs(rel) {
		return false
	}
	root = filepath.Clean(root)
	full := filepath.Clean(filepath.Join(root, rel))
	if full == root {
		return true
	}
	return len(full) > len(root) && full[:len(root)+1] == root+string(os.PathSeparator)
}
