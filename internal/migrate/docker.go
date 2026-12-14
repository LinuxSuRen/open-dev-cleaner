package migrate

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/LinuxSuRen/open-dev-cleaner/internal/scan"
)

// dockerDaemonConfig is where the Docker daemon reads its settings.
const dockerDaemonConfig = "/etc/docker/daemon.json"

// dockerWaitTimeout bounds "wait for the daemon to come back". Tests lower
// it to keep failure paths fast.
var dockerWaitTimeout = 90 * time.Second

// migrateDocker relocates /var/lib/docker (or the configured data-root) by
// stopping the daemon, copying the data, rewriting daemon.json and starting
// the daemon again. Only Linux sets data-root this way; Docker Desktop on
// macOS/Windows keeps its store inside a VM disk (manual strategy).
//
// Ordering matters: the old data root is deleted only after Docker has
// started from the new one, and the original config is restored on failure.
func (e *Engine) migrateDocker(ctx context.Context, c *Candidate, target string, dry bool, lg logger) Result {
	res := Result{ID: c.ID, Title: c.Title, From: c.Path, To: target}
	cfgPath := e.configPath()
	switch {
	case e.Env.GOOS != "linux":
		res.Message = "当前平台不支持自动迁移 Docker,请按提示手动操作"
		return res
	case !e.canManageDocker():
		res.Message = "需要 root 权限:请使用 sudo 启动本工具后重试"
		return res
	}
	if n, err := runningContainers(ctx, e.Env); err != nil {
		res.Message = "无法获取运行中的容器列表,为安全起见已中止: " + err.Error()
		return res
	} else if n > 0 {
		res.Message = fmt.Sprintf("存在 %d 个运行中的容器,请先停止后重试", n)
		return res
	}
	root, up := dockerRootDir(ctx, e.Env)
	if !up {
		res.Message = "Docker 守护进程未运行,请先启动 Docker"
		return res
	}
	if !samePath(root, c.Path) {
		res.Message = "Docker 数据目录已变化,请重新扫描: " + root
		return res
	}
	if isMountPoint(root) {
		res.Message = "Docker 数据目录位于独立挂载点,无需迁移"
		return res
	}
	need := logicalBytes(root, c.Size)
	if ok, free := hasSpaceFor(target, need); !ok {
		res.Message = fmt.Sprintf("目标分区剩余 %s,不足以容纳 %s", scan.FormatSize(free), scan.FormatSize(c.Size))
		return res
	}

	raw, err := os.ReadFile(cfgPath)
	if err != nil && !os.IsNotExist(err) {
		res.Message = "读取 " + cfgPath + " 失败: " + err.Error()
		return res
	}
	newCfg, prev, err := mergeDataRoot(raw, target)
	if err != nil {
		res.Message = err.Error()
		return res
	}

	if dry {
		res.OK = true
		res.Bytes = c.Size
		res.Message = fmt.Sprintf("[dry-run] 将停止 Docker、迁移 %s → %s (%s)、改写 daemon.json data-root 并重启 Docker",
			root, target, scan.FormatSize(c.Size))
		lg.printf("%s", res.Message)
		return res
	}

	lg.printf("[迁移] %s: %s → %s (%s)", c.Title, root, target, scan.FormatSize(c.Size))
	backup := ""
	if len(bytes.TrimSpace(raw)) > 0 {
		backup = cfgPath + ".odc-backup-" + time.Now().Format("20060102150405")
		if err := os.WriteFile(backup, raw, 0o600); err != nil {
			res.Message = "备份 " + cfgPath + " 失败: " + err.Error()
			lg.printf("[失败] %s", res.Message)
			return res
		}
	}
	configTouched := false
	defer func() {
		// Keep the backup only once a config change has been attempted: it
		// may be the only way back.
		if !configTouched && backup != "" {
			_ = os.Remove(backup)
		}
	}()
	// restoreConfig puts the previous daemon.json back and brings Docker up.
	// The old data root is still intact at this point.
	restoreConfig := func() {
		if backup != "" {
			if data, err := os.ReadFile(backup); err == nil {
				_ = e.writeDaemonConfig(data)
			}
		} else {
			_ = e.writeDaemonConfig(nil)
		}
		if err := dockerStart(ctx, e.Env); err != nil {
			lg.printf("[警告] 恢复配置后 Docker 未能启动,请手动执行 systemctl start docker")
		}
	}

	lg.printf("[1/6] 停止 Docker…")
	if err := dockerStop(ctx, e.Env); err != nil {
		res.Message = err.Error()
		lg.printf("[失败] %s", res.Message)
		return res
	}

	lg.printf("[2/6] 复制数据到 %s…", target)
	if err := e.copyDockerTree(ctx, root, target, lg); err != nil {
		removeAllWritable(target)
		_ = dockerStart(ctx, e.Env)
		res.Message = "复制失败: " + err.Error()
		lg.printf("[失败] %s", res.Message)
		return res
	}
	if err := compareTrees(root, target); err != nil {
		removeAllWritable(target)
		_ = dockerStart(ctx, e.Env)
		res.Message = "复制校验失败: " + err.Error()
		lg.printf("[失败] %s", res.Message)
		return res
	}

	lg.printf("[3/6] 写入 %s (data-root: %s)…", cfgPath, target)
	if err := os.MkdirAll(filepath.Dir(cfgPath), 0o755); err != nil {
		removeAllWritable(target)
		_ = dockerStart(ctx, e.Env)
		res.Message = "创建 Docker 配置目录失败: " + err.Error()
		lg.printf("[失败] %s", res.Message)
		return res
	}
	if err := e.writeDaemonConfig(newCfg); err != nil {
		removeAllWritable(target)
		_ = dockerStart(ctx, e.Env)
		res.Message = "写入 " + cfgPath + " 失败: " + err.Error()
		lg.printf("[失败] %s", res.Message)
		return res
	}
	configTouched = true

	lg.printf("[4/6] 启动 Docker…")
	if err := dockerStart(ctx, e.Env); err != nil {
		restoreConfig()
		res.Message = "Docker 启动失败,已恢复原配置;旧数据未删除,目标副本保留在 " + target
		lg.printf("[失败] %s", res.Message)
		return res
	}
	lg.printf("[5/6] 确认 Docker 使用新数据目录…")
	if !waitForDockerRoot(ctx, e.Env, target, dockerWaitTimeout) {
		restoreConfig()
		res.Message = "Docker 未使用新数据目录,已恢复原配置;旧数据未删除,目标副本保留在 " + target
		lg.printf("[失败] %s", res.Message)
		return res
	}

	// Docker runs from the new root: record the migration first so a crash
	// during cleanup still leaves a revertable state, then remove the old
	// data root.
	rec := Record{
		ID: c.ID, Tool: c.Tool, Source: root, Target: target,
		Strategy: StrategyDockerDataRoot, MigratedAt: time.Now(),
		PrevDataRoot: prev, ConfigBackup: backup,
	}
	if err := e.State.Put(rec); err != nil {
		lg.printf("[警告] 迁移记录写入失败,迁回需要手动处理: %v", err)
	} else {
		res.Recorded = true
	}

	lg.printf("[6/6] 删除旧数据目录 %s…", root)
	if err := removeAllWritable(root); err != nil {
		lg.printf("[警告] 旧数据目录删除失败,已保留: %s (%v)", root, err)
	}

	res.OK = true
	res.Bytes = c.Size
	res.Message = fmt.Sprintf("Docker 数据目录已迁移到 %s 并重启,Docker 已使用新位置(%s)", target, scan.FormatSize(c.Size))
	lg.printf("[完成] %s", res.Message)
	return res
}

// revertDocker moves a recorded Docker data-root back to its original path.
// The target data is deleted only after Docker has started from the old
// location again.
func (e *Engine) revertDocker(ctx context.Context, c *Candidate, dry bool, lg logger) Result {
	res := Result{ID: c.ID, Title: c.Title}
	cfgPath := e.configPath()
	if c.Strategy == StrategyManual {
		res.Message = "该平台需要手动迁移,请使用 Docker Desktop 设置调整存储位置"
		return res
	}
	switch {
	case e.Env.GOOS != "linux":
		res.Message = "当前平台不支持自动迁回 Docker 数据目录"
		return res
	case !e.canManageDocker():
		res.Message = "需要 root 权限:请使用 sudo 启动本工具后重试"
		return res
	case !c.Recorded:
		res.Message = "未找到本工具的迁移记录,出于安全考虑不自动迁回"
		return res
	}
	rec, ok := e.State.FindByID(c.ID)
	if !ok {
		res.Message = "未找到本工具的迁移记录,出于安全考虑不自动迁回"
		return res
	}
	root, up := dockerRootDir(ctx, e.Env)
	if !up {
		res.Message = "Docker 守护进程未运行,请先启动 Docker"
		return res
	}
	if !samePath(root, rec.Target) {
		res.Message = "当前 Docker 数据目录与迁移记录不一致,请手动处理"
		return res
	}
	if n, err := runningContainers(ctx, e.Env); err != nil {
		res.Message = "无法获取运行中的容器列表,为安全起见已中止: " + err.Error()
		return res
	} else if n > 0 {
		res.Message = fmt.Sprintf("存在 %d 个运行中的容器,请先停止后重试", n)
		return res
	}
	if err := validateMove(rec.Target, rec.Source); err != nil {
		res.Message = err.Error()
		return res
	}
	res.From, res.To = rec.Target, rec.Source
	if fi, err := os.Lstat(rec.Source); err == nil {
		if !fi.IsDir() || !emptyDir(rec.Source) {
			res.Message = "原数据目录已存在且非空: " + rec.Source
			return res
		}
	}
	need := logicalBytes(rec.Target, c.Size)
	if ok, free := hasSpaceFor(rec.Source, need); !ok {
		res.Message = fmt.Sprintf("原分区剩余 %s,不足以容纳 %s", scan.FormatSize(free), scan.FormatSize(c.Size))
		return res
	}
	raw, err := os.ReadFile(cfgPath)
	if err != nil && !os.IsNotExist(err) {
		res.Message = "读取 " + cfgPath + " 失败: " + err.Error()
		return res
	}
	newCfg, err := removeDataRoot(raw, rec.Target)
	if err != nil {
		res.Message = err.Error()
		return res
	}

	if dry {
		res.OK = true
		res.Bytes = c.Size
		res.Message = fmt.Sprintf("[dry-run] 将把 Docker 数据目录 %s 迁回 %s (%s) 并重启",
			rec.Target, rec.Source, scan.FormatSize(c.Size))
		lg.printf("%s", res.Message)
		return res
	}

	lg.printf("[迁回] %s: %s → %s", c.Title, rec.Target, rec.Source)
	lg.printf("[1/5] 停止 Docker…")
	if err := dockerStop(ctx, e.Env); err != nil {
		res.Message = err.Error()
		lg.printf("[失败] %s", res.Message)
		return res
	}

	lg.printf("[2/5] 复制数据到 %s…", rec.Source)
	if err := e.copyDockerTree(ctx, rec.Target, rec.Source, lg); err != nil {
		removeAllWritable(rec.Source)
		_ = dockerStart(ctx, e.Env)
		res.Message = "复制失败: " + err.Error()
		lg.printf("[失败] %s", res.Message)
		return res
	}
	if err := compareTrees(rec.Target, rec.Source); err != nil {
		removeAllWritable(rec.Source)
		_ = dockerStart(ctx, e.Env)
		res.Message = "复制校验失败: " + err.Error()
		lg.printf("[失败] %s", res.Message)
		return res
	}

	lg.printf("[3/5] 恢复 %s…", cfgPath)
	if err := e.writeDaemonConfig(newCfg); err != nil {
		removeAllWritable(rec.Source)
		_ = dockerStart(ctx, e.Env)
		res.Message = "恢复 Docker 配置失败: " + err.Error()
		lg.printf("[失败] %s", res.Message)
		return res
	}
	lg.printf("[4/5] 启动 Docker…")
	if err := dockerStart(ctx, e.Env); err != nil {
		// Put the previous config back: the daemon then keeps using the
		// untouched target data root.
		_ = e.writeDaemonConfig(raw)
		_ = dockerStart(ctx, e.Env)
		removeAllWritable(rec.Source)
		res.Message = "Docker 启动失败,已恢复原配置;迁移目标数据未删除: " + rec.Target
		lg.printf("[失败] %s", res.Message)
		return res
	}
	lg.printf("[5/5] 确认 Docker 使用原数据目录…")
	if !waitForDockerRoot(ctx, e.Env, rec.Source, dockerWaitTimeout) {
		_ = e.writeDaemonConfig(raw)
		_ = dockerStart(ctx, e.Env)
		removeAllWritable(rec.Source)
		res.Message = "Docker 未使用原数据目录,已恢复原配置;迁移目标数据未删除: " + rec.Target
		lg.printf("[失败] %s", res.Message)
		return res
	}

	if err := removeAllWritable(rec.Target); err != nil {
		lg.printf("[警告] 迁移目标目录清理失败,可手动删除: %s (%v)", rec.Target, err)
	}
	if err := e.State.Delete(rec.Source); err != nil {
		lg.printf("[警告] 迁移记录清理失败: %v", err)
	}
	if rec.ConfigBackup != "" {
		_ = os.Remove(rec.ConfigBackup)
	}

	res.OK = true
	res.Bytes = c.Size
	res.Message = fmt.Sprintf("Docker 数据目录已迁回 %s(%s)", rec.Source, scan.FormatSize(c.Size))
	lg.printf("[完成] %s", res.Message)
	return res
}

// copyDockerTree copies a Docker data root with GNU cp -a, which preserves
// hard links, ownership, xattrs (overlay2 whiteouts use them) and device
// nodes. The generic copyTree is deliberately not used here: dropping a
// socket or an xattr would silently corrupt image layers.
func (e *Engine) copyDockerTree(ctx context.Context, src, dst string, lg logger) error {
	if _, err := exec.LookPath("cp"); err != nil {
		return errors.New("未找到 cp 命令,无法安全复制 Docker 数据目录")
	}
	version, err := exec.CommandContext(ctx, "cp", "--version").Output()
	if err != nil || !strings.Contains(strings.ToLower(string(version)), "coreutils") {
		return errors.New("Docker 数据迁移需要 GNU coreutils 的 cp -a")
	}
	if err := os.MkdirAll(dst, 0o755); err != nil {
		return err
	}
	lg.printf("  使用 cp -a 复制(保留权限、属主、硬链接、扩展属性与设备节点)…")
	cmd := exec.CommandContext(ctx, "cp", "-a", src+string(os.PathSeparator)+".", dst)
	out, err := cmd.CombinedOutput()
	for _, line := range nonEmptyLines(string(out)) {
		lg.printf("  %s", line)
	}
	if err != nil {
		return fmt.Errorf("cp -a 失败: %v", err)
	}
	return nil
}

// logicalBytes returns the logical size of a tree, falling back to the
// measured footprint when it cannot be walked.
func logicalBytes(path string, fallback int64) int64 {
	if bytes, _, err := treeUsage(path); err == nil && bytes > 0 {
		return bytes
	}
	return fallback
}

// dockerRootDir reads the active Docker data root.
func dockerRootDir(ctx context.Context, env *scan.Env) (string, bool) {
	out, err := scan.RunCmd(ctx, env, 8*time.Second, "docker", "info", "--format", "{{.DockerRootDir}}")
	if err != nil {
		return "", false
	}
	root := firstLine(out)
	return root, root != ""
}

func daemonDown(ctx context.Context, env *scan.Env) bool {
	_, up := dockerRootDir(ctx, env)
	return !up
}

func dockerStop(ctx context.Context, env *scan.Env) error {
	if daemonDown(ctx, env) {
		return nil
	}
	for _, args := range [][]string{
		{"stop", "docker.socket", "docker.service"},
		{"stop", "docker"},
	} {
		if _, err := scan.RunCmd(ctx, env, 120*time.Second, "systemctl", args...); err == nil {
			break
		}
	}
	if !daemonDown(ctx, env) {
		_, _ = scan.RunCmd(ctx, env, 60*time.Second, "service", "docker", "stop")
	}
	for i := 0; i < 30; i++ {
		if daemonDown(ctx, env) {
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(time.Second):
		}
	}
	return errors.New("停止 Docker 守护进程失败,请手动执行 systemctl stop docker 后重试")
}

func dockerStart(ctx context.Context, env *scan.Env) error {
	if _, up := dockerRootDir(ctx, env); up {
		return nil
	}
	if _, err := scan.RunCmd(ctx, env, 120*time.Second, "systemctl", "start", "docker"); err != nil {
		_, _ = scan.RunCmd(ctx, env, 60*time.Second, "service", "docker", "start")
	}
	if waitForDockerRoot(ctx, env, "", dockerWaitTimeout) {
		return nil
	}
	return errors.New("Docker 守护进程未能启动")
}

// waitForDockerRoot waits until Docker answers and (when want is non-empty)
// reports the expected data root.
func waitForDockerRoot(ctx context.Context, env *scan.Env, want string, timeout time.Duration) bool {
	deadline := time.Now().Add(timeout)
	for {
		if root, up := dockerRootDir(ctx, env); up {
			if want == "" || samePath(root, want) {
				return true
			}
		}
		if time.Now().After(deadline) {
			return false
		}
		select {
		case <-ctx.Done():
			return false
		case <-time.After(time.Second):
		}
	}
}

// mergeDataRoot returns a new daemon.json with data-root set, plus the
// previous value (empty when it was not configured).
func mergeDataRoot(raw []byte, root string) ([]byte, string, error) {
	cfg := map[string]any{}
	prev := ""
	if len(bytes.TrimSpace(raw)) > 0 {
		if err := json.Unmarshal(raw, &cfg); err != nil {
			return nil, "", fmt.Errorf("解析 %s 失败,请先修正该文件: %w", dockerDaemonConfig, err)
		}
		if v, exists := cfg["data-root"]; exists {
			s, ok := v.(string)
			if !ok {
				return nil, "", fmt.Errorf("%s 中的 data-root 不是字符串", dockerDaemonConfig)
			}
			prev = s
		}
	}
	cfg["data-root"] = root
	out, err := json.MarshalIndent(cfg, "", "  ")
	if err != nil {
		return nil, "", err
	}
	return append(out, '\n'), prev, nil
}

// removeDataRoot removes data-root when it still points at expected. A nil
// result means the file should be deleted (nothing left to configure).
func removeDataRoot(raw []byte, expected string) ([]byte, error) {
	if len(bytes.TrimSpace(raw)) == 0 {
		return nil, nil
	}
	cfg := map[string]any{}
	if err := json.Unmarshal(raw, &cfg); err != nil {
		return nil, fmt.Errorf("解析 %s 失败,请先修正该文件: %w", dockerDaemonConfig, err)
	}
	v, exists := cfg["data-root"]
	if !exists {
		return raw, nil
	}
	s, ok := v.(string)
	if !ok || !samePath(s, expected) {
		return nil, fmt.Errorf("%s 的 data-root 已变更,请手动迁回", dockerDaemonConfig)
	}
	delete(cfg, "data-root")
	if len(cfg) == 0 {
		return nil, nil
	}
	out, err := json.MarshalIndent(cfg, "", "  ")
	if err != nil {
		return nil, err
	}
	return append(out, '\n'), nil
}

// writeDaemonConfig atomically replaces the config, or removes it for a nil
// payload. A crash mid-write must never leave invalid JSON behind: Docker
// would refuse to start.
func (e *Engine) writeDaemonConfig(data []byte) error {
	cfgPath := e.configPath()
	if data == nil {
		if err := os.Remove(cfgPath); err != nil && !os.IsNotExist(err) {
			return err
		}
		return nil
	}
	dir := filepath.Dir(cfgPath)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, ".daemon-*.json")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	defer os.Remove(tmpName) // no-op after a successful rename
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Chmod(tmpName, 0o644); err != nil {
		return err
	}
	if err := os.Rename(tmpName, cfgPath); err != nil {
		return err
	}
	syncDir(dir)
	return nil
}

// syncDir flushes a directory entry (best effort; unsupported on Windows).
func syncDir(dir string) {
	d, err := os.Open(dir)
	if err != nil {
		return
	}
	defer d.Close()
	_ = d.Sync()
}
