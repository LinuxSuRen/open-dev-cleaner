// Package server exposes the scan/clean engine over HTTP with SSE
// streaming, plus the embedded Vue frontend.
package server

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"net"
	"net/http"
	"net/url"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/LinuxSuRen/open-dev-cleaner/internal/migrate"
	"github.com/LinuxSuRen/open-dev-cleaner/internal/scan"
)

// Version information, injected via -ldflags at build time.
var (
	Version   = "dev"
	Commit    = "none"
	BuildDate = "unknown"
)

// Server holds shared state between HTTP handlers.
type Server struct {
	engine     *scan.Engine
	migPlanner *migrate.Planner
	migEngine  *migrate.Engine
	env        *scan.Env
	web        fs.FS

	mu       sync.Mutex
	lastScan []*scan.Target
	// version of lastScan, bumped after each completed scan and after
	// cleaning so the UI knows when to refresh.
	scanEpoch int
	// lastMigrations is the most recent migration plan. Migrations are
	// resolved against it so a crafted request cannot move arbitrary
	// directories.
	lastMigrations []*migrate.Candidate
	// migMu serializes migrations: two concurrent large moves would fight
	// over the same disks.
	migMu sync.Mutex
	// listenAddr is set by the CLI so LAN host names/IPs can be accepted
	// while unknown hosts (DNS rebinding) are rejected.
	listenAddr string
	localOnce  sync.Once
	localIPs   []string
}

// New builds a server serving the web filesystem (already rooted at its
// content directory).
func New(env *scan.Env, web fs.FS) *Server {
	return &Server{
		engine:     scan.NewEngine(env),
		migPlanner: migrate.NewPlanner(env),
		migEngine:  migrate.NewEngine(env),
		env:        env,
		web:        web,
	}
}

// SetListenAddr records the configured listen address (e.g. 127.0.0.1:8420)
// for the API host allow-list. Call it before serving.
func (s *Server) SetListenAddr(addr string) {
	s.listenAddr = addr
}

// Handler returns the routed HTTP handler.
func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()

	mux.HandleFunc("GET /api/version", s.handleVersion)
	mux.HandleFunc("GET /api/disks", s.handleDisks)
	mux.HandleFunc("GET /api/last", s.handleLast)
	mux.HandleFunc("GET /api/scan", s.handleScan)
	mux.HandleFunc("POST /api/clean", s.handleClean)
	mux.HandleFunc("GET /api/migrations", s.handleMigrationPlan)
	mux.HandleFunc("POST /api/migrations", s.handleMigrationRun)
	mux.HandleFunc("GET /{$}", s.handleIndex)
	mux.HandleFunc("GET /static/", s.handleStatic)

	return logRequests(s.guardAPI(mux))
}

// ListenAndServe starts the HTTP server.
func (s *Server) ListenAndServe(ctx context.Context, addr string) error {
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		return err
	}
	srv := &http.Server{Handler: s.Handler(), ReadHeaderTimeout: 10 * time.Second}
	go func() {
		<-ctx.Done()
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		_ = srv.Shutdown(shutdownCtx)
	}()
	fmt.Printf("Open Dev Cleaner %s 已启动: http://%s\n", Version, displayAddr(addr))
	return srv.Serve(ln)
}

func displayAddr(addr string) string {
	if strings.HasPrefix(addr, ":") {
		return "127.0.0.1" + addr
	}
	if strings.Contains(addr, "0.0.0.0") {
		if ip, err := localIP(); err == nil {
			return strings.Replace(addr, "0.0.0.0", ip, 1)
		}
	}
	return addr
}

func localIP() (string, error) {
	conn, err := net.Dial("udp", "8.8.8.8:80")
	if err != nil {
		return "", err
	}
	defer conn.Close()
	return conn.LocalAddr().(*net.UDPAddr).IP.String(), nil
}

// --- SSE helpers ---

type sseWriter struct {
	w       http.ResponseWriter
	flusher http.Flusher
}

func startSSE(w http.ResponseWriter) (*sseWriter, bool) {
	f, ok := w.(http.Flusher)
	if !ok {
		return nil, false
	}
	w.Header().Set("Content-Type", "text/event-stream; charset=utf-8")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")
	w.Header().Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)
	f.Flush()
	return &sseWriter{w: w, flusher: f}, true
}

func (s *sseWriter) send(v any) {
	b, _ := json.Marshal(v)
	fmt.Fprintf(s.w, "data: %s\n\n", b)
	s.flusher.Flush()
}

// --- handlers ---

func (s *Server) handleVersion(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, map[string]any{
		"version": Version, "commit": Commit, "buildDate": BuildDate,
		"goos": s.env.GOOS, "home": s.env.Home,
	})
}

// handleDisks reports per-volume disk usage (platform specific:
// drive letters on Windows, mount points on Linux, APFS volumes on macOS).
func (s *Server) handleDisks(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, map[string]any{"disks": scan.ListVolumes()})
}

func (s *Server) handleLast(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	targets := s.lastScan
	s.mu.Unlock()
	writeJSON(w, map[string]any{"targets": targets, "summary": scan.Summarize(targets)})
}

// handleScan runs a fresh scan. Default mode is SSE streaming; pass
// ?format=json to wait for the full result as a single JSON document
// (handy for CLI/tests).
func (s *Server) handleScan(w http.ResponseWriter, r *http.Request) {
	if r.URL.Query().Get("format") != "json" {
		if sw, ok := startSSE(w); ok {
			var collected []*scan.Target
			collected = s.engine.Run(r.Context(), func(ev scan.Event) {
				if ev.Type == "target" && ev.Target != nil {
					collected = append(collected, ev.Target)
				}
				sw.send(ev)
			})
			s.mu.Lock()
			s.lastScan = collected
			s.scanEpoch++
			s.mu.Unlock()
			return
		}
	}

	var collected []*scan.Target
	collected = s.engine.Run(r.Context(), func(ev scan.Event) {
		if ev.Type == "target" && ev.Target != nil {
			collected = append(collected, ev.Target)
		}
	})
	s.mu.Lock()
	s.lastScan = collected
	s.scanEpoch++
	s.mu.Unlock()
	writeJSON(w, map[string]any{"targets": collected, "summary": scan.Summarize(collected)})
}

type cleanRequest struct {
	IDs           []string `json:"ids"`
	DangerConfirm bool     `json:"dangerConfirm"`
	DryRun        bool     `json:"dryRun"`
}

func (s *Server) handleClean(w http.ResponseWriter, r *http.Request) {
	var req cleanRequest
	body, err := io.ReadAll(io.LimitReader(r.Body, 1<<20))
	if err != nil || json.Unmarshal(body, &req) != nil || len(req.IDs) == 0 {
		http.Error(w, `{"error":"请求体应为 {"ids":["..."]}"}`, http.StatusBadRequest)
		return
	}

	s.mu.Lock()
	last := s.lastScan
	s.mu.Unlock()

	// Resolve targets against the last scan result.
	var targets []*scan.Target
	var unknown []string
	hasDangerous := false
	for _, id := range req.IDs {
		t := scan.FindTarget(last, id)
		if t == nil {
			unknown = append(unknown, id)
			continue
		}
		targets = append(targets, t)
		if scan.RiskOrder(t.Risk) >= scan.RiskOrder(scan.RiskDangerous) {
			hasDangerous = true
		}
	}
	if hasDangerous && !req.DangerConfirm {
		http.Error(w, `{"error":"包含危险项,需要 dangerConfirm 确认"}`, http.StatusBadRequest)
		return
	}

	sw, ok := startSSE(w)
	if !ok {
		// Non-streaming fallback: run synchronously.
		results := s.runClean(r.Context(), targets, req.DryRun, io.Discard)
		writeJSON(w, map[string]any{"results": results})
		return
	}

	if len(unknown) > 0 {
		sw.send(scan.Event{Type: "log", Message: "以下目标未在最近扫描中找到,已忽略: " + strings.Join(unknown, ", ") + "(请重新扫描)"})
	}

	results := runStreamed(sw, func(out io.Writer) []scan.CleanResult {
		return s.runClean(r.Context(), targets, req.DryRun, out)
	})
	var freed int64
	fails := 0
	for _, res := range results {
		if res.OK {
			freed += res.Freed
		} else {
			fails++
		}
	}
	sw.send(scan.Event{Type: "done", Message: fmt.Sprintf("清理完成: %d 项,释放约 %s,%d 项失败", len(results), scan.FormatSize(freed), fails), Summary: &scan.Summary{TotalSize: freed}})
}

// runStreamed runs fn in a goroutine, forwarding every line it writes as an
// SSE "log" event. A panic inside fn is reported as a log line instead of
// tearing down the process.
func runStreamed[T any](sw *sseWriter, fn func(out io.Writer) T) T {
	pr, pw := io.Pipe()
	done := make(chan T, 1)
	logDone := make(chan struct{})
	go func() {
		defer func() { _ = pw.Close() }()
		defer func() {
			if rec := recover(); rec != nil {
				fmt.Fprintf(pw, "[错误] 内部错误: %v\n", rec)
				var zero T
				done <- zero
			}
		}()
		done <- fn(pw)
	}()
	go func() {
		defer close(logDone)
		buf := make([]byte, 4096)
		var line []byte
		for {
			n, err := pr.Read(buf)
			if n > 0 {
				line = append(line, buf[:n]...)
				for {
					i := indexByte(line, '\n')
					if i < 0 {
						break
					}
					msg := strings.TrimSpace(string(line[:i]))
					line = line[i+1:]
					if msg != "" {
						sw.send(scan.Event{Type: "log", Message: msg})
					}
				}
			}
			if err != nil {
				break
			}
		}
	}()
	result := <-done
	// Wait for the log forwarder to drain the pipe before the caller writes
	// more events: ResponseWriter is not safe for concurrent writers.
	<-logDone
	return result
}

// --- migration endpoints ---

type migrationRequest struct {
	IDs        []string `json:"ids"`
	TargetRoot string   `json:"targetRoot"`
	Action     string   `json:"action"` // migrate (default) | revert
	DryRun     bool     `json:"dryRun"`
	Confirm    bool     `json:"confirm"`
}

// handleMigrationPlan discovers migratable caches. Default is SSE so large
// caches can be measured one by one; ?format=json waits for the full plan.
func (s *Server) handleMigrationPlan(w http.ResponseWriter, r *http.Request) {
	jsonMode := r.URL.Query().Get("format") == "json"
	var sw *sseWriter
	if !jsonMode {
		sw, _ = startSSE(w)
	}

	cands := s.migPlanner.Plan(r.Context(), func(msg string) {
		if sw != nil {
			sw.send(migrate.Event{Type: "progress", Message: msg})
		}
	}, func(c *migrate.Candidate) {
		if sw != nil {
			sw.send(migrate.Event{Type: "candidate", Candidate: c})
		}
	})
	summary := migrate.SummarizePlan(cands)
	stored := cloneCandidates(cands)
	s.mu.Lock()
	s.lastMigrations = stored
	s.mu.Unlock()

	if sw != nil {
		sw.send(migrate.Event{Type: "done", Summary: summary})
		return
	}
	writeJSON(w, map[string]any{"candidates": cloneCandidates(cands), "summary": summary})
}

// handleMigrationRun moves (or moves back) selected caches, streaming the
// engine log as SSE events.
func (s *Server) handleMigrationRun(w http.ResponseWriter, r *http.Request) {
	var req migrationRequest
	body, err := io.ReadAll(io.LimitReader(r.Body, 1<<20))
	if err != nil || json.Unmarshal(body, &req) != nil || len(req.IDs) == 0 {
		writeJSONStatus(w, http.StatusBadRequest, map[string]string{"error": `请求体应为 {"ids":["..."], ...}`})
		return
	}
	if req.Action == "" {
		req.Action = "migrate"
	}
	if req.Action != "migrate" && req.Action != "revert" {
		writeJSONStatus(w, http.StatusBadRequest, map[string]string{"error": "action 只能是 migrate 或 revert"})
		return
	}
	if req.Action == "migrate" && strings.TrimSpace(req.TargetRoot) == "" {
		writeJSONStatus(w, http.StatusBadRequest, map[string]string{"error": "迁移需要 targetRoot 目标目录"})
		return
	}
	if !req.DryRun && !req.Confirm {
		writeJSONStatus(w, http.StatusBadRequest, map[string]string{"error": "迁移会移动数据,需要 confirm 确认"})
		return
	}

	s.mu.Lock()
	last := append([]*migrate.Candidate(nil), s.lastMigrations...)
	s.mu.Unlock()

	var candidates []*migrate.Candidate
	var unknown []string
	for _, id := range req.IDs {
		found := false
		for _, c := range last {
			if c.ID == id {
				candidates = append(candidates, c)
				found = true
				break
			}
		}
		if !found {
			unknown = append(unknown, id)
		}
	}
	if len(candidates) == 0 {
		writeJSONStatus(w, http.StatusBadRequest, map[string]string{"error": "没有找到可迁移的目标,请先扫描" + unknownSuffix(unknown)})
		return
	}

	if !s.migMu.TryLock() {
		writeJSONStatus(w, http.StatusConflict, map[string]string{"error": "已有迁移任务在执行,请稍后再试"})
		return
	}
	defer s.migMu.Unlock()

	sw, ok := startSSE(w)
	if !ok {
		results := s.runMigrations(r.Context(), req, candidates, io.Discard)
		s.applyMigrationResults(req.Action, results)
		writeJSON(w, map[string]any{"results": results})
		return
	}
	if len(unknown) > 0 {
		sw.send(migrate.Event{Type: "log", Message: "以下目标未在最近扫描中找到,已忽略: " + strings.Join(unknown, ", ") + "(请重新扫描)"})
	}

	results := runStreamed(sw, func(out io.Writer) []migrate.Result {
		return s.runMigrations(r.Context(), req, candidates, out)
	})
	var moved int64
	fails := 0
	for i := range results {
		if results[i].OK {
			moved += results[i].Bytes
		} else {
			fails++
		}
		sw.send(migrate.Event{Type: "result", Result: &results[i]})
	}
	s.applyMigrationResults(req.Action, results)

	verb := "迁移"
	if req.Action == "revert" {
		verb = "迁回"
	}
	sw.send(migrate.Event{
		Type:    "done",
		Message: fmt.Sprintf("%s完成: %d 项成功,%d 项失败,共移动约 %s", verb, len(results)-fails, fails, scan.FormatSize(moved)),
		Summary: &migrate.Summary{Candidates: len(results), TotalSize: moved},
	})
}

func (s *Server) runMigrations(ctx context.Context, req migrationRequest, candidates []*migrate.Candidate, out io.Writer) []migrate.Result {
	if req.Action == "revert" {
		return s.migEngine.Revert(ctx, candidates, req.DryRun, out)
	}
	return s.migEngine.Migrate(ctx, migrate.MigrateRequest{
		Candidates: candidates,
		TargetRoot: req.TargetRoot,
		DryRun:     req.DryRun,
	}, out)
}

// applyMigrationResults keeps the cached plan in sync so the UI can offer
// the reverse action without a full rescan.
func (s *Server) applyMigrationResults(action string, results []migrate.Result) {
	if len(results) == 0 {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, c := range s.lastMigrations {
		for _, res := range results {
			if res.ID != c.ID || !res.OK {
				continue
			}
			if action == "revert" {
				c.Status = migrate.StatusReady
				c.MigratedTo = ""
				c.Recorded = false
				continue
			}
			c.Status = migrate.StatusMigrated
			c.MigratedTo = res.To
			c.Recorded = res.Recorded
		}
	}
}

func unknownSuffix(unknown []string) string {
	if len(unknown) == 0 {
		return ""
	}
	return " (" + strings.Join(unknown, ", ") + ")"
}

func indexByte(b []byte, c byte) int {
	for i := range b {
		if b[i] == c {
			return i
		}
	}
	return -1
}

func (s *Server) runClean(ctx context.Context, targets []*scan.Target, dry bool, out io.Writer) []scan.CleanResult {
	cleaner := scan.NewCleaner(s.env, out)
	var results []scan.CleanResult
	for _, t := range targets {
		if ctx.Err() != nil {
			break
		}
		res := cleaner.Clean(ctx, t, dry)
		results = append(results, res)
	}
	return results
}

// --- static files ---

var contentTypeByExt = map[string]string{
	".html":  "text/html; charset=utf-8",
	".js":    "text/javascript; charset=utf-8",
	".css":   "text/css; charset=utf-8",
	".svg":   "image/svg+xml",
	".png":   "image/png",
	".ico":   "image/x-icon",
	".woff2": "font/woff2",
}

func (s *Server) handleIndex(w http.ResponseWriter, r *http.Request) {
	data, err := fs.ReadFile(s.web, "index.html")
	if err != nil {
		http.Error(w, "index.html missing", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-cache")
	_, _ = w.Write(data)
}

func (s *Server) handleStatic(w http.ResponseWriter, r *http.Request) {
	name := strings.TrimPrefix(r.URL.Path, "/static/")
	if name == "" || strings.Contains(name, "..") {
		http.NotFound(w, r)
		return
	}
	data, err := fs.ReadFile(s.web, name)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	ext := name[strings.LastIndexByte(name, '.'):]
	if ct, ok := contentTypeByExt[ext]; ok {
		w.Header().Set("Content-Type", ct)
	}
	w.Header().Set("Cache-Control", "no-cache")
	_, _ = w.Write(data)
}

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	_ = json.NewEncoder(w).Encode(v)
}

func writeJSONStatus(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

// guardAPI protects the local API against cross-site requests and DNS
// rebinding. The UI is served by this same server, so a legitimate request
// always carries our own Host and, for mutations, a JSON body.
func (s *Server) guardAPI(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/api/") {
			if err := s.checkAPIRequest(r); err != nil {
				writeJSONStatus(w, http.StatusForbidden, map[string]string{"error": err.Error()})
				return
			}
		}
		next.ServeHTTP(w, r)
	})
}

func (s *Server) checkAPIRequest(r *http.Request) error {
	host := r.Host
	if h, _, err := net.SplitHostPort(host); err == nil {
		host = h
	}
	host = strings.Trim(host, "[]")
	if host == "" || !s.hostAllowed(host) {
		return fmt.Errorf("不允许通过主机 %q 访问 API", r.Host)
	}
	if origin := r.Header.Get("Origin"); origin != "" {
		u, err := url.Parse(origin)
		if err != nil || !strings.EqualFold(u.Host, r.Host) {
			return fmt.Errorf("拒绝跨站请求")
		}
	}
	if site := r.Header.Get("Sec-Fetch-Site"); site != "" && site != "same-origin" && site != "none" {
		return fmt.Errorf("拒绝跨站请求")
	}
	switch r.Method {
	case http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete:
		if ct := r.Header.Get("Content-Type"); !strings.HasPrefix(strings.ToLower(ct), "application/json") {
			return fmt.Errorf("请求体必须是 application/json")
		}
	}
	return nil
}

func (s *Server) hostAllowed(host string) bool {
	if strings.EqualFold(host, "localhost") {
		return true
	}
	if ip := net.ParseIP(host); ip != nil && ip.IsLoopback() {
		return true
	}
	if s.listenAddr != "" {
		if h, _, err := net.SplitHostPort(s.listenAddr); err == nil {
			h = strings.Trim(h, "[]")
			if h != "" && h != "0.0.0.0" && h != "::" && strings.EqualFold(h, host) {
				return true
			}
		}
	}
	for _, ip := range s.interfaceIPs() {
		if strings.EqualFold(ip, host) {
			return true
		}
	}
	if name, err := os.Hostname(); err == nil && strings.EqualFold(name, host) {
		return true
	}
	return false
}

func (s *Server) interfaceIPs() []string {
	s.localOnce.Do(func() {
		addrs, err := net.InterfaceAddrs()
		if err != nil {
			return
		}
		for _, a := range addrs {
			if ipnet, ok := a.(*net.IPNet); ok && ipnet.IP != nil {
				s.localIPs = append(s.localIPs, ipnet.IP.String())
			}
		}
	})
	return s.localIPs
}

// cloneCandidates copies the candidate values so a response being encoded
// cannot race with applyMigrationResults mutating the cached plan.
func cloneCandidates(cands []*migrate.Candidate) []*migrate.Candidate {
	out := make([]*migrate.Candidate, 0, len(cands))
	for _, c := range cands {
		if c == nil {
			continue
		}
		cp := *c
		out = append(out, &cp)
	}
	return out
}

func logRequests(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		next.ServeHTTP(w, r)
	})
}
