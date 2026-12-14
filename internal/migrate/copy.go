package migrate

import (
	"context"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"time"
)

// copyStats counts what a copy actually wrote.
type copyStats struct {
	Files int64
	Bytes int64 // logical bytes
	Links int64
}

// copyTree copies src to dst recursively, preserving permission bits,
// modification times, and symlinks (as links). Read-only directories are
// created writable and restored afterwards. Special files (sockets,
// devices, FIFOs) are refused instead of being silently dropped: a cache
// that contains one cannot be verified, so migrating it could lose data.
//
// progress is called with the cumulative logical byte count, throttled by
// the caller as needed. The copy honors ctx between chunks.
func copyTree(ctx context.Context, src, dst string, progress func(int64)) (copyStats, error) {
	var st copyStats
	type dirMode struct {
		path string
		mode os.FileMode
	}
	var dirs []dirMode

	err := filepath.WalkDir(src, func(path string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		rel, err := filepath.Rel(src, path)
		if err != nil {
			return err
		}
		out := filepath.Join(dst, rel)
		info, err := d.Info()
		if err != nil {
			return err
		}

		switch {
		case d.IsDir():
			if err := os.MkdirAll(out, 0o755); err != nil {
				return err
			}
			dirs = append(dirs, dirMode{out, info.Mode().Perm()})
		case info.Mode()&os.ModeSymlink != 0:
			link, err := os.Readlink(path)
			if err != nil {
				return err
			}
			if err := os.Symlink(link, out); err != nil {
				return err
			}
			st.Links++
		case info.Mode().IsRegular():
			if err := copyFile(ctx, path, out, info.Mode().Perm(), info.ModTime(), &st, progress); err != nil {
				return err
			}
		default:
			return fmt.Errorf("%s 是特殊文件(套接字/设备),无法安全迁移", path)
		}
		return nil
	})
	if err != nil {
		return st, err
	}

	// Restore directory modes deepest-first (children before parents) so
	// read-only caches such as GOMODCACHE end up exactly as before.
	for i := len(dirs) - 1; i >= 0; i-- {
		if err := os.Chmod(dirs[i].path, dirs[i].mode); err != nil {
			return st, err
		}
	}
	return st, nil
}

func copyFile(ctx context.Context, src, dst string, perm os.FileMode, modTime time.Time, st *copyStats, progress func(int64)) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()

	out, err := os.OpenFile(dst, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}

	buf := make([]byte, 256*1024)
	var copiedSinceProgress int64
	for {
		if err := ctx.Err(); err != nil {
			out.Close()
			return err
		}
		n, readErr := in.Read(buf)
		if n > 0 {
			if _, err := out.Write(buf[:n]); err != nil {
				out.Close()
				return err
			}
			st.Bytes += int64(n)
			copiedSinceProgress += int64(n)
			if progress != nil && copiedSinceProgress >= 16<<20 {
				progress(st.Bytes)
				copiedSinceProgress = 0
			}
		}
		if readErr == io.EOF {
			break
		}
		if readErr != nil {
			out.Close()
			return readErr
		}
	}
	if err := out.Close(); err != nil {
		return err
	}
	if err := os.Chmod(dst, perm); err != nil {
		return err
	}
	if !modTime.IsZero() {
		_ = os.Chtimes(dst, modTime, modTime)
	}
	st.Files++
	return nil
}

// treeUsage returns the logical bytes and regular file count of a tree,
// following the same rules as copyTree (links are not followed).
func treeUsage(root string) (bytes, files int64, err error) {
	err = filepath.WalkDir(root, func(path string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if d.IsDir() {
			return nil
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		if info.Mode().IsRegular() {
			bytes += info.Size()
			files++
		}
		return nil
	})
	return bytes, files, err
}

// fileMeta captures the fields that change when a tool writes to a cache.
type fileMeta struct {
	Mode    os.FileMode
	Size    int64
	ModTime time.Time
	Link    string
}

// snapshotTree records every entry of a tree (mode, size, mtime, symlink
// target) plus the logical byte count. Comparing the snapshot after the
// copy detects any concurrent writer, including same-size rewrites.
func snapshotTree(root string) (map[string]fileMeta, int64, error) {
	snap := make(map[string]fileMeta, 1024)
	var bytes int64
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return err
		}
		m := fileMeta{Mode: info.Mode(), Size: info.Size(), ModTime: info.ModTime()}
		if info.Mode()&os.ModeSymlink != 0 {
			if link, err := os.Readlink(path); err == nil {
				m.Link = link
			}
		}
		if info.Mode().IsRegular() {
			bytes += info.Size()
		}
		snap[rel] = m
		return nil
	})
	return snap, bytes, err
}

// verifySnapshot compares a fresh walk of root with a previous snapshot.
func verifySnapshot(root string, snap map[string]fileMeta) error {
	current, _, err := snapshotTree(root)
	if err != nil {
		return err
	}
	if len(current) != len(snap) {
		return fmt.Errorf("目录项数量从 %d 变为 %d", len(snap), len(current))
	}
	for rel, before := range snap {
		after, ok := current[rel]
		if !ok {
			return fmt.Errorf("%s 在复制过程中被删除", rel)
		}
		if before.Mode != after.Mode || before.Size != after.Size ||
			!before.ModTime.Equal(after.ModTime) || before.Link != after.Link {
			return fmt.Errorf("%s 在复制过程中发生变化", rel)
		}
	}
	return nil
}

// compareTrees verifies a copy entry by entry: same names, same file types,
// same sizes/permissions for regular files and identical symlink targets.
// It catches truncation, missing files and wrong metadata that an aggregate
// byte count would miss.
func compareTrees(src, dst string) error {
	srcEntries, err := os.ReadDir(src)
	if err != nil {
		return fmt.Errorf("读取源目录 %s 失败: %w", src, err)
	}
	dstEntries, err := os.ReadDir(dst)
	if err != nil {
		return fmt.Errorf("读取目标目录 %s 失败: %w", dst, err)
	}
	if len(srcEntries) != len(dstEntries) {
		return fmt.Errorf("%s 有 %d 个条目,目标 %s 有 %d 个", src, len(srcEntries), dst, len(dstEntries))
	}
	for i, se := range srcEntries {
		name := se.Name()
		if dstEntries[i].Name() != name {
			return fmt.Errorf("%s 的条目与目标不一致: 源为 %s,目标为 %s", src, name, dstEntries[i].Name())
		}
		sp := filepath.Join(src, name)
		dp := filepath.Join(dst, name)
		sInfo, err := os.Lstat(sp)
		if err != nil {
			return err
		}
		dInfo, err := os.Lstat(dp)
		if err != nil {
			return fmt.Errorf("目标缺少 %s: %w", dp, err)
		}
		if sInfo.Mode().Type() != dInfo.Mode().Type() {
			return fmt.Errorf("%s 的文件类型与目标不一致", sp)
		}
		switch {
		case sInfo.IsDir():
			if err := compareTrees(sp, dp); err != nil {
				return err
			}
		case sInfo.Mode()&os.ModeSymlink != 0:
			sLink, err := os.Readlink(sp)
			if err != nil {
				return err
			}
			dLink, err := os.Readlink(dp)
			if err != nil {
				return err
			}
			if sLink != dLink {
				return fmt.Errorf("%s 的链接目标与目标不一致", sp)
			}
		case sInfo.Mode().IsRegular():
			if sInfo.Size() != dInfo.Size() {
				return fmt.Errorf("%s 的大小为 %d,目标为 %d", sp, sInfo.Size(), dInfo.Size())
			}
			if sInfo.Mode().Perm() != dInfo.Mode().Perm() {
				return fmt.Errorf("%s 的权限与目标不一致", sp)
			}
		}
	}
	return nil
}

// removeAllWritable makes directories writable (and files non-readonly on
// Windows) before removing them; Go module caches contain read-only
// directories/files that would otherwise fail with permission denied.
func removeAllWritable(path string) error {
	_ = filepath.WalkDir(path, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil // keep going; RemoveAll reports the final error
		}
		if d.IsDir() {
			_ = os.Chmod(p, 0o700)
		} else {
			_ = os.Chmod(p, 0o600)
		}
		return nil
	})
	return os.RemoveAll(path)
}

// emptyDir reports whether path is an existing, empty directory.
func emptyDir(path string) bool {
	entries, err := os.ReadDir(path)
	return err == nil && len(entries) == 0
}
