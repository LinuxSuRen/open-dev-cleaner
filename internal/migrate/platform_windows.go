//go:build windows

package migrate

import (
	"os"
	"path/filepath"
	"strings"
)

// isMountPoint: Windows volumes are identified by drive letters, and
// Docker's data root is handled manually there, so this check is unused.
func isMountPoint(path string) bool { return false }

// isRoot is only relevant to the Linux Docker strategy.
func isRoot() bool { return false }

// sameVolume compares volume names (C:, D:, \\server\share).
func sameVolume(a, b string) bool {
	return strings.EqualFold(filepath.VolumeName(a), filepath.VolumeName(b))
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
