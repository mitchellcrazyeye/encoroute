//go:build unix

package storage

import (
	"io/fs"
	"syscall"
)

type fileKey struct{ dev, ino uint64 }

// keyOf identifies a file across hard links.
func keyOf(info fs.FileInfo) (fileKey, bool) {
	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok || st.Nlink < 2 {
		return fileKey{}, false
	}
	return fileKey{uint64(st.Dev), uint64(st.Ino)}, true //nolint:unconvert // field types differ by OS
}

// DiskSpace returns the size of the filesystem holding path and the space available to us.
func DiskSpace(path string) (total, free int64, ok bool) {
	var st syscall.Statfs_t
	if err := syscall.Statfs(path, &st); err != nil {
		return 0, 0, false
	}
	return int64(st.Blocks) * int64(st.Bsize), int64(st.Bavail) * int64(st.Bsize), true //nolint:unconvert
}
