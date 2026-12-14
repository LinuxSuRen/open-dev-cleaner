//go:build !windows

package migrate

import (
	"os"
	"path/filepath"
	"syscall"
)

// isMountPoint reports whether path is the root of its own filesystem
// (a dedicated disk mounted at e.g. /var/lib/docker). Migrating such a
// directory is meaningless: it already lives on its own volume.
func isMountPoint(path string) bool {
	fi, err := os.Stat(path)
	if err != nil || !fi.IsDir() {
		return false
	}
	parent := filepath.Dir(path)
	if parent == path {
		return true // filesystem root
	}
	pfi, err := os.Stat(parent)
	if err != nil {
		return false
	}
	a, okA := fi.Sys().(*syscall.Stat_t)
	b, okB := pfi.Sys().(*syscall.Stat_t)
	return okA && okB && a.Dev != b.Dev
}

// isRoot reports whether the process can move Docker's system data root.
func isRoot() bool { return os.Geteuid() == 0 }

// sameVolume reports whether both paths live on the same filesystem.
func sameVolume(a, b string) bool {
	fa, err := os.Stat(a)
	if err != nil {
		fa, err = os.Stat(nearestExisting(a))
		if err != nil {
			return false
		}
	}
	fb, err := os.Stat(b)
	if err != nil {
		fb, err = os.Stat(nearestExisting(b))
		if err != nil {
			return false
		}
	}
	sa, okA := fa.Sys().(*syscall.Stat_t)
	sb, okB := fb.Sys().(*syscall.Stat_t)
	return okA && okB && sa.Dev == sb.Dev
}

// nearestExisting walks up until an existing path is found.
func nearestExisting(path string) string {
	p := filepath.Clean(path)
	for {
		if _, err := os.Stat(p); err == nil {
			return p
		}
		parent := filepath.Dir(p)
		if parent == p {
			return p
		}
		p = parent
	}
}
