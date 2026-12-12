// Package fsutil has small filesystem helpers.
package fsutil

import (
	"io/fs"
	"os"
	"path/filepath"
	"syscall"
	"time"
)

// Usage is the measured footprint of a file tree.
type Usage struct {
	Bytes  int64     // allocated bytes on disk (hard links counted once)
	Files  int       // number of non-directory entries
	Newest time.Time // newest modification time of any entry
}

// DiskUsage walks root without following symlinks. Unreadable entries below
// root are skipped; an error is returned only if root itself is unreadable.
func DiskUsage(root string) (Usage, error) {
	var u Usage
	seen := map[[2]uint64]bool{}
	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			if p == root {
				return err
			}
			return nil
		}
		info, err := d.Info()
		if err != nil {
			return nil
		}
		if st, ok := info.Sys().(*syscall.Stat_t); ok {
			if !d.IsDir() && uint64(st.Nlink) > 1 {
				key := [2]uint64{uint64(st.Dev), uint64(st.Ino)}
				if seen[key] {
					return nil
				}
				seen[key] = true
			}
			u.Bytes += int64(st.Blocks) * 512
		} else {
			u.Bytes += info.Size()
		}
		if !d.IsDir() {
			u.Files++
		}
		if mt := info.ModTime(); mt.After(u.Newest) {
			u.Newest = mt
		}
		return nil
	})
	return u, err
}

// RemoveAllForce removes p like os.RemoveAll, and if that fails, makes the
// directories writable (Go's module cache is read-only) and tries again.
// Symlinks are never followed.
func RemoveAllForce(p string) error {
	if err := os.RemoveAll(p); err == nil {
		return nil
	}
	_ = filepath.WalkDir(p, func(path string, d fs.DirEntry, err error) error {
		if d != nil && d.IsDir() {
			_ = os.Chmod(path, 0o700)
		}
		return nil
	})
	return os.RemoveAll(p)
}

// FreeBytes returns the space available to the user on the volume of p.
func FreeBytes(p string) int64 {
	var s syscall.Statfs_t
	if err := syscall.Statfs(p, &s); err != nil {
		return -1
	}
	return int64(s.Bavail) * int64(s.Bsize)
}
