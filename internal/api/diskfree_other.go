//go:build !unix

package api

// diskFree is unknown on this platform.
func diskFree(string) int64 { return -1 }
