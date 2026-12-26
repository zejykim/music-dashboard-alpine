//go:build !linux

package local

func isMountPoint(string) bool {
	return false
}
