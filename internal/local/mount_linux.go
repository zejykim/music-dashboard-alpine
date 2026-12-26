//go:build linux

package local

import (
	"os"
	"path/filepath"
	"syscall"
)

func isMountPoint(path string) bool {
	if path == "" || path == "/" {
		return false
	}
	info, err := os.Stat(path)
	if err != nil || !info.IsDir() {
		return false
	}
	parentInfo, err := os.Stat(filepath.Dir(path))
	if err != nil {
		return false
	}
	st, ok1 := info.Sys().(*syscall.Stat_t)
	pst, ok2 := parentInfo.Sys().(*syscall.Stat_t)
	if !ok1 || !ok2 {
		return false
	}
	return st.Dev != pst.Dev
}
