package migrate

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/LinuxSuRen/open-dev-cleaner/internal/scan"
)

// Engine executes migrations and reverts. Both operations are serialized
// by the caller (server: one at a time) because they move large trees.
type Engine struct {
	Env   *scan.Env
	State *State

	// daemonConfig overrides Docker's daemon.json path (empty = platform
	// default). assumeRoot relaxes the root check. Both exist so the Docker
	// strategy can be tested without touching /etc or running as root.
	daemonConfig string
	assumeRoot   bool
}

func (e *Engine) configPath() string {
	if e.daemonConfig != "" {
		return e.daemonConfig
	}
	return dockerDaemonConfig
}

func (e *Engine) canManageDocker() bool { return isRoot() || e.assumeRoot }

// NewEngine builds an engine reading the persisted migration ledger.
func NewEngine(env *scan.Env) *Engine {
	return &Engine{Env: env, State: LoadState()}
}

// MigrateRequest describes a migration batch.
type MigrateRequest struct {
	Candidates []*Candidate
	TargetRoot string
	DryRun     bool
}

// logger writes human readable progress to the caller's stream (CLI stdout
// or the SSE log pipe).
type logger struct{ w io.Writer }

func (l logger) printf(format string, args ...any) {
	if l.w == nil {
		return
	}
	fmt.Fprintf(l.w, format+"\n", args...)
}

// Migrate moves every candidate under Root/<subdir>.
func (e *Engine) Migrate(ctx context.Context, req MigrateRequest, out io.Writer) []Result {
	lg := logger{out}
	root, rootErr := e.prepareTargetRoot(req.TargetRoot, req.DryRun)
	if rootErr != nil {
		lg.printf("[错误] %v", rootErr)
	}

	results := make([]Result, 0, len(req.Candidates))
	for _, c := range req.Candidates {
		if ctx.Err() != nil {
			results = append(results, Result{ID: c.ID, Title: c.Title, Message: "已取消"})
			continue
		}
		if rootErr != nil {
			results = append(results, Result{ID: c.ID, Title: c.Title, From: c.Path, Message: rootErr.Error()})
			continue
		}
		results = append(results, e.migrateOne(ctx, c, root, req.DryRun, lg))
	}
	return results
}

// Revert moves recorded migrations back. Only candidates whose symlink and
// ledger record agree are touched.
func (e *Engine) Revert(ctx context.Context, candidates []*Candidate, dry bool, out io.Writer) []Result {
	lg := logger{out}
	results := make([]Result, 0, len(candidates))
	for _, c := range candidates {
		if ctx.Err() != nil {
			results = append(results, Result{ID: c.ID, Title: c.Title, Message: "已取消"})
			continue
		}
		if c.Strategy == StrategyDockerDataRoot || c.Strategy == StrategyManual {
			results = append(results, e.revertDocker(ctx, c, dry, lg))
			continue
		}
		results = append(results, e.revertLink(ctx, c, dry, lg))
	}
	return results
}

func (e *Engine) migrateOne(ctx context.Context, c *Candidate, root string, dry bool, lg logger) Result {
	switch c.Status {
	case StatusReady:
		// continue below
	case StatusMigrated:
		return Result{ID: c.ID, Title: c.Title, From: c.Path, To: c.MigratedTo,
			Message: "该缓存已经迁移到 " + c.MigratedTo}
	default:
		return Result{ID: c.ID, Title: c.Title, From: c.Path, Message: "当前不可迁移: " + c.Note}
	}

	if link, ok := readDirLink(c.Path); ok {
		return Result{ID: c.ID, Title: c.Title, From: c.Path, Message: "源目录已经是链接,指向 " + link}
	}
	if !scan.IsDir(c.Path) {
		msg := "源目录不存在或不是目录"
		if note := leftoverNote(c.Path); note != "" {
			msg += ";" + note
		}
		return Result{ID: c.ID, Title: c.Title, From: c.Path, Message: msg}
	}

	target := filepath.Join(root, c.Subdir)
	// Validate against resolved paths: a symlinked target root that points
	// inside the source would make the copy recurse forever.
	realSrc, err := realPathOf(c.Path)
	if err != nil {
		return Result{ID: c.ID, Title: c.Title, From: c.Path, Message: "无法解析源目录路径: " + err.Error()}
	}
	realTarget, err := realPathOf(target)
	if err != nil {
		return Result{ID: c.ID, Title: c.Title, From: c.Path, To: target,
			Message: "无法解析目标目录路径: " + err.Error()}
	}
	if err := validateMove(realSrc, realTarget); err != nil {
		return Result{ID: c.ID, Title: c.Title, From: c.Path, To: target, Message: err.Error()}
	}
	if fi, err := os.Lstat(target); err == nil {
		if !fi.IsDir() || !emptyDir(target) {
			return Result{ID: c.ID, Title: c.Title, From: c.Path, To: target,
				Message: "目标目录已存在且非空: " + target}
		}
	} else if !os.IsNotExist(err) {
		return Result{ID: c.ID, Title: c.Title, From: c.Path, To: target,
			Message: "无法访问目标目录: " + err.Error()}
	}

	if c.Strategy == StrategyDockerDataRoot {
		return e.migrateDocker(ctx, c, target, dry, lg)
	}
	if c.Strategy != StrategyLink {
		return Result{ID: c.ID, Title: c.Title, From: c.Path, To: target, Message: "该缓存不支持自动迁移"}
	}
	return e.migrateLink(ctx, c, target, dry, lg)
}

func (e *Engine) migrateLink(ctx context.Context, c *Candidate, target string, dry bool, lg logger) Result {
	res := Result{ID: c.ID, Title: c.Title, From: c.Path, To: target}
	size := c.Size
	snap, logical, err := snapshotTree(c.Path)
	if err != nil {
		res.Message = "无法读取源目录: " + err.Error()
		return res
	}
	if sameVolume(c.Path, target) {
		lg.printf("[提示] %s 与源目录在同一分区,迁移只改变位置,不会释放磁盘空间", target)
	}
	if ok, free := hasSpaceFor(target, logical); !ok {
		res.Message = fmt.Sprintf("目标分区剩余 %s,不足以容纳 %s", scan.FormatSize(free), scan.FormatSize(size))
		return res
	}
	if dry {
		res.OK = true
		res.Bytes = size
		res.Message = fmt.Sprintf("[dry-run] 将迁移 %s → %s (%s)", c.Path, target, scan.FormatSize(size))
		lg.printf("%s", res.Message)
		return res
	}

	lg.printf("[迁移] %s: %s → %s (%s)", c.Title, c.Path, target, scan.FormatSize(size))
	if _, err := e.copyWithProgress(ctx, c.Path, target, logical, lg); err != nil {
		removeAllWritable(target)
		res.Message = "复制失败: " + err.Error()
		lg.printf("[失败] %s", res.Message)
		return res
	}
	if err := compareTrees(c.Path, target); err != nil {
		removeAllWritable(target)
		res.Message = "复制校验失败: " + err.Error()
		lg.printf("[失败] %s", res.Message)
		return res
	}
	if err := verifySnapshot(c.Path, snap); err != nil {
		removeAllWritable(target)
		res.Message = "复制完成但源目录已变化,已中止;请关闭正在使用该缓存的程序后重试: " + err.Error()
		lg.printf("[失败] %s", res.Message)
		return res
	}

	// Swap: rename the original out of the way, then leave a link in its
	// place. If link creation fails the original is restored untouched.
	old := c.Path + ".odc-old-" + time.Now().Format("20060102150405")
	if err := os.Rename(c.Path, old); err != nil {
		removeAllWritable(target)
		res.Message = "移动源目录失败: " + err.Error()
		lg.printf("[失败] %s", res.Message)
		return res
	}
	if err := createDirLink(target, c.Path); err != nil {
		if restoreErr := os.Rename(old, c.Path); restoreErr != nil {
			// Keep the verified copy: the original tree still exists,
			// just under the temporary name.
			res.Message = fmt.Sprintf("创建链接失败(%v),且还原源目录失败(%v);数据保留在 %s,目标副本 %s 未删除",
				err, restoreErr, old, target)
			lg.printf("[失败] %s", res.Message)
			return res
		}
		removeAllWritable(target)
		res.Message = "创建链接失败,已还原源目录: " + err.Error()
		lg.printf("[失败] %s", res.Message)
		return res
	}

	rec := Record{
		ID: c.ID, Tool: c.Tool, Source: c.Path, Target: target,
		Strategy: StrategyLink, MigratedAt: time.Now(),
	}
	if err := e.State.Put(rec); err != nil {
		lg.printf("[警告] 迁移记录写入失败,迁回需要手动处理: %v", err)
	} else {
		res.Recorded = true
	}
	if err := removeAllWritable(old); err != nil {
		lg.printf("[警告] 旧目录清理失败,可手动删除: %s (%v)", old, err)
	}

	res.OK = true
	res.Bytes = size
	res.Message = fmt.Sprintf("已迁移到 %s,释放原分区约 %s", target, scan.FormatSize(size))
	lg.printf("[完成] %s", res.Message)
	return res
}

func (e *Engine) revertLink(ctx context.Context, c *Candidate, dry bool, lg logger) Result {
	res := Result{ID: c.ID, Title: c.Title}
	linkTarget, ok := readDirLink(c.Path)
	if !ok {
		res.Message = "当前路径不是迁移链接,无需迁回"
		return res
	}
	res.From = linkTarget
	res.To = c.Path

	rec, ok := e.State.Find(c.Path)
	if !ok {
		res.Message = "未找到本工具的迁移记录,出于安全考虑不自动迁回"
		return res
	}
	if !samePath(rec.Target, linkTarget) {
		res.Message = "链接目标与迁移记录不一致,请手动处理"
		return res
	}
	if err := validateMove(linkTarget, c.Path); err != nil {
		res.Message = err.Error()
		return res
	}
	restore := c.Path + ".odc-restore-" + time.Now().Format("20060102150405")
	if scan.Exists(restore) {
		res.Message = "临时还原目录已存在,请先清理: " + restore
		return res
	}
	snap, logical, err := snapshotTree(linkTarget)
	if err != nil {
		res.Message = "无法读取迁移目标目录: " + err.Error()
		return res
	}
	if ok, free := hasSpaceFor(c.Path, logical); !ok {
		res.Message = fmt.Sprintf("原分区剩余 %s,不足以容纳 %s", scan.FormatSize(free), scan.FormatSize(c.Size))
		return res
	}
	if dry {
		res.OK = true
		res.Bytes = c.Size
		res.Message = fmt.Sprintf("[dry-run] 将把 %s 迁回 %s (%s)", linkTarget, c.Path, scan.FormatSize(c.Size))
		lg.printf("%s", res.Message)
		return res
	}

	lg.printf("[迁回] %s: %s → %s", c.Title, linkTarget, c.Path)
	if _, err := e.copyWithProgress(ctx, linkTarget, restore, logical, lg); err != nil {
		removeAllWritable(restore)
		res.Message = "复制失败: " + err.Error()
		lg.printf("[失败] %s", res.Message)
		return res
	}
	if err := compareTrees(linkTarget, restore); err != nil {
		removeAllWritable(restore)
		res.Message = "复制校验失败: " + err.Error()
		lg.printf("[失败] %s", res.Message)
		return res
	}
	if err := verifySnapshot(linkTarget, snap); err != nil {
		removeAllWritable(restore)
		res.Message = "复制完成但缓存目录已变化,已中止;请关闭正在使用该缓存的程序后重试: " + err.Error()
		lg.printf("[失败] %s", res.Message)
		return res
	}
	if err := removeDirLink(c.Path); err != nil {
		removeAllWritable(restore)
		res.Message = "删除链接失败: " + err.Error()
		lg.printf("[失败] %s", res.Message)
		return res
	}
	if err := os.Rename(restore, c.Path); err != nil {
		if linkErr := createDirLink(linkTarget, c.Path); linkErr != nil {
			res.Message = fmt.Sprintf("还原目录失败(%v),且恢复链接失败(%v);完整数据位于 %s,迁移目标 %s 未删除",
				err, linkErr, restore, linkTarget)
		} else {
			res.Message = "还原目录失败,已恢复链接;完整副本位于 " + restore + ": " + err.Error()
		}
		lg.printf("[失败] %s", res.Message)
		return res
	}
	if err := removeAllWritable(linkTarget); err != nil {
		lg.printf("[警告] 迁移目标目录清理失败,可手动删除: %s (%v)", linkTarget, err)
	}
	if err := e.State.Delete(c.Path); err != nil {
		lg.printf("[警告] 迁移记录清理失败: %v", err)
	}

	res.OK = true
	res.Bytes = c.Size
	res.Message = fmt.Sprintf("已迁回 %s,释放迁移分区约 %s", c.Path, scan.FormatSize(c.Size))
	lg.printf("[完成] %s", res.Message)
	return res
}

// prepareTargetRoot validates (and creates) the destination root.
func (e *Engine) prepareTargetRoot(raw string, dry bool) (string, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "", errors.New("未填写迁移目标目录")
	}
	if !filepath.IsAbs(raw) {
		return "", fmt.Errorf("请填写绝对路径(不以分隔符开头的路径会随工作目录变化): %s", raw)
	}
	abs, err := filepath.Abs(raw)
	if err != nil {
		return "", fmt.Errorf("目标目录无效: %v", err)
	}
	fi, err := os.Stat(abs)
	switch {
	case err == nil:
		if !fi.IsDir() {
			return "", fmt.Errorf("目标路径已存在且不是目录: %s", abs)
		}
	case !os.IsNotExist(err):
		return "", fmt.Errorf("无法访问目标目录: %v", err)
	case dry:
		// Dry-run: only require the nearest existing parent to be a dir.
		if parent := nearestExisting(abs); !scan.IsDir(parent) {
			return "", fmt.Errorf("目标目录的上级路径不可用: %s", abs)
		}
	default:
		if err := os.MkdirAll(abs, 0o755); err != nil {
			return "", fmt.Errorf("无法创建目标目录: %v", err)
		}
	}
	if !dry {
		probe := filepath.Join(abs, fmt.Sprintf(".odc-write-test-%d", time.Now().UnixNano()))
		if err := os.WriteFile(probe, []byte("ok"), 0o600); err != nil {
			return "", fmt.Errorf("目标目录不可写: %v", err)
		}
		_ = os.Remove(probe)
	}
	return abs, nil
}

// copyWithProgress copies and emits at most one progress line per second.
func (e *Engine) copyWithProgress(ctx context.Context, src, dst string, total int64, lg logger) (copyStats, error) {
	last := time.Now()
	progress := func(done int64) {
		if time.Since(last) < time.Second {
			return
		}
		last = time.Now()
		if total > 0 {
			lg.printf("  已复制 %s / %s (%.0f%%)", scan.FormatSize(done), scan.FormatSize(total), float64(done)/float64(total)*100)
			return
		}
		lg.printf("  已复制 %s", scan.FormatSize(done))
	}
	return copyTree(ctx, src, dst, progress)
}

// verifyCopy checks that the destination holds exactly what was written.
func verifyCopy(dst string, stats copyStats) error {
	bytes, files, err := treeUsage(dst)
	if err != nil {
		return err
	}
	if bytes != stats.Bytes || files != stats.Files {
		return fmt.Errorf("目标共 %d 字节/%d 个文件,应为 %d 字节/%d 个文件",
			bytes, files, stats.Bytes, stats.Files)
	}
	return nil
}

// validateMove refuses nested source/target paths and identical paths.
func validateMove(src, target string) error {
	s, t := filepath.Clean(src), filepath.Clean(target)
	if s == "" || s == "." || t == "" || t == "." {
		return errors.New("源目录或目标目录为空")
	}
	if samePath(s, t) {
		return fmt.Errorf("源目录与目标目录相同: %s", s)
	}
	if pathWithin(t, s) {
		return fmt.Errorf("目标目录不能位于源目录内部: %s", t)
	}
	if pathWithin(s, t) {
		return fmt.Errorf("源目录不能位于目标目录内部: %s", s)
	}
	return nil
}

// pathWithin reports whether p is root or lives under root.
func pathWithin(p, root string) bool {
	p, root = filepath.Clean(p), filepath.Clean(root)
	if samePath(p, root) {
		return true
	}
	caseFold := runtime.GOOS == "windows" || runtime.GOOS == "darwin"
	if caseFold {
		p, root = strings.ToLower(p), strings.ToLower(root)
	}
	if root == string(filepath.Separator) {
		return strings.HasPrefix(p, root)
	}
	root = strings.TrimSuffix(root, string(filepath.Separator))
	return strings.HasPrefix(p, root+string(filepath.Separator))
}

// realPathOf resolves symlinks in the existing part of p and re-appends the
// missing components, so not-yet-created paths can be compared safely.
func realPathOf(p string) (string, error) {
	cleaned := filepath.Clean(p)
	existing := nearestExisting(cleaned)
	real, err := filepath.EvalSymlinks(existing)
	if err != nil {
		return "", err
	}
	rel, err := filepath.Rel(existing, cleaned)
	if err != nil {
		return real, nil
	}
	return filepath.Join(real, rel), nil
}
