//go:build windows

package migrate

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

// createDirLink creates a directory junction (mklink /J). Junctions do not
// need the symbolic-link privilege, so an ordinary user can create them.
// If mklink is unavailable we fall back to a plain symlink.
func createDirLink(target, link string) error {
	// cmd.exe expands %VAR% even inside quotes; refuse such paths rather
	// than let the shell rewrite the destination.
	if strings.ContainsAny(link+target, "%\r\n\"") {
		return fmt.Errorf("路径包含 cmd.exe 无法安全处理的字符(: %s)", link)
	}
	out, err := exec.Command("cmd", "/c", "mklink", "/J", link, target).CombinedOutput()
	if err == nil {
		return nil
	}
	if symErr := os.Symlink(target, link); symErr != nil {
		msg := strings.TrimSpace(string(out))
		if msg == "" {
			msg = err.Error()
		}
		return fmt.Errorf("创建目录联接失败: %s", msg)
	}
	return nil
}

// readDirLink resolves a symbolic link or directory junction. Go's
// os.Readlink understands both reparse tags on Windows.
func readDirLink(path string) (string, bool) {
	target, err := os.Readlink(path)
	if err != nil || target == "" {
		return "", false
	}
	if !filepath.IsAbs(target) {
		target = filepath.Join(filepath.Dir(path), target)
	}
	return filepath.Clean(target), true
}

// removeDirLink removes the junction/link without touching its target.
func removeDirLink(path string) error {
	// RemoveDirectory on a junction removes only the reparse point.
	return os.Remove(path)
}
