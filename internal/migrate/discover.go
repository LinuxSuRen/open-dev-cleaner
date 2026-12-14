package migrate

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/LinuxSuRen/open-dev-cleaner/internal/scan"
)

// discoverer finds migratable caches of one tool. Implementations only
// describe candidates; the engine decides how to move them.
type discoverer interface {
	Key() string
	Title() string
	Discover(ctx context.Context, env *scan.Env, state *State, emit func(*Candidate))
}

// Planner discovers migratable caches. Like the scan engine it is cheap to
// construct and must not modify anything.
type Planner struct {
	Env   *scan.Env
	State *State
}

// NewPlanner builds a planner reading the persisted migration ledger.
func NewPlanner(env *scan.Env) *Planner {
	return &Planner{Env: env, State: LoadState()}
}

func defaultDiscoverers() []discoverer {
	return []discoverer{&goDiscoverer{}, &npmDiscoverer{}, &dockerDiscoverer{}}
}

// Plan walks every discoverer and emits candidates as they are measured.
// The returned slice preserves emission order.
func (p *Planner) Plan(ctx context.Context, progress func(string), emit func(*Candidate)) []*Candidate {
	var out []*Candidate
	collect := func(c *Candidate) {
		if c == nil {
			return
		}
		out = append(out, c)
		if emit != nil {
			emit(c)
		}
	}
	for _, d := range defaultDiscoverers() {
		if ctx.Err() != nil {
			break
		}
		if progress != nil {
			progress("正在统计 " + d.Title() + " 缓存…")
		}
		d.Discover(ctx, p.Env, p.State, collect)
	}
	return out
}

// inspect fills size/status for a plain directory candidate and detects
// paths that are already links to another volume.
func inspect(ctx context.Context, c *Candidate, state *State) {
	if target, ok := readDirLink(c.Path); ok {
		if fi, err := os.Stat(target); err == nil && fi.IsDir() {
			c.Status = StatusMigrated
			c.MigratedTo = target
			c.Recorded = state.Has(c.Path, target)
			c.Size, c.Count = scan.DirSize(ctx, target)
			if !c.Recorded {
				c.Note = "该目录是外部创建的链接,本工具没有迁移记录;如需迁回请手动处理"
			}
			return
		}
		c.Status = StatusBlocked
		c.Note = "迁移链接已失效,指向的目标不存在: " + target
		if note := leftoverNote(c.Path); note != "" {
			c.Note += ";" + note
		}
		return
	}

	fi, err := os.Stat(c.Path)
	if err != nil || !fi.IsDir() {
		c.Status = StatusBlocked
		c.Note = "目录不存在或不可访问"
		if note := leftoverNote(c.Path); note != "" {
			c.Note = "目录不存在;" + note
		}
		return
	}
	c.Size, c.Count = scan.DirSize(ctx, c.Path)
	c.Status = StatusReady
}

// --- Go ---

type goDiscoverer struct{}

func (g *goDiscoverer) Key() string   { return "go" }
func (g *goDiscoverer) Title() string { return "Go" }

func (g *goDiscoverer) Discover(ctx context.Context, env *scan.Env, state *State, emit func(*Candidate)) {
	cache := filepath.Join(env.CacheDir, "go-build")
	if out, err := scan.RunCmd(ctx, env, 5*time.Second, "go", "env", "GOCACHE"); err == nil {
		if v := firstLine(out); v != "" && filepath.IsAbs(v) {
			cache = v
		}
	}
	if scan.Exists(cache) {
		c := &Candidate{
			ID: "go:build-cache", Tool: "go", ToolTitle: "Go",
			Category: "构建缓存", Title: "Go 构建缓存 (GOCACHE)",
			Path: cache, Subdir: "go-build", Strategy: StrategyLink,
			Description: "go build 的中间编译产物。迁移后通过链接继续使用,无需重新编译即可读写",
		}
		inspect(ctx, c, state)
		emit(c)
	}

	mod := filepath.Join(env.Home, "go", "pkg", "mod")
	if out, err := scan.RunCmd(ctx, env, 5*time.Second, "go", "env", "GOMODCACHE"); err == nil {
		if v := firstLine(out); v != "" && filepath.IsAbs(v) {
			mod = v
		}
	}
	if scan.Exists(mod) {
		c := &Candidate{
			ID: "go:mod-cache", Tool: "go", ToolTitle: "Go",
			Category: "包缓存", Title: "Go 模块缓存 (GOMODCACHE)",
			Path: mod, Subdir: "go-mod", Strategy: StrategyLink,
			Description: "已下载的依赖源码。迁移后无需重新下载,直接在新分区继续使用",
		}
		inspect(ctx, c, state)
		emit(c)
	}
}

// --- Node.js / npm ---

type npmDiscoverer struct{}

func (n *npmDiscoverer) Key() string   { return "node" }
func (n *npmDiscoverer) Title() string { return "npm" }

func (n *npmDiscoverer) Discover(ctx context.Context, env *scan.Env, state *State, emit func(*Candidate)) {
	// npm keeps _cacache inside its cache dir: ~/.npm (unix) or
	// %LocalAppData%\npm-cache (windows).
	cacheDir := filepath.Join(env.Home, ".npm")
	if env.GOOS == "windows" {
		cacheDir = filepath.Join(env.CacheDir, "npm-cache")
	}
	if out, err := scan.RunCmd(ctx, env, 5*time.Second, "npm", "config", "get", "cache"); err == nil {
		if v := firstLine(out); v != "" && filepath.IsAbs(v) {
			cacheDir = v
		}
	}
	cacache := filepath.Join(cacheDir, "_cacache")
	if !scan.Exists(cacache) {
		return
	}
	c := &Candidate{
		ID: "node:npm-cache", Tool: "node", ToolTitle: "Node.js",
		Category: "包缓存", Title: "npm 缓存 (_cacache)",
		Path: cacache, Subdir: "npm-cache", Strategy: StrategyLink,
		Description: "npm 下载的包内容缓存。迁移后 npm 通过链接继续读写,安装依赖无需重新下载",
	}
	inspect(ctx, c, state)
	emit(c)
}

// --- Docker ---

type dockerDiscoverer struct{}

func (d *dockerDiscoverer) Key() string   { return "docker" }
func (d *dockerDiscoverer) Title() string { return "Docker" }

const defaultDockerRoot = "/var/lib/docker"

func (d *dockerDiscoverer) Discover(ctx context.Context, env *scan.Env, state *State, emit func(*Candidate)) {
	c := &Candidate{
		ID: "docker:data-root", Tool: "docker", ToolTitle: "Docker",
		Category: "镜像与容器", Title: "Docker 数据目录 (镜像/容器/数据卷)",
		Subdir: "docker", Strategy: StrategyDockerDataRoot,
		Description: "镜像、容器可写层与数据卷都存放在这里。迁移会停止 Docker、复制数据、改写 /etc/docker/daemon.json 的 data-root 后重启",
	}

	if env.GOOS != "linux" {
		c.Strategy = StrategyManual
		c.Status = StatusBlocked
		c.Path, c.Size = dockerDesktopStore(env)
		if c.Path == "" {
			// No Docker Desktop store and no usable CLI: stay quiet
			// instead of showing a blocked row on every machine.
			if _, err := exec.LookPath("docker"); err != nil {
				return
			}
		}
		c.Note = "Docker Desktop 的镜像存储位于虚拟机磁盘内,无法由本工具安全迁移。请使用 Docker Desktop → Settings → Resources → Advanced → Disk image location,选择空间更大的分区"
		emit(c)
		return
	}

	if env.NoExternal {
		if !scan.IsDir(defaultDockerRoot) {
			return
		}
		c.Path = defaultDockerRoot
		c.Status = StatusBlocked
		c.Note = "已禁用外部命令,无法检测 Docker 状态;请去掉 --no-external 后重试"
		c.Size, c.Count = scan.DirSize(ctx, c.Path)
		emit(c)
		return
	}

	root := defaultDockerRoot
	out, err := scan.RunCmd(ctx, env, 8*time.Second, "docker", "info", "--format", "{{.DockerRootDir}}")
	daemonUp := err == nil && firstLine(out) != ""
	if daemonUp {
		root = firstLine(out)
	}

	if !daemonUp {
		if !scan.IsDir(root) {
			return // Docker is not installed / never used
		}
		c.Path = root
		c.Status = StatusBlocked
		c.Note = "Docker 守护进程未运行;请先启动 Docker 后再迁移(迁移过程本身会停止并重启它)"
		c.Size, c.Count = scan.DirSize(ctx, root)
		emit(c)
		return
	}

	c.Path = root
	if !samePath(root, defaultDockerRoot) {
		// Already relocated: report it so the tab shows the current state
		// and offers a revert when this tool performed the move.
		c.Status = StatusMigrated
		c.MigratedTo = root
		rec, recorded := state.FindByID(c.ID)
		c.Recorded = recorded && samePath(rec.Target, root)
		c.Size, c.Count = scan.DirSize(ctx, root)
		if !c.Recorded {
			c.Note = "当前 data-root 由 daemon.json 配置,不是本工具迁移的;如需迁回请手动修改配置"
		}
		emit(c)
		return
	}

	if !scan.IsDir(root) {
		c.Status = StatusBlocked
		c.Note = "本机不存在 " + root + ";Docker 可能通过 DOCKER_HOST 连接了远程守护进程,远程数据目录无法迁移"
		emit(c)
		return
	}

	c.Size, c.Count = scan.DirSize(ctx, root)
	switch {
	case !isRoot():
		c.Status = StatusBlocked
		c.RequiresRoot = true
		c.Note = "迁移 Docker 数据目录需要 root 权限。请用 sudo 启动本工具,或按文档手动修改 data-root"
	case isMountPoint(root):
		c.Status = StatusBlocked
		c.Note = "Docker 数据目录位于独立挂载点,已经独占一个分区,无需迁移"
	default:
		running, err := runningContainers(ctx, env)
		switch {
		case err != nil:
			c.Status = StatusBlocked
			c.Note = "无法获取运行中的容器列表,为安全起见不执行迁移: " + err.Error()
		case running > 0:
			c.Status = StatusBlocked
			c.Note = "存在运行中的容器。请先停止容器,迁移过程会重启 Docker 守护进程"
		default:
			c.Status = StatusReady
		}
	}
	emit(c)
}

// dockerDesktopStore guesses where Docker Desktop keeps its VM disk on
// macOS/Windows so the UI can at least show its size.
func dockerDesktopStore(env *scan.Env) (string, int64) {
	var candidates []string
	switch env.GOOS {
	case "darwin":
		candidates = []string{
			filepath.Join(env.Home, "Library", "Containers", "com.docker.docker", "Data", "vms", "0", "data", "Docker.raw"),
		}
	case "windows":
		candidates = []string{
			filepath.Join(env.CacheDir, "Docker", "wsl", "disk", "docker_data.vhdx"),
			filepath.Join(env.CacheDir, "Docker", "wsl", "data", "ext4.vhdx"),
		}
	}
	for _, p := range candidates {
		if size, ok := scan.AllocatedSize(p); ok {
			return p, size
		}
	}
	return "", 0
}

// leftoverNote points at temporary directories a previous crash or failed
// rollback may have left behind next to the cache path.
func leftoverNote(path string) string {
	for _, pattern := range []string{path + ".odc-old-*", path + ".odc-restore-*"} {
		if matches, _ := filepath.Glob(pattern); len(matches) > 0 {
			return "检测到上次操作遗留的目录: " + matches[0] + ",确认数据无误后可手动删除"
		}
	}
	return ""
}

func runningContainers(ctx context.Context, env *scan.Env) (int, error) {
	out, err := scan.RunCmd(ctx, env, 10*time.Second, "docker", "ps", "-q")
	if err != nil {
		return 0, err
	}
	return len(nonEmptyLines(out)), nil
}

func firstLine(s string) string {
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		s = s[:i]
	}
	return strings.TrimSpace(s)
}

func nonEmptyLines(s string) []string {
	var out []string
	for _, l := range strings.Split(s, "\n") {
		if strings.TrimSpace(l) != "" {
			out = append(out, l)
		}
	}
	return out
}
