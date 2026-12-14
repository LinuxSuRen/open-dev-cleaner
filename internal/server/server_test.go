package server

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/LinuxSuRen/open-dev-cleaner/internal/migrate"
	"github.com/LinuxSuRen/open-dev-cleaner/internal/scan"
)

func testEnv(t *testing.T) *scan.Env {
	t.Helper()
	return &scan.Env{
		GOOS: "linux", Home: t.TempDir(),
		CacheDir: t.TempDir(), AppData: t.TempDir(),
		NoExternal: true,
	}
}

func newTestServer(t *testing.T, last []*scan.Target) *Server {
	t.Helper()
	web := fstest.MapFS{
		"index.html": &fstest.MapFile{Data: []byte("<html>odc</html>")},
		"css/x.css":  &fstest.MapFile{Data: []byte("body{}")},
	}
	s := New(testEnv(t), web)
	s.lastScan = last
	return s
}

func TestCleanRequiresDangerConfirm(t *testing.T) {
	last := []*scan.Target{{
		ID: "docker:volumes", Tool: "docker", ToolTitle: "Docker",
		Title: "数据卷", Risk: scan.RiskDangerous,
		Method: scan.MethodCommand, Cmd: []string{"true"}, Available: true,
	}}
	s := newTestServer(t, last)

	// without confirm -> rejected
	req := apiRequest(http.MethodPost, "/api/clean", `{"ids":["docker:volumes"]}`)
	rec := httptest.NewRecorder()
	s.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("dangerous clean without confirm: got %d, want 400", rec.Code)
	}

	// with confirm + dry-run -> streamed
	req = apiRequest(http.MethodPost, "/api/clean",
		`{"ids":["docker:volumes"],"dangerConfirm":true,"dryRun":true}`)
	rec = httptest.NewRecorder()
	s.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("dangerous dry-run: got %d, want 200 (body %s)", rec.Code, rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), "dry-run") {
		t.Fatalf("expected dry-run output, got: %s", rec.Body.String())
	}
}

func TestCleanUnknownID(t *testing.T) {
	s := newTestServer(t, nil)
	req := apiRequest(http.MethodPost, "/api/clean", `{"ids":["nope"]}`)
	rec := httptest.NewRecorder()
	s.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("got %d", rec.Code)
	}
	if !strings.Contains(rec.Body.String(), "未在最近扫描中找到") {
		t.Fatalf("expected unknown-id warning, got: %s", rec.Body.String())
	}
}

func TestCleanGroupExpandsChildren(t *testing.T) {
	tmp := t.TempDir()
	dir := tmp + "/inner"
	if err := mkdirAll(dir); err != nil {
		t.Fatal(err)
	}
	last := []*scan.Target{{
		ID: "grp", Tool: "t", ToolTitle: "T", Title: "group",
		Risk: scan.RiskSafe, Method: scan.MethodGroup, Available: true,
		Items: []*scan.Target{{
			ID: "child", Tool: "t", ToolTitle: "T", Title: "child",
			Path: dir, AllowedRoot: tmp, Risk: scan.RiskSafe,
			Method: scan.MethodDir, Available: true,
		}},
	}}
	s := newTestServer(t, last)
	// point cleaner env at the same temp tree
	s.env.Home = tmp

	req := apiRequest(http.MethodPost, "/api/clean", `{"ids":["grp"]}`)
	rec := httptest.NewRecorder()
	s.Handler().ServeHTTP(rec, req)
	body := rec.Body.String()
	if !strings.Contains(body, "已删除目录") {
		t.Fatalf("group should clean child dir, got: %s", body)
	}
	if exists(dir) {
		t.Fatal("child dir should be removed")
	}
}

func TestScanJSONEndpoint(t *testing.T) {
	s := newTestServer(t, nil)
	req := apiRequest(http.MethodGet, "/api/scan?format=json", "")
	rec := httptest.NewRecorder()
	s.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("scan json: %d", rec.Code)
	}
	var out struct {
		Summary *scan.Summary `json:"summary"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatalf("invalid json: %v", err)
	}
	if out.Summary == nil {
		t.Fatal("summary missing")
	}
}

func TestStaticServing(t *testing.T) {
	s := newTestServer(t, nil)
	h := s.Handler()

	for path, want := range map[string]int{"/": 200, "/static/css/x.css": 200, "/nope": 404} {
		req := httptest.NewRequest(http.MethodGet, path, nil)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != want {
			t.Fatalf("GET %s: got %d want %d", path, rec.Code, want)
		}
	}

	// Path traversal is neutralized by the mux redirect and by the handler.
	req := httptest.NewRequest(http.MethodGet, "/static/../index.html", nil)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code == http.StatusOK && strings.Contains(rec.Body.String(), "odc") {
		t.Fatalf("traversal unexpectedly served file content: %d %s", rec.Code, rec.Body.String())
	}
}

func mkdirAll(p string) error { return os.MkdirAll(p, 0o755) }

func exists(p string) bool {
	_, err := os.Stat(p)
	return err == nil
}

// apiRequest builds a request the way the browser does: loopback Host and a
// JSON content type for bodies.
func apiRequest(method, target, body string) *http.Request {
	var req *http.Request
	if body == "" {
		req = httptest.NewRequest(method, target, nil)
	} else {
		req = httptest.NewRequest(method, target, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
	}
	req.Host = "127.0.0.1:8420"
	return req
}

func newMigrationServer(t *testing.T, env *scan.Env) *Server {
	t.Helper()
	t.Setenv("ODC_STATE", filepath.Join(t.TempDir(), "state.json"))
	return New(env, fstest.MapFS{"index.html": &fstest.MapFile{Data: []byte("<html>odc</html>")}})
}

func planMigrations(t *testing.T, s *Server) ([]*migrate.Candidate, *migrate.Summary) {
	t.Helper()
	req := apiRequest(http.MethodGet, "/api/migrations?format=json", "")
	rec := httptest.NewRecorder()
	s.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("plan: %d %s", rec.Code, rec.Body.String())
	}
	var out struct {
		Candidates []*migrate.Candidate `json:"candidates"`
		Summary    *migrate.Summary     `json:"summary"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatalf("invalid json: %v", err)
	}
	if out.Summary == nil || out.Summary.Candidates != len(out.Candidates) {
		t.Fatalf("summary mismatch: %+v", out.Summary)
	}
	return out.Candidates, out.Summary
}

func postMigration(t *testing.T, s *Server, body string) *httptest.ResponseRecorder {
	t.Helper()
	req := apiRequest(http.MethodPost, "/api/migrations", body)
	rec := httptest.NewRecorder()
	s.Handler().ServeHTTP(rec, req)
	return rec
}

func TestMigrationsPlanJSON(t *testing.T) {
	env := testEnv(t)
	s := newMigrationServer(t, env)
	cache := filepath.Join(env.Home, ".npm", "_cacache")
	if err := os.MkdirAll(cache, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(cache, "blob"), []byte("npm cache"), 0o644); err != nil {
		t.Fatal(err)
	}

	cands, _ := planMigrations(t, s)
	for _, c := range cands {
		if c.ID == "node:npm-cache" {
			if c.Status != migrate.StatusReady || c.Size == 0 || c.Subdir != "npm-cache" {
				t.Fatalf("unexpected npm candidate: %+v", c)
			}
			return
		}
	}
	t.Fatalf("npm cache candidate missing: %+v", cands)
}

func TestMigrationsValidation(t *testing.T) {
	s := newMigrationServer(t, testEnv(t))

	cases := []struct {
		body string
		want int
	}{
		{`{}`, http.StatusBadRequest},
		// migration requires an explicit confirmation
		{`{"ids":["x"],"targetRoot":"/tmp/odc"}`, http.StatusBadRequest},
		// ... and a target directory
		{`{"ids":["x"],"confirm":true}`, http.StatusBadRequest},
		// unknown action
		{`{"ids":["x"],"action":"delete","confirm":true}`, http.StatusBadRequest},
		// nothing was planned, so the id cannot be resolved
		{`{"ids":["x"],"targetRoot":"/tmp/odc","confirm":true}`, http.StatusBadRequest},
	}
	for _, c := range cases {
		if rec := postMigration(t, s, c.body); rec.Code != c.want {
			t.Errorf("POST %s: got %d want %d (%s)", c.body, rec.Code, c.want, rec.Body.String())
		}
	}
}

func TestMigrationRoundTrip(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("relies on POSIX symlink semantics")
	}
	env := testEnv(t)
	s := newMigrationServer(t, env)
	cache := filepath.Join(env.Home, ".npm", "_cacache")
	if err := os.MkdirAll(filepath.Join(cache, "content-v2"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(cache, "content-v2", "blob"), make([]byte, 2048), 0o644); err != nil {
		t.Fatal(err)
	}

	if _, summary := planMigrations(t, s); summary.Migratable == 0 {
		t.Fatalf("expected a migratable candidate, got %+v", summary)
	}

	targetRoot := filepath.Join(t.TempDir(), "big-disk")
	rec := postMigration(t, s,
		fmt.Sprintf(`{"ids":["node:npm-cache"],"targetRoot":%q,"confirm":true}`, targetRoot))
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "迁移完成") {
		t.Fatalf("migrate: %d %s", rec.Code, rec.Body.String())
	}
	target := filepath.Join(targetRoot, "npm-cache")
	fi, err := os.Lstat(cache)
	if err != nil || fi.Mode()&os.ModeSymlink == 0 {
		t.Fatalf("cache should be a symlink now: %v %v", fi, err)
	}
	if _, err := os.Stat(filepath.Join(cache, "content-v2", "blob")); err != nil {
		t.Fatalf("data unreadable through the symlink: %v", err)
	}
	if !exists(target) {
		t.Fatal("data should have moved to the target")
	}

	rec = postMigration(t, s, `{"ids":["node:npm-cache"],"action":"revert","confirm":true}`)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "迁回完成") {
		t.Fatalf("revert: %d %s", rec.Code, rec.Body.String())
	}
	if fi, err := os.Lstat(cache); err != nil || fi.Mode()&os.ModeSymlink != 0 {
		t.Fatalf("cache should be a real directory again: %v %v", fi, err)
	}
	if _, err := os.Stat(filepath.Join(cache, "content-v2", "blob")); err != nil {
		t.Fatalf("data missing after revert: %v", err)
	}
	if exists(target) {
		t.Fatal("migration target should be removed after revert")
	}
}

func TestMigrationDryRun(t *testing.T) {
	env := testEnv(t)
	s := newMigrationServer(t, env)
	cache := filepath.Join(env.Home, ".npm", "_cacache")
	if err := os.MkdirAll(cache, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(cache, "blob"), []byte("dry"), 0o644); err != nil {
		t.Fatal(err)
	}
	planMigrations(t, s)

	targetRoot := filepath.Join(t.TempDir(), "dry-target")
	rec := postMigration(t, s,
		fmt.Sprintf(`{"ids":["node:npm-cache"],"targetRoot":%q,"dryRun":true}`, targetRoot))
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "[dry-run]") {
		t.Fatalf("dry-run: %d %s", rec.Code, rec.Body.String())
	}
	if fi, err := os.Lstat(cache); err != nil || fi.Mode()&os.ModeSymlink != 0 {
		t.Fatalf("dry-run must not replace the cache: %v %v", fi, err)
	}
	if exists(targetRoot) {
		t.Fatal("dry-run must not create the destination")
	}
}

func TestAPIGuardRejectsCrossSite(t *testing.T) {
	s := newTestServer(t, nil)
	h := s.Handler()

	// A foreign Host header (DNS rebinding) is refused.
	req := apiRequest(http.MethodGet, "/api/disks", "")
	req.Host = "attacker.example"
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("foreign host: got %d, want 403 (%s)", rec.Code, rec.Body.String())
	}

	// A cross-site Origin is refused even with a normal Host.
	req = apiRequest(http.MethodPost, "/api/clean", `{"ids":["x"]}`)
	req.Header.Set("Origin", "http://attacker.example")
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("cross-site origin: got %d, want 403", rec.Code)
	}

	// Same request without a JSON content type is a form-style CSRF attempt.
	req = apiRequest(http.MethodPost, "/api/clean", `{"ids":["x"]}`)
	req.Header.Del("Content-Type")
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("missing json content type: got %d, want 403", rec.Code)
	}

	// Sec-Fetch-Site cross-site is refused.
	req = apiRequest(http.MethodGet, "/api/disks", "")
	req.Header.Set("Sec-Fetch-Site", "cross-site")
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("cross-site fetch metadata: got %d, want 403", rec.Code)
	}

	// A same-origin request goes through.
	req = apiRequest(http.MethodGet, "/api/disks", "")
	req.Header.Set("Sec-Fetch-Site", "same-origin")
	req.Header.Set("Origin", "http://127.0.0.1:8420")
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("same-origin request: got %d, want 200 (%s)", rec.Code, rec.Body.String())
	}
}

func TestMigrationBusy(t *testing.T) {
	s := newMigrationServer(t, testEnv(t))
	s.lastMigrations = []*migrate.Candidate{{
		ID: "x", Title: "x", Path: "/nonexistent", Subdir: "x",
		Strategy: migrate.StrategyLink, Status: migrate.StatusBlocked,
	}}
	s.migMu.Lock()
	rec := postMigration(t, s, `{"ids":["x"],"targetRoot":"/tmp/odc-busy","confirm":true}`)
	s.migMu.Unlock()
	if rec.Code != http.StatusConflict {
		t.Fatalf("busy migration: got %d, want 409 (%s)", rec.Code, rec.Body.String())
	}
}
