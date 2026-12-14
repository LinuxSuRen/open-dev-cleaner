// Package cli implements the command line interface: scan, clean, web.
package cli

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"syscall"
	"time"

	"github.com/LinuxSuRen/open-dev-cleaner/internal/migrate"
	"github.com/LinuxSuRen/open-dev-cleaner/internal/scan"
	"github.com/LinuxSuRen/open-dev-cleaner/internal/server"
)

// Version info overridden by -ldflags in main.
var (
	Version   = "dev"
	Commit    = "none"
	BuildDate = "unknown"
)

const usage = `Open Dev Cleaner — 开发者磁盘清理工具 (https://github.com/LinuxSuRen/open-dev-cleaner)

用法:
  open-dev-cleaner web [--addr 127.0.0.1:8420] [--no-open]   启动 Web 界面(默认)
  open-dev-cleaner scan [--format table|json] [--risk safe|caution|high|dangerous|all]
  open-dev-cleaner clean --ids id1,id2 [--dry-run] [--yes]
  open-dev-cleaner migrate --list                           列出可迁移的缓存
  open-dev-cleaner migrate --to /data/dev-cache [--ids a,b|--all] [--dry-run] [--yes]
  open-dev-cleaner migrate --revert [--ids a,b] [--dry-run]  迁回本工具迁移过的缓存
  open-dev-cleaner version

环境变量:
  ODC_HOME       覆盖用户主目录(调试用)
  ODC_CACHE      覆盖用户缓存目录
  ODC_APPDATA    覆盖应用数据目录
  ODC_WORKSPACE  追加工作区根目录(多个用 : 分隔)
  ODC_STATE      覆盖迁移记录文件路径(默认在用户配置目录)
`

// Run parses args and dispatches. webFS is the embedded frontend.
func Run(args []string, webFS fs.FS) error {
	cmd := "web"
	if len(args) > 0 {
		cmd = args[0]
		args = args[1:]
	}

	switch cmd {
	case "web", "serve":
		return runWeb(args, webFS)
	case "scan":
		return runScan(args)
	case "clean":
		return runClean(args)
	case "migrate":
		return runMigrate(args)
	case "version", "-v", "--version":
		fmt.Printf("open-dev-cleaner %s (%s, %s, %s/%s)\n", Version, Commit, BuildDate, runtime.GOOS, runtime.GOARCH)
		return nil
	case "help", "-h", "--help":
		fmt.Print(usage)
		return nil
	default:
		return fmt.Errorf("未知命令 %q\n\n%s", cmd, usage)
	}
}

func runWeb(args []string, webFS fs.FS) error {
	flags := flag.NewFlagSet("web", flag.ContinueOnError)
	addr := flags.String("addr", "127.0.0.1:8420", "HTTP 监听地址")
	noOpen := flags.Bool("no-open", false, "不自动打开浏览器")
	noExternal := flags.Bool("no-external", false, "不调用外部命令(docker/brew/ollama)")
	if err := flags.Parse(args); err != nil {
		return err
	}

	env := scan.DetectEnv()
	env.NoExternal = *noExternal

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	sub, err := fsSub(webFS)
	if err != nil {
		return err
	}
	srv := server.New(env, sub)
	srv.SetListenAddr(*addr)
	server.Version, server.Commit, server.BuildDate = Version, Commit, BuildDate

	if !*noOpen {
		go openBrowser("http://" + firstNonEmpty(hostOf(*addr), "127.0.0.1") + portPath(*addr))
	}
	return srv.ListenAndServe(ctx, *addr)
}

// fsSub normalizes an embedded FS to its content root, supporting both
// "web/index.html" (embed.FS) and "index.html" (fs.Sub / tests).
func fsSub(webFS fs.FS) (fs.FS, error) {
	if _, err := webFS.Open("index.html"); err == nil {
		return webFS, nil
	}
	if sub, err := fs.Sub(webFS, "web"); err == nil {
		if _, err := sub.Open("index.html"); err == nil {
			return sub, nil
		}
	}
	return nil, fmt.Errorf("前端资源缺失")
}

func hostOf(addr string) string {
	if i := strings.LastIndexByte(addr, ':'); i > 0 {
		return addr[:i]
	}
	return ""
}

func portPath(addr string) string {
	if i := strings.LastIndexByte(addr, ':'); i >= 0 {
		return addr[i:]
	}
	return ":8420"
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if v != "" {
			return v
		}
	}
	return ""
}

func openBrowser(url string) {
	time.Sleep(300 * time.Millisecond) // let the listener start
	var cmd *exec.Cmd
	switch runtime.GOOS {
	case "darwin":
		cmd = exec.Command("open", url)
	case "windows":
		cmd = exec.Command("cmd", "/c", "start", url)
	default:
		cmd = exec.Command("xdg-open", url)
	}
	_ = cmd.Start()
}

func runScan(args []string) error {
	f := flag.NewFlagSet("scan", flag.ContinueOnError)
	format := f.String("format", "table", "输出格式: table | json")
	risk := f.String("risk", "all", "按风险过滤: safe|caution|high|dangerous|all")
	noExternal := f.Bool("no-external", false, "不调用外部命令")
	if err := f.Parse(args); err != nil {
		return err
	}

	env := scan.DetectEnv()
	env.NoExternal = *noExternal
	engine := scan.NewEngine(env)

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	// Disk overview first so users see the "before" state (stderr when
	// emitting machine readable JSON on stdout).
	if vols := scan.ListVolumes(); len(vols) > 0 {
		out := io.Writer(os.Stdout)
		if *format == "json" {
			out = os.Stderr
		}
		fmt.Fprintln(out, scan.DisksSummary(vols))
	}

	targets := engine.Run(ctx, func(ev scan.Event) {
		if ev.Type == "target" && ev.Target != nil && *format == "table" && matchRisk(*risk, ev.Target.Risk) {
			printTarget(os.Stdout, ev.Target)
		}
	})

	var filtered []*scan.Target
	for _, t := range targets {
		if matchRisk(*risk, t.Risk) {
			filtered = append(filtered, t)
		}
	}

	if *format == "json" {
		out := struct {
			Targets []*scan.Target `json:"targets"`
			Summary *scan.Summary  `json:"summary"`
		}{Targets: filtered, Summary: scan.Summarize(filtered)}
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		_ = enc.Encode(out)
		return nil
	}

	fmt.Printf("\n共 %d 项,合计约 %s\n", len(filtered), scan.FormatSize(scan.Summarize(filtered).TotalSize))
	return nil
}

func matchRisk(filter string, r scan.RiskLevel) bool {
	return filter == "all" || filter == string(r)
}

func printTarget(w io.Writer, t *scan.Target) {
	fmt.Fprintf(w, "%-10s %-4s %10s  %s\n%s\n",
		t.Tool, t.Risk.RiskLabel(), scan.FormatSize(t.SumSize()), t.Title, "    "+t.Path)
}
func runClean(args []string) error {
	f := flag.NewFlagSet("clean", flag.ContinueOnError)
	ids := f.String("ids", "", "要清理的目标 ID,逗号分隔(来自 scan 输出)")
	dry := f.Bool("dry-run", false, "只预览不执行")
	yes := f.Bool("yes", false, "跳过交互确认")
	risk := f.String("risk", "safe", "搭配 --all 使用: 清理指定风险等级")
	all := f.Bool("all", false, "清理扫描结果中匹配 --risk 的全部目标")
	noExternal := f.Bool("no-external", false, "不调用外部命令")
	if err := f.Parse(args); err != nil {
		return err
	}

	env := scan.DetectEnv()
	env.NoExternal = *noExternal
	engine := scan.NewEngine(env)

	fmt.Println("正在扫描……")
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	var targets []*scan.Target
	targets = engine.Run(ctx, func(ev scan.Event) {
		if ev.Type == "target" && ev.Target != nil {
			targets = append(targets, ev.Target)
		}
	})

	var selected []*scan.Target
	if *all {
		for _, t := range targets {
			if matchRisk(*risk, t.Risk) {
				selected = append(selected, t)
			}
		}
	} else if *ids != "" {
		for _, id := range strings.Split(*ids, ",") {
			id = strings.TrimSpace(id)
			if t := scan.FindTarget(targets, id); t != nil {
				selected = append(selected, t)
			} else {
				fmt.Printf("未找到目标: %s\n", id)
			}
		}
	}
	if len(selected) == 0 {
		return fmt.Errorf("没有匹配的清理目标")
	}

	var total int64
	for _, t := range selected {
		total += t.SumSize()
	}
	fmt.Printf("将清理 %d 项,预计释放 %s:\n", len(selected), scan.FormatSize(total))
	for _, t := range selected {
		fmt.Printf("  [%s] %-4s %10s  %s (%s)\n", t.ID, t.Risk.RiskLabel(), scan.FormatSize(t.SumSize()), t.Title, t.Path)
	}

	if !*yes && !*dry {
		fmt.Print("确认执行? 输入 yes 继续: ")
		var answer string
		_, _ = fmt.Scanln(&answer)
		if strings.TrimSpace(strings.ToLower(answer)) != "yes" {
			return fmt.Errorf("已取消")
		}
	}

	cleaner := scan.NewCleaner(env, os.Stdout)
	var freed int64
	for _, t := range selected {
		res := cleaner.Clean(ctx, t, *dry)
		if res.OK {
			freed += res.Freed
		}
	}
	fmt.Printf("完成,预计释放 %s\n", scan.FormatSize(freed))
	return nil
}

// sortTargets is a small helper kept for CLI sorting needs.
func sortTargets(ts []*scan.Target) {
	sort.SliceStable(ts, func(i, j int) bool { return ts[i].SumSize() > ts[j].SumSize() })
}

func runMigrate(args []string) error {
	f := flag.NewFlagSet("migrate", flag.ContinueOnError)
	list := f.Bool("list", false, "只列出可迁移缓存,不做任何修改")
	to := f.String("to", "", "迁移目标根目录,例如 /data/dev-cache")
	ids := f.String("ids", "", "要迁移(或迁回)的目标 ID,逗号分隔")
	all := f.Bool("all", false, "迁移全部可迁移项")
	revert := f.Bool("revert", false, "迁回由本工具迁移过的缓存")
	dry := f.Bool("dry-run", false, "只预览,不移动数据")
	yes := f.Bool("yes", false, "跳过交互确认")
	format := f.String("format", "table", "输出格式: table | json")
	noExternal := f.Bool("no-external", false, "不调用外部命令")
	if err := f.Parse(args); err != nil {
		return err
	}
	jsonOut := *format == "json"

	env := scan.DetectEnv()
	env.NoExternal = *noExternal
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	planner := migrate.NewPlanner(env)
	cands := planner.Plan(ctx, func(msg string) {
		if !jsonOut {
			fmt.Fprintln(os.Stderr, msg)
		}
	}, nil)

	if *revert {
		selected := pickCandidates(cands, *ids, true, migrate.StatusMigrated)
		if len(selected) == 0 {
			return fmt.Errorf("没有可迁回的缓存(需要本工具的迁移记录)")
		}
		if err := confirmMigration("迁回", selected, *dry, *yes, jsonOut); err != nil {
			return err
		}
		engine := migrate.NewEngine(env)
		return reportMigration(engine.Revert(ctx, selected, *dry, os.Stdout))
	}

	wantList := *list || (*to == "" && !*all && *ids == "")
	if wantList {
		if jsonOut {
			return encodeMigrationPlan(cands)
		}
		printMigrationPlan(cands)
		return nil
	}
	if *to == "" {
		return fmt.Errorf("迁移需要 --to 指定目标根目录")
	}
	if !filepath.IsAbs(*to) {
		return fmt.Errorf("--to 需要绝对路径: %s", *to)
	}

	selected := pickCandidates(cands, *ids, *all, migrate.StatusReady)
	if len(selected) == 0 {
		return fmt.Errorf("没有匹配的可迁移缓存")
	}
	if err := confirmMigration("迁移", selected, *dry, *yes, jsonOut); err != nil {
		return err
	}
	engine := migrate.NewEngine(env)
	results := engine.Migrate(ctx, migrate.MigrateRequest{
		Candidates: selected, TargetRoot: *to, DryRun: *dry,
	}, os.Stdout)
	return reportMigration(results)
}

// pickCandidates selects candidates by status; --ids overrides the status
// filter so a rejected item still reports its own reason.
func pickCandidates(cands []*migrate.Candidate, idsCSV string, all bool, wantStatus string) []*migrate.Candidate {
	if idsCSV != "" {
		var out []*migrate.Candidate
		for _, id := range strings.Split(idsCSV, ",") {
			id = strings.TrimSpace(id)
			for _, c := range cands {
				if c.ID == id {
					out = append(out, c)
					break
				}
			}
		}
		return out
	}
	var out []*migrate.Candidate
	for _, c := range cands {
		if all && c.Status == wantStatus {
			out = append(out, c)
		}
	}
	return out
}

func printMigrationPlan(cands []*migrate.Candidate) {
	if len(cands) == 0 {
		fmt.Println("没有发现可迁移的缓存")
		return
	}
	for _, c := range cands {
		status := "可迁移"
		switch c.Status {
		case migrate.StatusMigrated:
			status = "已迁移"
		case migrate.StatusBlocked:
			status = "不可迁移"
		}
		fmt.Printf("%-24s %-8s %10s  %s\n", c.ID, status, scan.FormatSize(c.Size), c.Title)
		if c.Status == migrate.StatusMigrated && c.MigratedTo != "" {
			fmt.Printf("    %s → %s\n", c.Path, c.MigratedTo)
			if !c.Recorded {
				fmt.Println("    (外部创建的链接,本工具无法自动迁回)")
			}
			continue
		}
		fmt.Printf("    %s\n", c.Path)
		if c.Note != "" {
			fmt.Printf("    提示: %s\n", c.Note)
		}
	}
	summary := migrate.SummarizePlan(cands)
	fmt.Printf("\n共 %d 项,可迁移 %d 项,合计约 %s\n", summary.Candidates, summary.Migratable, scan.FormatSize(summary.TotalSize))
}

func encodeMigrationPlan(cands []*migrate.Candidate) error {
	enc := json.NewEncoder(os.Stdout)
	enc.SetIndent("", "  ")
	return enc.Encode(map[string]any{
		"candidates": cands,
		"summary":    migrate.SummarizePlan(cands),
	})
}

func confirmMigration(verb string, selected []*migrate.Candidate, dry, yes, jsonOut bool) error {
	var total int64
	for _, c := range selected {
		total += c.Size
	}
	if !jsonOut {
		fmt.Printf("将%s %d 项,合计约 %s:\n", verb, len(selected), scan.FormatSize(total))
		for _, c := range selected {
			fmt.Printf("  [%s] %10s  %s\n", c.ID, scan.FormatSize(c.Size), c.Title)
		}
	}
	if dry || yes {
		return nil
	}
	fmt.Printf("确认%s? 输入 yes 继续: ", verb)
	var answer string
	_, _ = fmt.Scanln(&answer)
	if strings.TrimSpace(strings.ToLower(answer)) != "yes" {
		return fmt.Errorf("已取消")
	}
	return nil
}

func reportMigration(results []migrate.Result) error {
	var okCount, fails int
	var moved int64
	for _, res := range results {
		if res.OK {
			okCount++
			moved += res.Bytes
			continue
		}
		fails++
		fmt.Printf("✗ %s: %s\n", res.Title, res.Message)
	}
	fmt.Printf("完成: %d 项成功,%d 项失败,共移动约 %s\n", okCount, fails, scan.FormatSize(moved))
	if fails > 0 {
		return fmt.Errorf("%d 项未完成", fails)
	}
	return nil
}
