//go:build !windows

package migrate

import (
	"fmt"
	"os"
	"path/filepath"
)

// createDirLink leaves a symbolic link at link pointing at target.
func createDirLink(target, link string) error {
	return os.Symlink(target, link)
}

// readDirLink resolves path when it is a symbolic link. It returns an
// absolute, cleaned target.
func readDirLink(path string) (string, bool) {
	fi, err := os.Lstat(path)
	if err != nil || fi.Mode()&os.ModeSymlink == 0 {
		return "", false
	}
	target, err := os.Readlink(path)
	if err != nil {
		return "", false
	}
	if !filepath.IsAbs(target) {
		target = filepath.Join(filepath.Dir(path), target)
	}
	return filepath.Clean(target), true
}

// removeDirLink removes the link itself, never its target.
func removeDirLink(path string) error {
	fi, err := os.Lstat(path)
	if err != nil {
		return err
	}
	if fi.Mode()&os.ModeSymlink == 0 {
		return fmt.Errorf("%s 不是符号链接", path)
	}
	return os.Remove(path)
}
