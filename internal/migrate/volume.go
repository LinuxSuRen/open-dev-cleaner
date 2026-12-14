package migrate

import (
	"github.com/LinuxSuRen/open-dev-cleaner/internal/scan"
)

// freeSpaceAt returns the free bytes of the volume containing path. Unknown
// volumes (network shares, unmounted paths) return 0.
func freeSpaceAt(path string) int64 {
	existing := nearestExisting(path)
	bestLen := -1
	var free int64
	for _, v := range scan.ListVolumes() {
		if v.Path == "" || !pathWithin(existing, v.Path) {
			continue
		}
		if len(v.Path) > bestLen {
			bestLen = len(v.Path)
			free = v.Free
		}
	}
	if bestLen < 0 || free < 0 {
		return 0
	}
	return free
}

// hasSpaceFor reports whether the volume holding target has room for need.
// A zero "free" means the volume could not be inspected: be permissive and
// let the copy fail rather than blocking a valid destination.
func hasSpaceFor(target string, need int64) (bool, int64) {
	if need <= 0 {
		return true, 0
	}
	free := freeSpaceAt(target)
	if free <= 0 {
		return true, 0
	}
	const slack = 64 << 20 // leave some headroom for filesystem metadata
	// Copies may use more blocks on a target filesystem with a larger block
	// size or without hard-link sharing; budget 5% on top of the source size.
	required := need + need/20 + slack
	return free >= required, free
}
