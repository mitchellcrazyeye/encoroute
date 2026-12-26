//go:build windows

package storage

import (
	"io/fs"

	"golang.org/x/sys/windows"
)

type fileKey struct{}

// keyOf: hard links are not tracked on Windows (development only), so they count twice.
func keyOf(fs.FileInfo) (fileKey, bool) { return fileKey{}, false }

// DiskSpace returns the size of the volume holding path and the space available to us.
func DiskSpace(path string) (total, free int64, ok bool) {
	p, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return 0, 0, false
	}
	var avail, tot, totFree uint64
	if err := windows.GetDiskFreeSpaceEx(p, &avail, &tot, &totFree); err != nil {
		return 0, 0, false
	}
	return int64(tot), int64(avail), true
}
