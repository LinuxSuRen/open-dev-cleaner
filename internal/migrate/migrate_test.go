package migrate

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/LinuxSuRen/open-dev-cleaner/internal/scan"
)

// setupState points the migration ledger at a temp file.
func setupState(t *testing.T) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "state", "migrations.json")
	t.Setenv("ODC_STATE", path)
	return path
}

// setupEnv builds an isolated environment with real temp directories.
func setupEnv(t *testing.T) *scan.Env {
	t.Helper()
	home := t.TempDir()
	return &scan.Env{
		GOOS: runtime.GOOS, Home: home,
		CacheDir: filepath.Join(home, ".cache"),
		AppData:  filepath.Join(home, ".local", "share"),
		// Never let discovery probe the real toolchain: tests must only
		// look at the temp directories above.
		NoExternal: true,
	}
}

func writeTree(t *testing.T, root string, files map[string]int) {
	t.Helper()
	for name, size := range files {
		full := filepath.Join(root, name)
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, make([]byte, size), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

func TestCopyTree(t *testing.T) {
	src := t.TempDir()
	writeTree(t, src, map[string]int{
		"a.bin":          1024,
		"sub/b.bin":      2048,
		"sub/deep/c.bin": 512,
	})
	// A read-only directory, as found in Go's module cache.
	roDir := filepath.Join(src, "ro")
	if err := os.MkdirAll(roDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(roDir, "x.bin"), make([]byte, 128), 0o444); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(roDir, 0o555); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(roDir, 0o755) })

	linkCreated := false
	if runtime.GOOS != "windows" {
		if err := os.Symlink("a.bin", filepath.Join(src, "link")); err == nil {
			linkCreated = true
		}
	}

	dst := filepath.Join(t.TempDir(), "copy")
	stats, err := copyTree(context.Background(), src, dst, nil)
	if err != nil {
		t.Fatalf("copyTree: %v", err)
	}
	if stats.Files != 4 {
		t.Fatalf("copied files = %d, want 4", stats.Files)
	}
	if stats.Bytes != 1024+2048+512+128 {
		t.Fatalf("copied bytes = %d, want %d", stats.Bytes, 1024+2048+512+128)
	}
	if linkCreated && stats.Links != 1 {
		t.Fatalf("copied links = %d, want 1", stats.Links)
	}
	if err := compareTrees(src, dst); err != nil {
		t.Fatalf("compareTrees: %v", err)
	}
	// Contents must match; the read-only directory mode is restored.
	got, err := os.ReadFile(filepath.Join(dst, "sub", "deep", "c.bin"))
	if err != nil || len(got) != 512 {
		t.Fatalf("nested file not copied: %v (%d bytes)", err, len(got))
	}
	if fi, err := os.Stat(filepath.Join(dst, "ro")); err != nil || fi.Mode().Perm() != 0o555 {
		t.Fatalf("read-only dir mode not preserved: %v %v", fi, err)
	}
	if err := os.Chmod(filepath.Join(dst, "ro"), 0o755); err != nil {
		t.Fatal(err)
	}
	if linkCreated {
		target, err := os.Readlink(filepath.Join(dst, "link"))
		if err != nil || target != "a.bin" {
			t.Fatalf("symlink not preserved: %q %v", target, err)
		}
	}
}

func TestCopyTreeCanceled(t *testing.T) {
	src := t.TempDir()
	writeTree(t, src, map[string]int{"a.bin": 1024})
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := copyTree(ctx, src, filepath.Join(t.TempDir(), "dst"), nil); err == nil {
		t.Fatal("canceled context should abort the copy")
	}
}

func TestSnapshotDetectsChange(t *testing.T) {
	src := t.TempDir()
	writeTree(t, src, map[string]int{"a": 100})
	snap, bytes, err := snapshotTree(src)
	if err != nil {
		t.Fatal(err)
	}
	if bytes != 100 {
		t.Fatalf("snapshot bytes = %d, want 100", bytes)
	}
	if err := verifySnapshot(src, snap); err != nil {
		t.Fatalf("unchanged source should verify: %v", err)
	}
	writeTree(t, src, map[string]int{"b": 50})
	if err := verifySnapshot(src, snap); err == nil {
		t.Fatal("a cache changed during the copy must be detected")
	}

	// A same-size rewrite (new mtime) must be detected as well.
	snap, _, err = snapshotTree(src)
	if err != nil {
		t.Fatal(err)
	}
	time.Sleep(10 * time.Millisecond)
	if err := os.WriteFile(filepath.Join(src, "a"), make([]byte, 100), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := verifySnapshot(src, snap); err == nil {
		t.Fatal("a same-size rewrite during the copy must be detected")
	}
}

func TestMigrateAndRevertLink(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("symlink semantics are covered by junctions; this test uses POSIX links")
	}
	setupState(t)
	env := setupEnv(t)

	src := filepath.Join(env.CacheDir, "go-build")
	writeTree(t, src, map[string]int{"00/hash-d": 4096, "01/hash-a": 100})
	c := &Candidate{
		ID: "go:build-cache", Tool: "go", ToolTitle: "Go", Title: "Go 构建缓存",
		Path: src, Subdir: "go-build", Strategy: StrategyLink, Status: StatusReady,
		Size: 4196,
	}

	targetRoot := filepath.Join(t.TempDir(), "big-disk")
	engine := NewEngine(env)
	results := engine.Migrate(context.Background(), MigrateRequest{
		Candidates: []*Candidate{c}, TargetRoot: targetRoot,
	}, nil)
	if len(results) != 1 || !results[0].OK {
		t.Fatalf("migrate failed: %+v", results)
	}

	target := filepath.Join(targetRoot, "go-build")
	linkTarget, ok := readDirLink(src)
	if !ok || linkTarget != target {
		t.Fatalf("source is not a link to %s: %q ok=%v", target, linkTarget, ok)
	}
	if _, err := os.Stat(filepath.Join(src, "00", "hash-d")); err != nil {
		t.Fatalf("data unreadable through the link: %v", err)
	}
	if _, ok := NewEngine(env).State.Find(src); !ok {
		t.Fatal("migration was not recorded")
	}
	if entries, err := os.ReadDir(env.CacheDir); err != nil || len(entries) != 1 {
		t.Fatalf("no leftover old directory expected, got %v (%v)", entries, err)
	}

	// The plan must now report the migrated state.
	planner := NewPlanner(env)
	plan := planner.Plan(context.Background(), nil, nil)
	var migrated *Candidate
	for _, cand := range plan {
		if cand.ID == c.ID {
			migrated = cand
		}
	}
	if migrated == nil || migrated.Status != StatusMigrated || !migrated.Recorded {
		t.Fatalf("plan should show a recorded migration: %+v", migrated)
	}

	// Revert and check data is back, target is gone, ledger is empty.
	results = NewEngine(env).Revert(context.Background(), []*Candidate{migrated}, false, nil)
	if len(results) != 1 || !results[0].OK {
		t.Fatalf("revert failed: %+v", results)
	}
	if _, ok := readDirLink(src); ok {
		t.Fatal("source should be a real directory after revert")
	}
	if _, err := os.Stat(filepath.Join(src, "00", "hash-d")); err != nil {
		t.Fatalf("data missing after revert: %v", err)
	}
	if _, err := os.Stat(target); !os.IsNotExist(err) {
		t.Fatalf("migration target should be removed after revert: %v", err)
	}
	if _, ok := NewEngine(env).State.Find(src); ok {
		t.Fatal("ledger should be empty after revert")
	}
}

func TestMigrateDryRunAndRejections(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("uses POSIX paths for nested-target checks")
	}
	setupState(t)
	env := setupEnv(t)
	src := filepath.Join(t.TempDir(), "cache")
	writeTree(t, src, map[string]int{"a": 1})
	c := &Candidate{ID: "x", Title: "X", Path: src, Subdir: "x", Strategy: StrategyLink, Status: StatusReady, Size: 1}

	// dry-run: nothing moves and no link appears
	targetRoot := filepath.Join(t.TempDir(), "dest")
	res := NewEngine(env).Migrate(context.Background(), MigrateRequest{
		Candidates: []*Candidate{c}, TargetRoot: targetRoot, DryRun: true,
	}, nil)
	if !res[0].OK {
		t.Fatalf("dry-run failed: %+v", res[0])
	}
	if _, err := os.Stat(filepath.Join(targetRoot, "x")); !os.IsNotExist(err) {
		t.Fatal("dry-run must not create the target")
	}
	if _, ok := readDirLink(src); ok {
		t.Fatal("dry-run must not replace the source")
	}

	// target inside source
	res = NewEngine(env).Migrate(context.Background(), MigrateRequest{
		Candidates: []*Candidate{c}, TargetRoot: filepath.Join(src, "inner"),
	}, nil)
	if res[0].OK || !strings.Contains(res[0].Message, "内部") {
		t.Fatalf("nested target must be rejected: %+v", res[0])
	}

	// existing non-empty target
	other := filepath.Join(t.TempDir(), "dest2")
	writeTree(t, filepath.Join(other, "x"), map[string]int{"occupied": 1})
	res = NewEngine(env).Migrate(context.Background(), MigrateRequest{
		Candidates: []*Candidate{c}, TargetRoot: other,
	}, nil)
	if res[0].OK || !strings.Contains(res[0].Message, "非空") {
		t.Fatalf("non-empty target must be rejected: %+v", res[0])
	}

	// a target root that is a symlink pointing into the source
	inner := filepath.Join(src, "inner")
	if err := os.MkdirAll(inner, 0o755); err != nil {
		t.Fatal(err)
	}
	linkRoot := filepath.Join(t.TempDir(), "linked-root")
	if err := os.Symlink(inner, linkRoot); err != nil {
		t.Fatal(err)
	}
	res = NewEngine(env).Migrate(context.Background(), MigrateRequest{
		Candidates: []*Candidate{c}, TargetRoot: linkRoot,
	}, nil)
	if res[0].OK || !strings.Contains(res[0].Message, "内部") {
		t.Fatalf("symlinked target inside the source must be rejected: %+v", res[0])
	}

	// missing source must be reported, not crash
	res = NewEngine(env).Migrate(context.Background(), MigrateRequest{
		Candidates: []*Candidate{{ID: "gone", Title: "gone", Path: filepath.Join(t.TempDir(), "nope"), Subdir: "gone", Strategy: StrategyLink, Status: StatusReady}},
		TargetRoot: filepath.Join(t.TempDir(), "dest3"),
	}, nil)
	if res[0].OK {
		t.Fatalf("missing source must fail: %+v", res[0])
	}
}

func TestRevertRequiresRecord(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX symlinks")
	}
	setupState(t)
	env := setupEnv(t)
	realDir := filepath.Join(t.TempDir(), "real")
	writeTree(t, realDir, map[string]int{"a": 1})
	src := filepath.Join(t.TempDir(), "linked")
	if err := os.Symlink(realDir, src); err != nil {
		t.Fatal(err)
	}
	c := &Candidate{ID: "x", Title: "X", Path: src, Strategy: StrategyLink, Status: StatusMigrated, Size: 1}
	res := NewEngine(env).Revert(context.Background(), []*Candidate{c}, false, nil)
	if res[0].OK || !strings.Contains(res[0].Message, "记录") {
		t.Fatalf("unrecorded link must not be reverted: %+v", res[0])
	}
	if _, err := os.Stat(realDir); err != nil {
		t.Fatal("real target must not be touched")
	}
}

func TestPlanGoAndNpm(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("npm discovery uses the unix layout when GOOS is not windows")
	}
	setupState(t)
	env := setupEnv(t)
	env.NoExternal = true
	writeTree(t, filepath.Join(env.CacheDir, "go-build"), map[string]int{"a": 10})
	writeTree(t, filepath.Join(env.Home, "go", "pkg", "mod"), map[string]int{"b": 20})
	writeTree(t, filepath.Join(env.Home, ".npm", "_cacache"), map[string]int{"c": 30})

	plan := NewPlanner(env).Plan(context.Background(), nil, nil)
	byID := map[string]*Candidate{}
	for _, c := range plan {
		byID[c.ID] = c
	}
	for _, id := range []string{"go:build-cache", "go:mod-cache", "node:npm-cache"} {
		c, ok := byID[id]
		if !ok {
			t.Fatalf("missing candidate %s in %+v", id, byID)
		}
		if c.Status != StatusReady || c.Size == 0 || c.Subdir == "" || c.Strategy != StrategyLink {
			t.Errorf("candidate %s looks wrong: %+v", id, c)
		}
	}

	summary := SummarizePlan(plan)
	if summary.Candidates != len(plan) || summary.Migratable < 3 {
		t.Fatalf("unexpected summary: %+v", summary)
	}
}

func TestPlanDetectsExternalLink(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("POSIX symlinks")
	}
	setupState(t)
	env := setupEnv(t)
	env.NoExternal = true
	realDir := filepath.Join(t.TempDir(), "moved-go-build")
	writeTree(t, realDir, map[string]int{"x": 64})
	src := filepath.Join(env.CacheDir, "go-build")
	if err := os.MkdirAll(env.CacheDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(realDir, src); err != nil {
		t.Fatal(err)
	}

	for _, c := range NewPlanner(env).Plan(context.Background(), nil, nil) {
		if c.ID != "go:build-cache" {
			continue
		}
		if c.Status != StatusMigrated || c.MigratedTo != realDir || c.Recorded {
			t.Fatalf("external link must be migrated but unrecorded: %+v", c)
		}
		if c.Size == 0 {
			t.Fatal("size should be measured through the link")
		}
		return
	}
	t.Fatal("go build cache candidate missing")
}

func TestMergeAndRemoveDataRoot(t *testing.T) {
	raw := []byte(`{"log-driver":"json-file","data-root":"/old/docker","features":{"buildkit":true}}`)
	out, prev, err := mergeDataRoot(raw, "/new/docker")
	if err != nil {
		t.Fatal(err)
	}
	if prev != "/old/docker" {
		t.Fatalf("prev = %q", prev)
	}
	var cfg map[string]any
	if err := json.Unmarshal(out, &cfg); err != nil {
		t.Fatal(err)
	}
	if cfg["data-root"] != "/new/docker" || cfg["log-driver"] != "json-file" {
		t.Fatalf("merge lost settings: %s", out)
	}
	if _, ok := cfg["features"]; !ok {
		t.Fatalf("nested settings lost: %s", out)
	}

	// No data-root before: creating one is fine.
	out, prev, err = mergeDataRoot(nil, "/new/docker")
	if err != nil || prev != "" {
		t.Fatalf("empty config: %v %q", err, prev)
	}
	if !strings.Contains(string(out), "/new/docker") {
		t.Fatalf("data-root not written: %s", out)
	}

	// Invalid JSON is refused.
	if _, _, err := mergeDataRoot([]byte("{oops"), "/x"); err == nil {
		t.Fatal("invalid json must be rejected")
	}

	// removeDataRoot round-trips, and refuses a changed target.
	removed, err := removeDataRoot(out, "/new/docker")
	if err != nil {
		t.Fatal(err)
	}
	if removed != nil {
		t.Fatalf("the only key should leave nothing behind, got %s", removed)
	}
	if _, err := removeDataRoot(out, "/somewhere/else"); err == nil {
		t.Fatal("changed data-root must not be overwritten")
	}
	keep := []byte(`{"data-root":"/new/docker","log-driver":"json-file"}`)
	if out, err := removeDataRoot(keep, "/new/docker"); err != nil || strings.Contains(string(out), "data-root") {
		t.Fatalf("data-root should be removed while keeping other keys: %s %v", out, err)
	}
	if out, err := removeDataRoot(nil, "/x"); err != nil || out != nil {
		t.Fatalf("empty config: %v %v", out, err)
	}
}

func TestDockerMigrateAndRevert(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("the Docker data-root strategy only runs on Linux")
	}
	setupState(t)
	env := setupEnv(t)
	env.GOOS = "linux"
	env.NoExternal = false // the fake docker/systemctl below live on PATH

	root := filepath.Join(t.TempDir(), "docker-root")
	writeTree(t, root, map[string]int{"overlay2/abc/merged/app.log": 4096})
	configPath := filepath.Join(t.TempDir(), "daemon.json")
	if err := os.WriteFile(configPath, []byte(`{"log-driver":"json-file"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	stateDir := t.TempDir()
	binDir := t.TempDir()
	writeExec(t, filepath.Join(binDir, "docker"), `#!/bin/sh
if [ "$1" = "ps" ]; then
  [ "$FAKE_DOCKER_CONTAINERS" = "1" ] && echo deadbeef
  exit 0
fi
if [ -f "$FAKE_DOCKER_STATE/stopped" ]; then
  exit 1
fi
if [ "$1" = "info" ]; then
  root="$FAKE_DOCKER_ROOT"
  if [ -f "$FAKE_DOCKER_CONFIG" ]; then
    configured=$(sed -n 's/.*"data-root"[[:space:]]*:[[:space:]]*"\([^"]*\)".*/\1/p' "$FAKE_DOCKER_CONFIG" | head -n 1)
    [ -n "$configured" ] && root="$configured"
  fi
  echo "$root"
  exit 0
fi
exit 0
`)
	writeExec(t, filepath.Join(binDir, "systemctl"), `#!/bin/sh
case "$1" in
  stop) mkdir -p "$FAKE_DOCKER_STATE"; : > "$FAKE_DOCKER_STATE/stopped" ;;
  start) rm -f "$FAKE_DOCKER_STATE/stopped" ;;
esac
exit 0
`)
	// Keep Go/npm discovery away from the real tool chains.
	for _, name := range []string{"go", "npm"} {
		writeExec(t, filepath.Join(binDir, name), "#!/bin/sh\nexit 1\n")
	}
	t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("FAKE_DOCKER_ROOT", root)
	t.Setenv("FAKE_DOCKER_CONFIG", configPath)
	t.Setenv("FAKE_DOCKER_STATE", stateDir)
	t.Setenv("FAKE_DOCKER_CONTAINERS", "0")

	c := &Candidate{
		ID: "docker:data-root", Tool: "docker", ToolTitle: "Docker",
		Title: "Docker 数据目录", Path: root, Subdir: "docker",
		Strategy: StrategyDockerDataRoot, Status: StatusReady, Size: 4096,
	}
	targetRoot := filepath.Join(t.TempDir(), "big-disk")
	newEngine := func() *Engine {
		e := NewEngine(env)
		e.daemonConfig = configPath
		e.assumeRoot = true
		return e
	}

	// A running container must block the migration before anything moves.
	t.Setenv("FAKE_DOCKER_CONTAINERS", "1")
	res := newEngine().Migrate(context.Background(), MigrateRequest{
		Candidates: []*Candidate{c}, TargetRoot: targetRoot,
	}, nil)
	if res[0].OK || !strings.Contains(res[0].Message, "容器") {
		t.Fatalf("running containers must block migration: %+v", res[0])
	}
	if _, err := os.Stat(root); err != nil {
		t.Fatalf("blocked migration must not touch the data root: %v", err)
	}
	t.Setenv("FAKE_DOCKER_CONTAINERS", "0")

	res = newEngine().Migrate(context.Background(), MigrateRequest{
		Candidates: []*Candidate{c}, TargetRoot: targetRoot,
	}, nil)
	if !res[0].OK {
		t.Fatalf("docker migration failed: %+v (log above)", res[0])
	}
	target := filepath.Join(targetRoot, "docker")
	if _, err := os.Stat(filepath.Join(target, "overlay2", "abc", "merged", "app.log")); err != nil {
		t.Fatalf("data not migrated: %v", err)
	}
	if _, err := os.Stat(root); !os.IsNotExist(err) {
		t.Fatalf("old data root should be removed: %v", err)
	}
	cfg := readJSON(t, configPath)
	if cfg["data-root"] != target {
		t.Fatalf("data-root not written: %v", cfg)
	}
	if cfg["log-driver"] != "json-file" {
		t.Fatalf("unrelated daemon settings lost: %v", cfg)
	}
	if _, ok := newEngine().State.FindByID("docker:data-root"); !ok {
		t.Fatal("docker migration was not recorded")
	}

	// The plan must report the migrated docker root and allow reverting.
	plan := NewPlanner(env).Plan(context.Background(), nil, nil)
	var migrated *Candidate
	for _, cand := range plan {
		if cand.ID == "docker:data-root" {
			migrated = cand
		}
	}
	if migrated == nil || migrated.Status != StatusMigrated || !migrated.Recorded {
		t.Fatalf("plan should expose the recorded docker migration: %+v", migrated)
	}

	res = newEngine().Revert(context.Background(), []*Candidate{migrated}, false, nil)
	if !res[0].OK {
		t.Fatalf("docker revert failed: %+v", res[0])
	}
	if _, err := os.Stat(filepath.Join(root, "overlay2", "abc", "merged", "app.log")); err != nil {
		t.Fatalf("data not restored: %v", err)
	}
	if _, err := os.Stat(target); !os.IsNotExist(err) {
		t.Fatalf("migration target should be removed: %v", err)
	}
	cfg = readJSON(t, configPath)
	if _, ok := cfg["data-root"]; ok {
		t.Fatalf("data-root should be removed after revert: %v", cfg)
	}
	if cfg["log-driver"] != "json-file" {
		t.Fatalf("unrelated daemon settings lost on revert: %v", cfg)
	}
	if _, ok := newEngine().State.FindByID("docker:data-root"); ok {
		t.Fatal("docker record should be removed after revert")
	}
}

func writeExec(t *testing.T, path, content string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(content), 0o755); err != nil {
		t.Fatal(err)
	}
}

func TestDockerMigrateFailureKeepsSource(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("the Docker data-root strategy only runs on Linux")
	}
	setupState(t)
	oldWait := dockerWaitTimeout
	dockerWaitTimeout = 200 * time.Millisecond
	t.Cleanup(func() { dockerWaitTimeout = oldWait })

	env := setupEnv(t)
	env.GOOS = "linux"
	env.NoExternal = false

	root := filepath.Join(t.TempDir(), "docker-root")
	writeTree(t, root, map[string]int{"overlay2/abc/layer": 4096})
	configPath := filepath.Join(t.TempDir(), "daemon.json")
	if err := os.WriteFile(configPath, []byte(`{"log-driver":"json-file"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	stateDir := t.TempDir()
	binDir := t.TempDir()
	writeExec(t, filepath.Join(binDir, "docker"), `#!/bin/sh
if [ "$1" = "ps" ]; then
  exit 0
fi
if [ -f "$FAKE_DOCKER_STATE/stopped" ]; then
  exit 1
fi
if [ "$1" = "info" ]; then
  root="$FAKE_DOCKER_ROOT"
  if [ -f "$FAKE_DOCKER_CONFIG" ]; then
    configured=$(sed -n 's/.*"data-root"[[:space:]]*:[[:space:]]*"\([^"]*\)".*/\1/p' "$FAKE_DOCKER_CONFIG" | head -n 1)
    [ -n "$configured" ] && root="$configured"
  fi
  echo "$root"
  exit 0
fi
exit 0
`)
	writeExec(t, filepath.Join(binDir, "systemctl"), `#!/bin/sh
case "$1" in
  stop) mkdir -p "$FAKE_DOCKER_STATE"; : > "$FAKE_DOCKER_STATE/stopped"; exit 0 ;;
  start) exit 1 ;;
esac
exit 1
`)
	writeExec(t, filepath.Join(binDir, "service"), "#!/bin/sh\nexit 1\n")
	for _, name := range []string{"go", "npm"} {
		writeExec(t, filepath.Join(binDir, name), "#!/bin/sh\nexit 1\n")
	}
	t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("FAKE_DOCKER_ROOT", root)
	t.Setenv("FAKE_DOCKER_CONFIG", configPath)
	t.Setenv("FAKE_DOCKER_STATE", stateDir)

	engine := NewEngine(env)
	engine.daemonConfig = configPath
	engine.assumeRoot = true
	c := &Candidate{
		ID: "docker:data-root", Tool: "docker", ToolTitle: "Docker",
		Title: "Docker 数据目录", Path: root, Subdir: "docker",
		Strategy: StrategyDockerDataRoot, Status: StatusReady, Size: 4096,
	}
	targetRoot := filepath.Join(t.TempDir(), "big-disk")
	res := engine.Migrate(context.Background(), MigrateRequest{
		Candidates: []*Candidate{c}, TargetRoot: targetRoot,
	}, nil)
	if res[0].OK || !strings.Contains(res[0].Message, "启动失败") {
		t.Fatalf("start failure should abort the migration: %+v", res[0])
	}
	// The source data root must still be intact, and the config unchanged.
	if _, err := os.Stat(filepath.Join(root, "overlay2", "abc", "layer")); err != nil {
		t.Fatalf("source data root was damaged: %v", err)
	}
	cfg := readJSON(t, configPath)
	if _, ok := cfg["data-root"]; ok || cfg["log-driver"] != "json-file" {
		t.Fatalf("config should be restored: %v", cfg)
	}
	if _, ok := NewEngine(env).State.FindByID("docker:data-root"); ok {
		t.Fatal("failed migration must not be recorded")
	}
	// The verified copy is kept for the user to inspect/delete.
	if _, err := os.Stat(filepath.Join(targetRoot, "docker", "overlay2", "abc", "layer")); err != nil {
		t.Fatalf("target copy should be preserved on failure: %v", err)
	}
}

func readJSON(t *testing.T, path string) map[string]any {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var out map[string]any
	if err := json.Unmarshal(raw, &out); err != nil {
		t.Fatalf("invalid json %s: %v", path, err)
	}
	return out
}

func TestValidateMove(t *testing.T) {
	cases := []struct {
		src, target string
		wantErr     bool
	}{
		{"/home/u/.cache", "/data/cache", false},
		{"/home/u/.cache", "/home/u/.cache/inner", true},
		{"/home/u/.cache", "/home/u", true},
		{"/home/u/.cache", "/home/u/.cache", true},
	}
	for _, c := range cases {
		if err := validateMove(c.src, c.target); (err != nil) != c.wantErr {
			t.Errorf("validateMove(%q,%q) = %v, wantErr %v", c.src, c.target, err, c.wantErr)
		}
	}
}
