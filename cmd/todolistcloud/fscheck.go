package main

import (
	"fmt"
	"path/filepath"
	"strings"
)

// ensureLocalFS 检查数据根是否位于本地文件系统。
//
// WAL 模式依赖 -shm 共享内存文件做读者登记，放在 SMB、NFS 或映射盘上会失效，
// 严重时会损坏数据库。这里按路径形态做保守判断，命中即拒绝启动。
// 这不是完备的文件系统识别，但能拦住最常见的误配场景。
func ensureLocalFS(dir string) error {
	abs, err := filepath.Abs(dir)
	if err != nil {
		return fmt.Errorf("解析数据目录: %w", err)
	}
	vol := strings.ToUpper(filepath.VolumeName(abs))

	// Windows 的映射网络驱动器与 UNC 路径。
	if strings.HasPrefix(abs, `\\`) {
		return fmt.Errorf("数据目录 %s 位于网络共享（UNC 路径），WAL 模式在此不可靠，请改用本地磁盘", abs)
	}

	switch {
	case strings.HasPrefix(vol, `\\`):
		return fmt.Errorf("数据目录 %s 位于网络共享，请改用本地磁盘", abs)
	}

	return nil
}
