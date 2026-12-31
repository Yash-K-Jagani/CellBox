package api

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httputil"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"cellbox/internal/audit"
	"cellbox/internal/auth"
	"cellbox/internal/browser"
	"cellbox/internal/cluster"
	"cellbox/internal/collab"
	"cellbox/internal/eval"
	"cellbox/internal/events"
	"cellbox/internal/interpreter"
	"cellbox/internal/kernel"
	"cellbox/internal/metering"
	"cellbox/internal/otel"
	"cellbox/internal/pkgcache"
	"cellbox/internal/policy"
	"cellbox/internal/pool"
	"cellbox/internal/proxy"
	"cellbox/internal/recorder"
	"cellbox/internal/sandbox"
	"cellbox/internal/schedule"
	"cellbox/internal/snapshot"
	"cellbox/internal/store"
	"cellbox/internal/ui"
	"cellbox/internal/vault"
	"cellbox/internal/volume"
	"cellbox/internal/workflow"
)

// Server exposes CellBox over HTTP/JSON, SSE, and the embedded Web Dashboard.
type Server struct {
	mgr    *sandbox.Manager
	pool   *pool.Pool
	runner *interpreter.Runner
	snaps     *snapshot.Manager
	templates *snapshot.TemplateStore
	volumes   *volume.Manager
	vault     *vault.Store
	pkgcache  *pkgcache.Store
	recorder  *recorder.Recorder
	browser   *browser.Controller
	collab    *collab.Coordinator
	kernel    *kernel.Manager
	eval      *eval.Runner
	workflows *workflow.Runner
	schedules *schedule.Manager
	cluster         *cluster.Registry
	router          *cluster.Router
	clusterSchedule bool
	webhooks        *events.Bus
	metering        *metering.Ledger
	audit           *audit.Logger
	proxy           *proxy.AllowlistProxy
	mcp             http.Handler
	auth            *auth.KeyStore
	mux             *http.ServeMux
	rateLimitRPM    int
	rateMu          sync.Mutex
	rateBuckets     map[string]*rateWindow
	traceSeq        atomic.Uint64
	traces          *otel.Recorder
	stateStore      *store.Store
	execHist        [5]atomic.Int64 // <=10ms, <=50ms, <=250ms, <=1000ms, +Inf
	execSumMS       atomic.Int64
	codeHist        [5]atomic.Int64
	codeSumMS       atomic.Int64
	artMu           sync.RWMutex
	artifacts       map[string][]artifactEntry
}

type artifactEntry struct {
	ID        string    `json:"id"`
	SandboxID string    `json:"sandbox_id"`
	Path      string    `json:"path"`
	SHA256    string    `json:"sha256"`
	SizeBytes int       `json:"size_bytes"`
	CreatedAt time.Time `json:"created_at"`
	data      []byte
}

type rateWindow struct {
	windowStart time.Time
	count       int
}

// NewServer creates an HTTP API server wired to the CellBox subsystems.
func NewServer(mgr *sandbox.Manager, p *pool.Pool, runner *interpreter.Runner, snaps *snapshot.Manager) *Server {
	s := &Server{
		mgr:             mgr,
		pool:            p,
		runner:          runner,
		snaps:           snaps,
		templates:       snapshot.NewTemplateStore(snaps),
		volumes:         volume.NewManager(""),
		vault:           vault.NewStore(),
		pkgcache:        pkgcache.NewStore(""),
		recorder:        recorder.NewRecorder(),
		browser:         browser.NewController(),
		collab:          collab.NewCoordinator(),
		kernel:          kernel.NewManager(mgr),
		eval:            eval.NewRunner(mgr),
		workflows:       workflow.NewRunner(mgr, runner),
		schedules:       schedule.NewManager(mgr, runner),
		cluster:         cluster.NewRegistry(),
		router:          cluster.NewRouter(),
		webhooks:        events.NewBus(),
		metering:        metering.NewLedger(),
		audit:           audit.NewLogger(500),
		auth:            auth.NewKeyStore(),
		mux:             http.NewServeMux(),
		rateBuckets:     make(map[string]*rateWindow),
		traces:          otel.NewRecorder(500),
		artifacts:       make(map[string][]artifactEntry),
	}
	s.routes()
	return s
}

// SetAPIKey enables Bearer token authentication on /v1/* endpoints.
func (s *Server) SetAPIKey(key string) {
	s.auth.SetLegacyAdminToken(key)
}

// KeyStore returns the RBAC API key store.
func (s *Server) KeyStore() *auth.KeyStore {
	return s.auth
}

// SetAuditLogger replaces the default audit logger.
func (s *Server) SetAuditLogger(l *audit.Logger) {
	if l != nil {
		s.audit = l
	}
}

// SetProxy attaches the egress proxy for live stats reporting.
func (s *Server) SetProxy(p *proxy.AllowlistProxy) {
	s.proxy = p
}

// SetMCPHandler mounts a Streamable HTTP MCP handler at POST /mcp.
func (s *Server) SetMCPHandler(h http.Handler) {
	s.mcp = h
}

// SetClusterSchedule enables automatic placement of new sandboxes onto registered cluster workers.
func (s *Server) SetClusterSchedule(enabled bool) {
	s.clusterSchedule = enabled
}

type ctxKey string

const ctxKeyAuth ctxKey = "cellbox_auth"

func (s *Server) SetRateLimit(requestsPerMin int) {
	s.rateMu.Lock()
	s.rateLimitRPM = requestsPerMin
	s.rateMu.Unlock()
}

// StartScheduler starts the background recurring job loop.
func (s *Server) StartScheduler(ctx context.Context) {
	s.schedules.Start(ctx, time.Second)
}

// EnablePersistence loads control-plane state from path and enables SaveState().
func (s *Server) EnablePersistence(path string) error {
	if path == "" {
		return nil
	}
	st := store.New(path)
	loaded, err := st.Load()
	if err != nil {
		return err
	}
	s.stateStore = st
	if loaded.Policy != nil {
		if eng, pErr := policy.NewEngine(*loaded.Policy); pErr == nil {
			s.mgr.SetPolicy(eng)
		}
	}
	for _, ev := range loaded.AuditEvents {
		s.audit.Record(ev)
	}
	for _, v := range loaded.Volumes {
		_, _ = s.volumes.Create(v.Name)
	}
	return nil
}

// SaveState persists current policy, volumes, and audit events to disk if configured.
func (s *Server) SaveState() error {
	if s.stateStore == nil {
		return nil
	}
	var pol *policy.Policy
	if eng := s.mgr.Policy(); eng != nil {
		p := eng.Policy()
		pol = &p
	}
	return s.stateStore.Save(store.State{
		AuditEvents: s.audit.Recent(500),
		Volumes:     s.volumes.List(),
		Policy:      pol,
	})
}

func (s *Server) handleSaveState(w http.ResponseWriter, r *http.Request) {
	if s.stateStore == nil {
		writeJSON(w, http.StatusOK, map[string]string{"status": "no_store_configured"})
		return
	}
	if err := s.SaveState(); err != nil {
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "saved"})
}

func (s *Server) handleExportTar(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	path := r.URL.Query().Get("path")
	if path == "" {
		path = sandbox.DefaultWorkspaceDir
	}
	rc, err := s.mgr.ExportTar(r.Context(), id, path)
	if err != nil {
		writeMappedError(w, err)
		return
	}
	defer rc.Close()
	w.Header().Set("Content-Type", "application/x-tar")
	w.Header().Set("Content-Disposition", fmt.Sprintf("attachment; filename=%q", id+"-workspace.tar"))
	w.WriteHeader(http.StatusOK)
	_, _ = io.Copy(w, rc)
}

func (s *Server) handleImportTar(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	path := r.URL.Query().Get("path")
	if path == "" {
		path = "/"
	}
	if err := s.mgr.ImportTar(r.Context(), id, path, io.LimitReader(r.Body, 128*1024*1024)); err != nil {
		writeMappedError(w, err)
		return
	}
	s.audit.Record(audit.Event{Action: "workspace.import", SandboxID: id, Detail: path, Status: "ok"})
	writeJSON(w, http.StatusOK, map[string]string{"status": "imported", "path": path})
}

func (s *Server) allowRate(tenant string) bool {
	s.rateMu.Lock()
	defer s.rateMu.Unlock()
	if s.rateLimitRPM <= 0 {
		return true
	}
	now := time.Now()
	rw, ok := s.rateBuckets[tenant]
	if !ok || now.Sub(rw.windowStart) >= time.Minute {
		s.rateBuckets[tenant] = &rateWindow{windowStart: now, count: 1}
		return true
	}
	if rw.count >= s.rateLimitRPM {
		return false
	}
	rw.count++
	return true
}

func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	reqStart := time.Now()
	traceID, parentSpanID, spanID, traceparent := otel.ParseOrCreateTraceparent(r.Header.Get("traceparent"))
	if custom := r.Header.Get("X-CellBox-Trace-ID"); custom != "" {
		traceID = custom
	}
	w.Header().Set("X-CellBox-Trace-ID", traceID)
	w.Header().Set("traceparent", traceparent)
	defer func() {
		if strings.HasPrefix(r.URL.Path, "/v1/") {
			s.traces.Record(otel.Span{
				TraceID:    traceID,
				SpanID:     spanID,
				ParentID:   parentSpanID,
				Name:       r.Method + " " + r.URL.Path,
				Status:     200,
				StartTime:  reqStart,
				DurationMS: time.Since(reqStart).Milliseconds(),
			})
		}
	}()

	tenant := "default"
	if s.auth.Enabled() && strings.HasPrefix(r.URL.Path, "/v1/") {
		sk, err := s.auth.Authenticate(r.Header.Get("Authorization"))
		if err != nil {
			writeError(w, http.StatusUnauthorized, err)
			return
		}
		if err := auth.Authorize(sk, r.Method, r.URL.Path); err != nil {
			writeError(w, http.StatusForbidden, err)
			return
		}
		if sk.TenantID != "" {
			tenant = sk.TenantID
		}
		r = r.WithContext(context.WithValue(r.Context(), ctxKeyAuth, sk))
	}
	if strings.HasPrefix(r.URL.Path, "/v1/") && !s.allowRate(tenant) {
		writeError(w, http.StatusTooManyRequests, errors.New("tenant rate limit exceeded"))
		return
	}
	// Sticky reverse-proxy for sandboxes hosted on remote cluster workers.
	if strings.HasPrefix(r.URL.Path, "/v1/sandboxes/") {
		rest := strings.TrimPrefix(r.URL.Path, "/v1/sandboxes/")
		sbID, suffix, _ := strings.Cut(rest, "/")
		if sbID != "" {
			if workerAddr, ok := s.router.Lookup(sbID); ok {
				if r.Method == http.MethodDelete && suffix == "" {
					s.metering.RecordSandboxDestroyed(sbID)
					s.router.Unbind(sbID)
				} else if r.Method == http.MethodPost && (suffix == "exec" || suffix == "exec/stream" || suffix == "kernel/exec") {
					s.metering.RecordExec(sbID, 0)
				}
				cluster.ProxyRequest(w, r, workerAddr)
				return
			}
		}
	}
	s.mux.ServeHTTP(w, r)
}

func (s *Server) routes() {
	s.mux.Handle("GET /", ui.Handler())
	s.mux.HandleFunc("GET /healthz", s.handleHealth)
	s.mux.HandleFunc("GET /openapi.json", s.handleOpenAPI)
	s.mux.HandleFunc("GET /metrics", s.handleMetrics)
	s.mux.HandleFunc("GET /v1/proxy/ca.crt", s.handleProxyCA)
	s.mux.HandleFunc("GET /v1/proxy/egress", s.handleProxyEgress)
	s.mux.HandleFunc("GET /v1/specs", s.handleListSpecs)
	s.mux.HandleFunc("GET /v1/languages", s.handleListLanguages)
	s.mux.HandleFunc("GET /v1/policy", s.handleGetPolicy)
	s.mux.HandleFunc("PUT /v1/policy", s.handleSetPolicy)
	s.mux.HandleFunc("GET /v1/stats", s.handleStats)
	s.mux.HandleFunc("GET /v1/traces", s.handleTraces)
	s.mux.HandleFunc("GET /v1/events/ws", s.handleEventsWS)
	s.mux.HandleFunc("POST /v1/state/save", s.handleSaveState)
	s.mux.HandleFunc("GET /v1/audit", s.handleAudit)
	s.mux.HandleFunc("GET /v1/audit/verify", s.handleAuditVerify)
	s.mux.HandleFunc("GET /v1/audit/export", s.handleAuditExport)
	s.mux.HandleFunc("POST /v1/sandboxes", s.handleCreateSandbox)
	s.mux.HandleFunc("GET /v1/sandboxes", s.handleListSandboxes)
	s.mux.HandleFunc("GET /v1/sandboxes/summary", s.handleSandboxesSummary)
	s.mux.HandleFunc("GET /v1/sandboxes/logs/ws", s.handleSandboxLogsWS)
	s.mux.HandleFunc("POST /v1/sandboxes/batch", s.handleBatchSandboxes)
	s.mux.HandleFunc("GET /v1/sandboxes/{id}", s.handleGetSandbox)
	s.mux.HandleFunc("GET /v1/sandboxes/{id}/stats", s.handleSandboxStats)
	s.mux.HandleFunc("GET /v1/sandboxes/{id}/recording", s.handleGetRecording)
	s.mux.HandleFunc("POST /v1/sandboxes/{id}/replay/{seq}/fork", s.handleForkAtFrame)
	s.mux.HandleFunc("POST /v1/sandboxes/{id}/pause", s.handlePauseSandbox)
	s.mux.HandleFunc("POST /v1/sandboxes/{id}/unpause", s.handleUnpauseSandbox)
	s.mux.HandleFunc("DELETE /v1/sandboxes/{id}", s.handleDestroySandbox)
	s.mux.HandleFunc("POST /v1/sandboxes/{id}/exec", s.handleExec)
	s.mux.HandleFunc("POST /v1/sandboxes/{id}/exec/stream", s.handleExecStream)
	s.mux.HandleFunc("GET /v1/sandboxes/{id}/tty", s.handleTTY)
	s.mux.HandleFunc("POST /v1/sandboxes/{id}/files", s.handleWriteFile)
	s.mux.HandleFunc("POST /v1/sandboxes/{id}/files/batch", s.handleBatchWriteFiles)
	s.mux.HandleFunc("GET /v1/sandboxes/{id}/files", s.handleReadOrListFile)
	s.mux.HandleFunc("GET /v1/sandboxes/{id}/export", s.handleExportTar)
	s.mux.HandleFunc("POST /v1/sandboxes/{id}/import", s.handleImportTar)
	s.mux.HandleFunc("POST /v1/sandboxes/{id}/snapshots", s.handleCreateSnapshot)
	s.mux.HandleFunc("GET /v1/sandboxes/{id}/snapshots", s.handleListSnapshots)
	s.mux.HandleFunc("POST /v1/sandboxes/{id}/snapshots/{snapId}/restore", s.handleRestoreSnapshot)
	s.mux.HandleFunc("POST /v1/sandboxes/{id}/fork", s.handleForkSandbox)
	s.mux.HandleFunc("GET /v1/sandboxes/{id}/git/status", s.handleGitStatus)
	s.mux.HandleFunc("GET /v1/sandboxes/{id}/git/diff", s.handleGitDiff)
	s.mux.HandleFunc("POST /v1/sandboxes/{id}/git/apply", s.handleGitApply)
	s.mux.HandleFunc("POST /v1/sandboxes/{id}/git/clone", s.handleGitClone)
	s.mux.HandleFunc("POST /v1/sandboxes/{id}/kernel/exec", s.handleKernelExec)
	s.mux.HandleFunc("POST /v1/sandboxes/{id}/browser", s.handleBrowserAction)
	s.mux.HandleFunc("POST /v1/sandboxes/{id}/desktop", s.handleDesktopAction)
	s.mux.HandleFunc("POST /v1/sandboxes/{id}/test", s.handleSandboxTest)
	s.mux.HandleFunc("POST /v1/sandboxes/{id}/locks", s.handleAcquireLock)
	s.mux.HandleFunc("DELETE /v1/sandboxes/{id}/locks", s.handleReleaseLock)
	s.mux.HandleFunc("GET /v1/sandboxes/{id}/memory", s.handleGetMemory)
	s.mux.HandleFunc("POST /v1/sandboxes/{id}/memory", s.handleSetMemory)
	s.mux.HandleFunc("POST /v1/sandboxes/{id}/artifacts", s.handleCaptureArtifact)
	s.mux.HandleFunc("GET /v1/sandboxes/{id}/artifacts", s.handleListArtifacts)
	for _, method := range []string{"GET", "POST", "PUT", "PATCH", "DELETE"} {
		s.mux.HandleFunc(method+" /v1/sandboxes/{id}/preview/{port}", s.handlePreviewProxy)
		s.mux.HandleFunc(method+" /v1/sandboxes/{id}/preview/{port}/{rest...}", s.handlePreviewProxy)
	}
	s.mux.HandleFunc("POST /v1/code/run", s.handleRunCode)
	s.mux.HandleFunc("POST /v1/eval", s.handleEval)
	s.mux.HandleFunc("POST /v1/eval/builtin", s.handleEvalBuiltin)
	s.mux.HandleFunc("POST /v1/workflows", s.handleRunWorkflow)
	s.mux.HandleFunc("POST /v1/schedules", s.handleCreateSchedule)
	s.mux.HandleFunc("GET /v1/schedules", s.handleListSchedules)
	s.mux.HandleFunc("POST /v1/schedules/{id}/trigger", s.handleTriggerSchedule)
	s.mux.HandleFunc("DELETE /v1/schedules/{id}", s.handleDeleteSchedule)
	s.mux.HandleFunc("POST /v1/templates", s.handleSaveTemplate)
	s.mux.HandleFunc("GET /v1/templates", s.handleListTemplates)
	s.mux.HandleFunc("POST /v1/volumes", s.handleCreateVolume)
	s.mux.HandleFunc("GET /v1/volumes", s.handleListVolumes)
	s.mux.HandleFunc("POST /v1/volumes/{id}/sync", s.handleSyncVolume)
	s.mux.HandleFunc("POST /v1/volumes/{id}/snapshots", s.handleCreateVolumeSnapshot)
	s.mux.HandleFunc("GET /v1/volumes/{id}/snapshots", s.handleListVolumeSnapshots)
	s.mux.HandleFunc("POST /v1/volumes/{id}/restore", s.handleRestoreVolumeSnapshot)
	s.mux.HandleFunc("DELETE /v1/volumes/{id}", s.handleDeleteVolume)
	s.mux.HandleFunc("POST /v1/secrets", s.handleSetSecret)
	s.mux.HandleFunc("GET /v1/secrets", s.handleListSecrets)
	s.mux.HandleFunc("DELETE /v1/secrets/{name}", s.handleDeleteSecret)
	s.mux.HandleFunc("GET /v1/pkgcache/stats", s.handlePkgCacheStats)
	s.mux.HandleFunc("POST /v1/pkgcache/gc", s.handlePkgCacheGC)
	s.mux.HandleFunc("GET /v1/pkgcache/proxy/{ecosystem}/{key...}", s.handlePkgCacheProxy)
	s.mux.HandleFunc("POST /v1/snapshots/gc", s.handleSnapshotsGC)
	s.mux.HandleFunc("PUT /v1/pkgcache/{ecosystem}/{key}", s.handlePkgCachePut)
	s.mux.HandleFunc("GET /v1/pkgcache/{ecosystem}/{key}", s.handlePkgCacheGet)
	s.mux.HandleFunc("POST /v1/webhooks", s.handleCreateWebhook)
	s.mux.HandleFunc("GET /v1/webhooks", s.handleListWebhooks)
	s.mux.HandleFunc("GET /v1/webhooks/dlq", s.handleWebhookDLQ)
	s.mux.HandleFunc("DELETE /v1/webhooks/{id}", s.handleDeleteWebhook)
	s.mux.HandleFunc("POST /v1/auth/keys", s.handleCreateAPIKey)
	s.mux.HandleFunc("GET /v1/auth/keys", s.handleListAPIKeys)
	s.mux.HandleFunc("DELETE /v1/auth/keys/{id}", s.handleRevokeAPIKey)
	s.mux.HandleFunc("POST /v1/cluster/workers", s.handleRegisterWorker)
	s.mux.HandleFunc("GET /v1/cluster/workers", s.handleListWorkers)
	s.mux.HandleFunc("POST /v1/cluster/workers/{id}/heartbeat", s.handleWorkerHeartbeat)
	s.mux.HandleFunc("POST /v1/cluster/evict", s.handleClusterEvict)
	s.mux.HandleFunc("POST /v1/cluster/migrate", s.handleClusterMigrate)
	s.mux.HandleFunc("POST /v1/cluster/drain", s.handleClusterDrain)
	s.mux.HandleFunc("GET /v1/cluster/summary", s.handleClusterSummary)
	s.mux.HandleFunc("GET /v1/cluster/autoscale", s.handleClusterAutoscale)
	s.mux.HandleFunc("POST /v1/cluster/fanout", s.handleClusterFanout)
	s.mux.HandleFunc("GET /v1/cluster/sandboxes", s.handleClusterListSandboxes)
	s.mux.HandleFunc("DELETE /v1/cluster/sandboxes", s.handleClusterDestroyAll)
	s.mux.HandleFunc("GET /v1/usage", s.handleListUsage)
	s.mux.HandleFunc("GET /v1/usage/{tenantId}", s.handleGetUsage)
	s.mux.HandleFunc("GET /v1/usage/{tenantId}/export", s.handleExportUsage)
	s.mux.HandleFunc("PUT /v1/usage/{tenantId}/budget", s.handleSetBudget)
	s.mux.HandleFunc("POST /mcp", s.handleMCP)
}

func (s *Server) handleMCP(w http.ResponseWriter, r *http.Request) {
	if s.mcp == nil {
		http.Error(w, "MCP HTTP endpoint not configured", http.StatusNotFound)
		return
	}
	s.mcp.ServeHTTP(w, r)
}

func (s *Server) handleHealth(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{
		"status": "ok",
		"driver": s.mgr.Driver().Name(),
	})
}

func recordHist(hist *[5]atomic.Int64, sum *atomic.Int64, ms int64) {
	sum.Add(ms)
	hist[4].Add(1)
	if ms <= 1000 {
		hist[3].Add(1)
	}
	if ms <= 250 {
		hist[2].Add(1)
	}
	if ms <= 50 {
		hist[1].Add(1)
	}
	if ms <= 10 {
		hist[0].Add(1)
	}
}

func writePromHist(w http.ResponseWriter, name string, hist *[5]atomic.Int64, sum *atomic.Int64) {
	bounds := []string{"10", "50", "250", "1000", "+Inf"}
	_, _ = fmt.Fprintf(w, "# TYPE %s histogram\n", name)
	for i, le := range bounds {
		_, _ = fmt.Fprintf(w, "%s_bucket{le=%q} %d\n", name, le, hist[i].Load())
	}
	_, _ = fmt.Fprintf(w, "%s_sum %d\n%s_count %d\n", name, sum.Load(), name, hist[4].Load())
}

func (s *Server) handleMetrics(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "text/plain; version=0.0.4")
	list := s.mgr.List()
	var totalMem int64
	var totalCPU float64
	for _, sb := range list {
		totalMem += sb.Config.Limits.MemoryMB
		totalCPU += sb.Config.Limits.CPUs
	}
	_, _ = fmt.Fprintf(w, "# TYPE cellbox_active_sandboxes gauge\ncellbox_active_sandboxes %d\n", len(list))
	_, _ = fmt.Fprintf(w, "# TYPE cellbox_fleet_memory_mb gauge\ncellbox_fleet_memory_mb %d\n", totalMem)
	_, _ = fmt.Fprintf(w, "# TYPE cellbox_fleet_cpus gauge\ncellbox_fleet_cpus %.2f\n", totalCPU)
	writePromHist(w, "cellbox_exec_duration_ms", &s.execHist, &s.execSumMS)
	writePromHist(w, "cellbox_code_run_duration_ms", &s.codeHist, &s.codeSumMS)
	if s.pool != nil {
		ps := s.pool.Stats()
		_, _ = fmt.Fprintf(w, "# TYPE cellbox_pool_warm_hits_total counter\ncellbox_pool_warm_hits_total %d\n", ps.WarmHits)
		_, _ = fmt.Fprintf(w, "# TYPE cellbox_pool_cold_starts_total counter\ncellbox_pool_cold_starts_total %d\n", ps.ColdStarts)
	}
	if s.proxy != nil {
		px := s.proxy.Stats()
		_, _ = fmt.Fprintf(w, "# TYPE cellbox_proxy_allowed_total counter\ncellbox_proxy_allowed_total %d\n", px.Allowed)
		_, _ = fmt.Fprintf(w, "# TYPE cellbox_proxy_denied_total counter\ncellbox_proxy_denied_total %d\n", px.Denied)
	}
}

func (s *Server) handleProxyCA(w http.ResponseWriter, r *http.Request) {
	if s.proxy == nil || len(s.proxy.CACertPEM()) == 0 {
		http.Error(w, "proxy CA not enabled", http.StatusNotFound)
		return
	}
	w.Header().Set("Content-Type", "application/x-pem-file")
	_, _ = w.Write(s.proxy.CACertPEM())
}

func (s *Server) handleProxyEgress(w http.ResponseWriter, r *http.Request) {
	if s.proxy == nil {
		writeJSON(w, http.StatusOK, map[string]any{"entries": []any{}})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"entries": s.proxy.RecentEgress(100)})
}

func (s *Server) handleListSpecs(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{
		"specs": sandbox.ListSpecs(),
	})
}

func (s *Server) handleListLanguages(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{
		"languages": interpreter.SupportedLanguages(),
	})
}

func (s *Server) handleGetPolicy(w http.ResponseWriter, r *http.Request) {
	eng := s.mgr.Policy()
	if eng == nil {
		writeJSON(w, http.StatusOK, policy.Policy{})
		return
	}
	writeJSON(w, http.StatusOK, eng.Policy())
}

func (s *Server) handleSetPolicy(w http.ResponseWriter, r *http.Request) {
	var p policy.Policy
	if err := json.NewDecoder(r.Body).Decode(&p); err != nil {
		writeError(w, http.StatusBadRequest, err)
		return
	}
	eng := s.mgr.Policy()
	if eng == nil {
		var err error
		eng, err = policy.NewEngine(p)
		if err != nil {
			writeError(w, http.StatusBadRequest, err)
			return
		}
		s.mgr.SetPolicy(eng)
	} else if err := eng.SetPolicy(p); err != nil {
		writeError(w, http.StatusBadRequest, err)
		return
	}
	s.audit.Record(audit.Event{Action: "policy.update", Status: "ok"})
	writeJSON(w, http.StatusOK, eng.Policy())
}

func (s *Server) handleStats(w http.ResponseWriter, r *http.Request) {
	resp := map[string]any{
		"driver":           s.mgr.Driver().Name(),
		"active_sandboxes": len(s.mgr.List()),
	}
	if s.pool != nil {
		resp["pool"] = s.pool.Stats()
	}
	if s.proxy != nil {
		resp["proxy"] = s.proxy.Stats()
	}
	writeJSON(w, http.StatusOK, resp)
}

func (s *Server) handleAudit(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{
		"events": s.audit.Recent(100),
	})
}

func (s *Server) handleAuditVerify(w http.ResponseWriter, r *http.Request) {
	valid, count := s.audit.VerifyChain()
	writeJSON(w, http.StatusOK, map[string]any{"valid": valid, "events_checked": count})
}

func (s *Server) handleTraces(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{"spans": s.traces.Recent(100)})
}

func (s *Server) handleAuditExport(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/x-ndjson")
	w.Header().Set("Content-Disposition", `attachment; filename="cellbox-audit.ndjson"`)
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write([]byte(s.audit.ExportNDJSON()))
}

func (s *Server) handleCreateSandbox(w http.ResponseWriter, r *http.Request) {
	var bodyBytes []byte
	var cfg sandbox.SandboxConfig
	if r.Body != nil && r.ContentLength != 0 {
		var err error
		bodyBytes, err = io.ReadAll(r.Body)
		if err != nil {
			writeError(w, http.StatusBadRequest, err)
			return
		}
		if len(bodyBytes) > 0 {
			if err := json.Unmarshal(bodyBytes, &cfg); err != nil {
				writeError(w, http.StatusBadRequest, err)
				return
			}
		}
	}

	if sk, ok := r.Context().Value(ctxKeyAuth).(auth.ScopedKey); ok {
		cfg.TenantID = sk.TenantID
		if sk.MaxSandboxes > 0 {
			tenantCount := 0
			for _, existing := range s.mgr.List() {
				if existing.TenantID == sk.TenantID {
					tenantCount++
				}
			}
			if tenantCount >= sk.MaxSandboxes {
				writeError(w, http.StatusTooManyRequests, fmt.Errorf("tenant %q reached max_sandboxes (%d)", sk.TenantID, sk.MaxSandboxes))
				return
			}
		}
	}
	if err := s.metering.CheckBudget(cfg.TenantID); err != nil {
		writeError(w, http.StatusPaymentRequired, err)
		return
	}

	if s.clusterSchedule {
		if worker, ok := s.cluster.LeastLoadedMatching(2*time.Minute, cfg.Region, cfg.Tags); ok {
			if s.forwardCreateToWorker(w, r, worker, cfg.TenantID, bodyBytes) {
				return
			}
		}
	}

	if cfg.Volume != "" && cfg.WorkspaceHostPath == "" {
		vol, vErr := s.volumes.Get(cfg.Volume)
		if vErr != nil {
			writeMappedError(w, vErr)
			return
		}
		cfg.WorkspaceHostPath = vol.HostPath
	}
	if len(cfg.Secrets) > 0 {
		if cfg.Env == nil {
			cfg.Env = make(map[string]string, len(cfg.Secrets))
		}
		for _, secName := range cfg.Secrets {
			val, sErr := s.vault.Get(secName)
			if sErr != nil {
				writeMappedError(w, sErr)
				return
			}
			cfg.Env[secName] = val
		}
	}

	start := time.Now()
	var sb *sandbox.Sandbox
	var err error
	if s.pool != nil {
		sb, err = s.pool.Acquire(r.Context(), cfg)
	} else {
		sb, err = s.mgr.Create(r.Context(), cfg)
	}
	if err != nil {
		s.audit.Record(audit.Event{Action: "sandbox.create", Detail: err.Error(), Status: "error", DurationMS: time.Since(start).Milliseconds()})
		writeMappedError(w, err)
		return
	}
	if cfg.Template != "" {
		if tErr := s.templates.Apply(r.Context(), sb.ID, cfg.Template); tErr != nil {
			_ = s.mgr.Destroy(r.Context(), sb.ID)
			writeMappedError(w, tErr)
			return
		}
	}
	s.audit.Record(audit.Event{Action: "sandbox.create", SandboxID: sb.ID, Detail: sb.Profile, Status: "ok", DurationMS: time.Since(start).Milliseconds()})
	s.metering.RecordSandboxCreated(sb.TenantID, sb.ID)
	s.webhooks.Emit("sandbox.created", sb.ID, map[string]string{"profile": sb.Profile})
	writeJSON(w, http.StatusCreated, sb)
}

func (s *Server) forwardCreateToWorker(w http.ResponseWriter, r *http.Request, worker cluster.WorkerNode, tenantID string, bodyBytes []byte) bool {
	if len(bodyBytes) == 0 {
		bodyBytes = []byte("{}")
	}
	targetURL := strings.TrimRight(worker.Addr, "/") + "/v1/sandboxes"
	req, err := http.NewRequestWithContext(r.Context(), http.MethodPost, targetURL, bytes.NewReader(bodyBytes))
	if err != nil {
		return false
	}
	req.Header.Set("Content-Type", "application/json")
	if auth := r.Header.Get("Authorization"); auth != "" {
		req.Header.Set("Authorization", auth)
	}
	resp, err := (&http.Client{Timeout: 30 * time.Second}).Do(req)
	if err != nil {
		return false
	}
	defer resp.Body.Close()

	respBytes, err := io.ReadAll(resp.Body)
	if err != nil {
		return false
	}
	if resp.StatusCode == http.StatusCreated {
		var sb sandbox.Sandbox
		if err := json.Unmarshal(respBytes, &sb); err == nil && sb.ID != "" {
			s.router.Bind(sb.ID, worker.Addr)
			s.cluster.AdjustActive(worker.ID, 1)
			s.metering.RecordSandboxCreated(tenantID, sb.ID)
		}
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(resp.StatusCode)
	_, _ = w.Write(respBytes)
	return true
}

func (s *Server) handleListSandboxes(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{
		"sandboxes": s.mgr.List(),
	})
}

func (s *Server) handleSandboxesSummary(w http.ResponseWriter, r *http.Request) {
	list := s.mgr.List()
	bySpec := make(map[string]int)
	byProfile := make(map[string]int)
	var running, paused int
	var totalMem int64
	var totalCPUs float64

	type fleetItem struct {
		ID              string    `json:"id"`
		Spec            string    `json:"spec,omitempty"`
		Profile         string    `json:"profile,omitempty"`
		Status          string    `json:"status"`
		Image           string    `json:"image"`
		MemoryMB        int64     `json:"memory_mb"`
		CPUs            float64   `json:"cpus"`
		TTLRemainingSec int64     `json:"ttl_remaining_sec"`
		RecordedFrames  int       `json:"recorded_frames"`
		Tags            []string  `json:"tags,omitempty"`
		CreatedAt       time.Time `json:"created_at"`
	}
	items := make([]fleetItem, 0, len(list))
	now := time.Now()
	for _, sb := range list {
		if sb.Status == "paused" {
			paused++
		} else {
			running++
		}
		if sb.Config.Spec != "" {
			bySpec[sb.Config.Spec]++
		}
		if sb.Profile != "" {
			byProfile[sb.Profile]++
		}
		totalMem += sb.Config.Limits.MemoryMB
		totalCPUs += sb.Config.Limits.CPUs
		var ttlRem int64
		if !sb.ExpiresAt.IsZero() {
			ttlRem = int64(sb.ExpiresAt.Sub(now).Seconds())
			if ttlRem < 0 {
				ttlRem = 0
			}
		}
		items = append(items, fleetItem{
			ID:              sb.ID,
			Spec:            sb.Config.Spec,
			Profile:         sb.Profile,
			Status:          sb.Status,
			Image:           sb.Image,
			MemoryMB:        sb.Config.Limits.MemoryMB,
			CPUs:            sb.Config.Limits.CPUs,
			TTLRemainingSec: ttlRem,
			RecordedFrames:  len(s.recorder.Get(sb.ID)),
			Tags:            sb.Config.Tags,
			CreatedAt:       sb.CreatedAt,
		})
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"driver":          s.mgr.Driver().Name(),
		"total":           len(list),
		"running":         running,
		"paused":          paused,
		"total_memory_mb": totalMem,
		"total_cpus":      totalCPUs,
		"by_spec":         bySpec,
		"by_profile":      byProfile,
		"sandboxes":       items,
	})
}

func (s *Server) handleBatchSandboxes(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Action  string                  `json:"action"` // create, exec, destroy
		Count   int                     `json:"count"`
		Config  sandbox.SandboxConfig   `json:"config"`
		Configs []sandbox.SandboxConfig `json:"configs"`
		IDs     []string                `json:"ids"`
		All     bool                    `json:"all"`
		Shell   string                  `json:"shell"`
		Cmd     []string                `json:"cmd"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, err)
		return
	}

	switch strings.ToLower(strings.TrimSpace(req.Action)) {
	case "create":
		cfgs := req.Configs
		if len(cfgs) == 0 {
			n := req.Count
			if n <= 0 {
				n = 1
			}
			if n > 32 {
				n = 32
			}
			cfgs = make([]sandbox.SandboxConfig, n)
			for i := range cfgs {
				cfgs[i] = req.Config
			}
		}
		created := make([]*sandbox.Sandbox, len(cfgs))
		errs := make([]string, len(cfgs))
		var wg sync.WaitGroup
		for i, c := range cfgs {
			wg.Add(1)
			go func(idx int, cfg sandbox.SandboxConfig) {
				defer wg.Done()
				sb, err := s.mgr.Create(r.Context(), cfg)
				if err != nil {
					errs[idx] = err.Error()
					return
				}
				created[idx] = sb
			}(i, c)
		}
		wg.Wait()
		var out []*sandbox.Sandbox
		var errList []string
		for i := range created {
			if created[i] != nil {
				out = append(out, created[i])
			} else if errs[i] != "" {
				errList = append(errList, errs[i])
			}
		}
		writeJSON(w, http.StatusOK, map[string]any{"sandboxes": out, "errors": errList})

	case "exec":
		ids := req.IDs
		if req.All && len(ids) == 0 {
			for _, sb := range s.mgr.List() {
				ids = append(ids, sb.ID)
			}
		}
		type execItem struct {
			ID         string `json:"id"`
			ExitCode   int    `json:"exit_code"`
			Stdout     string `json:"stdout"`
			Stderr     string `json:"stderr"`
			DurationMS int64  `json:"duration_ms"`
			Error      string `json:"error,omitempty"`
		}
		results := make([]execItem, len(ids))
		var wg sync.WaitGroup
		for i, id := range ids {
			wg.Add(1)
			go func(idx int, sbID string) {
				defer wg.Done()
				res, err := s.mgr.Exec(r.Context(), sbID, sandbox.ExecRequest{Shell: req.Shell, Cmd: req.Cmd})
				if err != nil {
					results[idx] = execItem{ID: sbID, ExitCode: -1, Error: err.Error()}
					return
				}
				results[idx] = execItem{
					ID:         sbID,
					ExitCode:   res.ExitCode,
					Stdout:     res.Stdout,
					Stderr:     res.Stderr,
					DurationMS: res.Duration.Milliseconds(),
				}
			}(i, id)
		}
		wg.Wait()
		writeJSON(w, http.StatusOK, map[string]any{"results": results})

	case "destroy":
		ids := req.IDs
		if req.All && len(ids) == 0 {
			for _, sb := range s.mgr.List() {
				ids = append(ids, sb.ID)
			}
		}
		var wg sync.WaitGroup
		var mu sync.Mutex
		destroyed := 0
		var errList []string
		for _, id := range ids {
			wg.Add(1)
			go func(sbID string) {
				defer wg.Done()
				if err := s.mgr.Destroy(r.Context(), sbID); err != nil {
					mu.Lock()
					errList = append(errList, sbID+": "+err.Error())
					mu.Unlock()
					return
				}
				mu.Lock()
				destroyed++
				mu.Unlock()
			}(id)
		}
		wg.Wait()
		writeJSON(w, http.StatusOK, map[string]any{"destroyed": destroyed, "errors": errList})

	default:
		writeError(w, http.StatusBadRequest, fmt.Errorf("unknown batch action %q (supported: create, exec, destroy)", req.Action))
	}
}

func (s *Server) handleGetSandbox(w http.ResponseWriter, r *http.Request) {
	sb, err := s.mgr.Get(r.PathValue("id"))
	if err != nil {
		writeMappedError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, sb)
}

func (s *Server) handleSandboxStats(w http.ResponseWriter, r *http.Request) {
	sb, err := s.mgr.Get(r.PathValue("id"))
	if err != nil {
		writeMappedError(w, err)
		return
	}
	if sp, ok := s.mgr.Driver().(sandbox.StatsProvider); ok {
		st, err := sp.Stats(r.Context(), sb)
		if err != nil {
			writeMappedError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, st)
		return
	}
	writeJSON(w, http.StatusOK, sandbox.SandboxStats{
		SandboxID: sb.ID,
		Driver:    s.mgr.Driver().Name(),
		Status:    sb.Status,
	})
}

func (s *Server) handleEval(w http.ResponseWriter, r *http.Request) {
	var suite eval.Suite
	if err := json.NewDecoder(r.Body).Decode(&suite); err != nil {
		writeError(w, http.StatusBadRequest, err)
		return
	}
	rep := s.eval.Run(r.Context(), suite)
	s.audit.Record(audit.Event{Action: "eval.run", Detail: fmt.Sprintf("%s %d/%d", suite.Name, rep.Passed, rep.Total), Status: "ok", DurationMS: rep.DurationMS})
	s.webhooks.Emit("eval.completed", "", rep)
	writeJSON(w, http.StatusOK, rep)
}

func (s *Server) handleEvalBuiltin(w http.ResponseWriter, r *http.Request) {
	suite := eval.BuiltinSuite()
	rep := s.eval.Run(r.Context(), suite)
	s.audit.Record(audit.Event{Action: "eval.builtin", Detail: fmt.Sprintf("%d/%d", rep.Passed, rep.Total), Status: "ok", DurationMS: rep.DurationMS})
	writeJSON(w, http.StatusOK, rep)
}

func (s *Server) handleRegisterWorker(w http.ResponseWriter, r *http.Request) {
	var wn cluster.WorkerNode
	if err := json.NewDecoder(r.Body).Decode(&wn); err != nil {
		writeError(w, http.StatusBadRequest, err)
		return
	}
	if wn.ID == "" || wn.Addr == "" {
		writeError(w, http.StatusBadRequest, errors.New("id and addr are required"))
		return
	}
	saved := s.cluster.Register(wn)
	writeJSON(w, http.StatusOK, saved)
}

func (s *Server) handleListWorkers(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{
		"workers": s.cluster.List(2 * time.Minute),
	})
}

func (s *Server) handleWorkerHeartbeat(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	var req struct {
		ActiveCount int `json:"active_count"`
	}
	if r.Body != nil && r.ContentLength != 0 {
		_ = json.NewDecoder(r.Body).Decode(&req)
	}
	wn, ok := s.cluster.Heartbeat(id, req.ActiveCount)
	if !ok {
		writeError(w, http.StatusNotFound, errors.New("worker not found"))
		return
	}
	writeJSON(w, http.StatusOK, wn)
}

func (s *Server) handleClusterEvict(w http.ResponseWriter, r *http.Request) {
	evicted := s.cluster.EvictStale(2 * time.Minute)
	writeJSON(w, http.StatusOK, map[string]any{"evicted": evicted, "count": len(evicted)})
}

func (s *Server) handleClusterAutoscale(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, s.cluster.EvaluateScale(2*time.Minute, 0.80, 0.25))
}

func (s *Server) handleClusterDrain(w http.ResponseWriter, r *http.Request) {
	list := s.mgr.List()
	ids := make([]string, 0, len(list))
	for _, sb := range list {
		ids = append(ids, sb.ID)
	}
	saved := s.SaveState() == nil && s.stateStore != nil
	s.webhooks.Emit("cluster.draining", "", map[string]any{"active_sandboxes": ids})
	writeJSON(w, http.StatusOK, map[string]any{
		"status":           "draining",
		"active_sandboxes": ids,
		"state_saved":      saved,
	})
}

func (s *Server) handleClusterMigrate(w http.ResponseWriter, r *http.Request) {
	var req struct {
		SandboxID      string `json:"sandbox_id"`
		TargetWorkerID string `json:"target_worker_id"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, err)
		return
	}
	if req.SandboxID == "" {
		writeError(w, http.StatusBadRequest, errors.New("sandbox_id is required"))
		return
	}
	sb, err := s.mgr.Get(req.SandboxID)
	if err != nil {
		writeMappedError(w, err)
		return
	}

	var targetAddr, targetID string
	for _, wn := range s.cluster.List(2 * time.Minute) {
		if req.TargetWorkerID != "" && wn.ID == req.TargetWorkerID {
			targetAddr = wn.Addr
			targetID = wn.ID
			break
		}
	}
	if targetAddr == "" {
		if req.TargetWorkerID != "" {
			writeError(w, http.StatusNotFound, errors.New("target worker not found"))
			return
		}
		best, ok := s.cluster.LeastLoaded(2 * time.Minute)
		if !ok {
			writeError(w, http.StatusServiceUnavailable, errors.New("no healthy cluster workers available"))
			return
		}
		targetAddr = best.Addr
		targetID = best.ID
	}

	tarRC, err := s.mgr.ExportTar(r.Context(), sb.ID, sandbox.DefaultWorkspaceDir)
	if err != nil {
		writeMappedError(w, err)
		return
	}
	tarBytes, err := io.ReadAll(io.LimitReader(tarRC, 128*1024*1024))
	_ = tarRC.Close()
	if err != nil {
		writeError(w, http.StatusInternalServerError, err)
		return
	}

	cli := &http.Client{Timeout: 30 * time.Second}
	cfg := sb.Config
	cfg.ID = ""
	cfg.WorkspaceHostPath = ""
	cfgBytes, _ := json.Marshal(cfg)
	createReq, _ := http.NewRequestWithContext(r.Context(), http.MethodPost, strings.TrimRight(targetAddr, "/")+"/v1/sandboxes", bytes.NewReader(cfgBytes))
	createReq.Header.Set("Content-Type", "application/json")
	cResp, err := cli.Do(createReq)
	if err != nil {
		writeError(w, http.StatusBadGateway, err)
		return
	}
	var newSB struct {
		ID string `json:"id"`
	}
	_ = json.NewDecoder(cResp.Body).Decode(&newSB)
	_ = cResp.Body.Close()
	if cResp.StatusCode >= 300 || newSB.ID == "" {
		writeError(w, http.StatusBadGateway, fmt.Errorf("target worker create failed (%d)", cResp.StatusCode))
		return
	}

	impReq, _ := http.NewRequestWithContext(r.Context(), http.MethodPost, strings.TrimRight(targetAddr, "/")+"/v1/sandboxes/"+newSB.ID+"/import", bytes.NewReader(tarBytes))
	impResp, err := cli.Do(impReq)
	if err != nil {
		writeError(w, http.StatusBadGateway, err)
		return
	}
	_ = impResp.Body.Close()
	if impResp.StatusCode >= 300 {
		writeError(w, http.StatusBadGateway, fmt.Errorf("target worker import failed (%d)", impResp.StatusCode))
		return
	}

	_ = s.mgr.Destroy(r.Context(), sb.ID)
	s.router.Bind(newSB.ID, targetAddr)
	s.cluster.AdjustActive(targetID, 1)
	s.audit.Record(audit.Event{Action: "cluster.migrate", SandboxID: sb.ID, Detail: targetID + ":" + newSB.ID, Status: "ok"})
	writeJSON(w, http.StatusOK, map[string]any{
		"source_id":        sb.ID,
		"migrated_id":      newSB.ID,
		"target_worker_id": targetID,
		"target_addr":      targetAddr,
	})
}

func (s *Server) handleClusterSummary(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, s.cluster.Summary(2*time.Minute))
}

func (s *Server) handleClusterListSandboxes(w http.ResponseWriter, r *http.Request) {
	type clusterSB struct {
		sandbox.Sandbox
		WorkerID string `json:"worker_id"`
	}
	var all []clusterSB
	for _, sb := range s.mgr.List() {
		all = append(all, clusterSB{Sandbox: *sb, WorkerID: "master"})
	}
	workers := s.cluster.List(2 * time.Minute)
	var mu sync.Mutex
	var wg sync.WaitGroup
	cli := &http.Client{Timeout: 5 * time.Second}
	for _, wk := range workers {
		wg.Add(1)
		go func(node cluster.WorkerNode) {
			defer wg.Done()
			resp, err := cli.Get(strings.TrimRight(node.Addr, "/") + "/v1/sandboxes")
			if err != nil {
				return
			}
			defer resp.Body.Close()
			var body struct {
				Sandboxes []sandbox.Sandbox `json:"sandboxes"`
			}
			if err := json.NewDecoder(resp.Body).Decode(&body); err == nil {
				mu.Lock()
				for _, sb := range body.Sandboxes {
					all = append(all, clusterSB{Sandbox: sb, WorkerID: node.ID})
				}
				mu.Unlock()
			}
		}(wk)
	}
	wg.Wait()
	writeJSON(w, http.StatusOK, map[string]any{"total": len(all), "sandboxes": all})
}

func (s *Server) handleClusterDestroyAll(w http.ResponseWriter, r *http.Request) {
	_ = s.mgr.DestroyAll(r.Context())
	workers := s.cluster.List(2 * time.Minute)
	cli := &http.Client{Timeout: 10 * time.Second}
	var wg sync.WaitGroup
	for _, wk := range workers {
		wg.Add(1)
		go func(node cluster.WorkerNode) {
			defer wg.Done()
			resp, err := cli.Get(strings.TrimRight(node.Addr, "/") + "/v1/sandboxes")
			if err != nil {
				return
			}
			var body struct {
				Sandboxes []sandbox.Sandbox `json:"sandboxes"`
			}
			_ = json.NewDecoder(resp.Body).Decode(&body)
			_ = resp.Body.Close()
			for _, sb := range body.Sandboxes {
				req, _ := http.NewRequestWithContext(r.Context(), http.MethodDelete, strings.TrimRight(node.Addr, "/")+"/v1/sandboxes/"+sb.ID, nil)
				if dr, dErr := cli.Do(req); dErr == nil {
					_ = dr.Body.Close()
				}
				s.router.Unbind(sb.ID)
			}
		}(wk)
	}
	wg.Wait()
	writeJSON(w, http.StatusOK, map[string]string{"status": "destroyed_all"})
}

func (s *Server) handleClusterFanout(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Count    int    `json:"count"`
		Spec     string `json:"spec,omitempty"`
		Shell    string `json:"shell,omitempty"`
		Language string `json:"language,omitempty"`
		Code     string `json:"code,omitempty"`
		Region   string `json:"region,omitempty"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, err)
		return
	}
	if req.Count <= 0 {
		req.Count = 2
	}
	if req.Count > 32 {
		req.Count = 32
	}

	type fanoutItem struct {
		Index     int    `json:"index"`
		SandboxID string `json:"sandbox_id"`
		ExitCode  int    `json:"exit_code"`
		Stdout    string `json:"stdout"`
		Stderr    string `json:"stderr,omitempty"`
		Error     string `json:"error,omitempty"`
	}

	start := time.Now()
	results := make([]fanoutItem, req.Count)
	var wg sync.WaitGroup
	for i := 0; i < req.Count; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			if req.Code != "" && req.Language != "" {
				res, err := s.runner.Run(r.Context(), interpreter.CodeRequest{
					Language: req.Language,
					Code:     req.Code,
				})
				if err != nil {
					results[idx] = fanoutItem{Index: idx, ExitCode: -1, Error: err.Error()}
					return
				}
				results[idx] = fanoutItem{Index: idx, SandboxID: res.SandboxID, ExitCode: res.ExitCode, Stdout: res.Stdout, Stderr: res.Stderr}
				return
			}
			sb, err := s.mgr.Create(r.Context(), sandbox.SandboxConfig{Spec: req.Spec, Region: req.Region})
			if err != nil {
				results[idx] = fanoutItem{Index: idx, ExitCode: -1, Error: err.Error()}
				return
			}
			defer func() { _ = s.mgr.Destroy(context.Background(), sb.ID) }()
			res, err := s.mgr.Exec(r.Context(), sb.ID, sandbox.ExecRequest{Shell: req.Shell})
			if err != nil {
				results[idx] = fanoutItem{Index: idx, SandboxID: sb.ID, ExitCode: -1, Error: err.Error()}
				return
			}
			results[idx] = fanoutItem{Index: idx, SandboxID: sb.ID, ExitCode: res.ExitCode, Stdout: res.Stdout, Stderr: res.Stderr}
		}(i)
	}
	wg.Wait()

	succeeded := 0
	for _, it := range results {
		if it.ExitCode == 0 && it.Error == "" {
			succeeded++
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"total":       req.Count,
		"succeeded":   succeeded,
		"duration_ms": time.Since(start).Milliseconds(),
		"results":     results,
	})
}

func (s *Server) handleListUsage(w http.ResponseWriter, r *http.Request) {
	if sk, ok := r.Context().Value(ctxKeyAuth).(auth.ScopedKey); ok && sk.Role != auth.RoleAdmin {
		writeJSON(w, http.StatusOK, map[string]any{
			"usage": []metering.TenantUsage{s.metering.Get(sk.TenantID)},
		})
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"usage": s.metering.List(),
	})
}

func (s *Server) handleGetUsage(w http.ResponseWriter, r *http.Request) {
	tenantID := r.PathValue("tenantId")
	if sk, ok := r.Context().Value(ctxKeyAuth).(auth.ScopedKey); ok && sk.Role != auth.RoleAdmin && sk.TenantID != tenantID {
		writeError(w, http.StatusForbidden, auth.ErrForbidden)
		return
	}
	writeJSON(w, http.StatusOK, s.metering.Get(tenantID))
}

func (s *Server) handleExportUsage(w http.ResponseWriter, r *http.Request) {
	tenantID := r.PathValue("tenantId")
	if sk, ok := r.Context().Value(ctxKeyAuth).(auth.ScopedKey); ok && sk.Role != auth.RoleAdmin && sk.TenantID != tenantID {
		writeError(w, http.StatusForbidden, auth.ErrForbidden)
		return
	}
	if strings.EqualFold(r.URL.Query().Get("format"), "json") {
		writeJSON(w, http.StatusOK, s.metering.Get(tenantID))
		return
	}
	w.Header().Set("Content-Type", "text/csv")
	w.Header().Set("Content-Disposition", fmt.Sprintf("attachment; filename=%q", tenantID+"-usage.csv"))
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write([]byte(s.metering.ExportCSV(tenantID)))
}

func (s *Server) handleSetBudget(w http.ResponseWriter, r *http.Request) {
	tenantID := r.PathValue("tenantId")
	var req struct {
		MaxCostUSD float64 `json:"max_cost_usd"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, err)
		return
	}
	s.metering.SetBudget(tenantID, req.MaxCostUSD)
	writeJSON(w, http.StatusOK, map[string]any{"tenant_id": tenantID, "max_cost_usd": req.MaxCostUSD})
}

func (s *Server) handleDestroySandbox(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if s.kernel != nil {
		s.kernel.StopSandbox(id)
	}
	var err error
	if s.pool != nil {
		err = s.pool.Release(r.Context(), id)
	} else {
		err = s.mgr.Destroy(r.Context(), id)
	}
	if err != nil {
		writeMappedError(w, err)
		return
	}
	s.audit.Record(audit.Event{Action: "sandbox.destroy", SandboxID: id, Status: "ok"})
	s.metering.RecordSandboxDestroyed(id)
	s.webhooks.Emit("sandbox.destroyed", id, nil)
	writeJSON(w, http.StatusOK, map[string]string{"status": "destroyed", "id": id})
}

func (s *Server) handlePauseSandbox(w http.ResponseWriter, r *http.Request) {
	sb, err := s.mgr.Get(r.PathValue("id"))
	if err != nil {
		writeMappedError(w, err)
		return
	}
	pauser, ok := s.mgr.Driver().(sandbox.Pauser)
	if !ok {
		writeError(w, http.StatusNotImplemented, errors.New("driver does not support pause"))
		return
	}
	if err := pauser.Pause(r.Context(), sb); err != nil {
		writeMappedError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "paused", "id": sb.ID})
}

func (s *Server) handleUnpauseSandbox(w http.ResponseWriter, r *http.Request) {
	sb, err := s.mgr.Get(r.PathValue("id"))
	if err != nil {
		writeMappedError(w, err)
		return
	}
	pauser, ok := s.mgr.Driver().(sandbox.Pauser)
	if !ok {
		writeError(w, http.StatusNotImplemented, errors.New("driver does not support unpause"))
		return
	}
	if err := pauser.Unpause(r.Context(), sb); err != nil {
		writeMappedError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "running", "id": sb.ID})
}

func (s *Server) handleSaveTemplate(w http.ResponseWriter, r *http.Request) {
	var body struct {
		SandboxID string `json:"sandbox_id"`
		Name      string `json:"name"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeError(w, http.StatusBadRequest, err)
		return
	}
	tpl, err := s.templates.Save(r.Context(), body.SandboxID, body.Name)
	if err != nil {
		writeMappedError(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, tpl)
}

func (s *Server) handleListTemplates(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{"templates": s.templates.List()})
}

func (s *Server) handleCreateVolume(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Name string `json:"name"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeError(w, http.StatusBadRequest, err)
		return
	}
	vol, err := s.volumes.Create(body.Name)
	if err != nil {
		writeMappedError(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, vol)
}

func (s *Server) handleListVolumes(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{"volumes": s.volumes.List()})
}

func (s *Server) handleDeleteVolume(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if err := s.volumes.Delete(id); err != nil {
		writeMappedError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "deleted", "id": id})
}

func (s *Server) handleCreateWebhook(w http.ResponseWriter, r *http.Request) {
	var body struct {
		URL    string   `json:"url"`
		Secret string   `json:"secret,omitempty"`
		Events []string `json:"events,omitempty"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeError(w, http.StatusBadRequest, err)
		return
	}
	if strings.TrimSpace(body.URL) == "" {
		writeError(w, http.StatusBadRequest, errors.New("url is required"))
		return
	}
	sub := s.webhooks.Subscribe(body.URL, body.Secret, body.Events)
	writeJSON(w, http.StatusCreated, sub)
}

func (s *Server) handleListWebhooks(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{"webhooks": s.webhooks.List()})
}

func (s *Server) handleWebhookDLQ(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{"dead_letters": s.webhooks.DLQ()})
}

func (s *Server) handleDeleteWebhook(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if !s.webhooks.Unsubscribe(id) {
		writeError(w, http.StatusNotFound, errors.New("webhook not found"))
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "deleted", "id": id})
}

func (s *Server) handleCreateAPIKey(w http.ResponseWriter, r *http.Request) {
	var body struct {
		TenantID     string `json:"tenant_id"`
		Role         string `json:"role"`
		MaxSandboxes int    `json:"max_sandboxes"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeError(w, http.StatusBadRequest, err)
		return
	}
	sk, rawTok, err := s.auth.CreateKey(body.TenantID, body.Role, body.MaxSandboxes)
	if err != nil {
		writeError(w, http.StatusBadRequest, err)
		return
	}
	writeJSON(w, http.StatusCreated, map[string]any{
		"key":   sk,
		"token": rawTok,
	})
}

func (s *Server) handleListAPIKeys(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{"keys": s.auth.ListKeys()})
}

func (s *Server) handleRevokeAPIKey(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if !s.auth.RevokeKey(id) {
		writeError(w, http.StatusNotFound, errors.New("api key not found"))
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "revoked", "id": id})
}

type execAPIRequest struct {
	Cmd        []string          `json:"cmd,omitempty"`
	Shell      string            `json:"shell,omitempty"`
	WorkDir    string            `json:"work_dir,omitempty"`
	Env        map[string]string `json:"env,omitempty"`
	TimeoutSec float64           `json:"timeout_sec,omitempty"`
	Stdin      string            `json:"stdin,omitempty"`
}

func (s *Server) handleExec(w http.ResponseWriter, r *http.Request) {
	var req execAPIRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, err)
		return
	}
	execReq := sandbox.ExecRequest{
		Cmd:     req.Cmd,
		Shell:   req.Shell,
		WorkDir: req.WorkDir,
		Env:     req.Env,
		Stdin:   req.Stdin,
	}
	if req.TimeoutSec > 0 {
		execReq.Timeout = time.Duration(req.TimeoutSec * float64(time.Second))
	}

	id := r.PathValue("id")
	res, err := s.mgr.Exec(r.Context(), id, execReq)
	if err != nil {
		if errors.Is(err, policy.ErrPolicyDenied) {
			s.webhooks.Emit("policy.denied", id, map[string]string{"error": err.Error()})
		}
		s.audit.Record(audit.Event{Action: "sandbox.exec", SandboxID: id, Detail: err.Error(), Status: "error"})
		writeMappedError(w, err)
		return
	}
	res.Stdout = s.vault.Scrub(res.Stdout)
	res.Stderr = s.vault.Scrub(res.Stderr)
	s.audit.Record(audit.Event{
		Action:     "sandbox.exec",
		SandboxID:  id,
		Detail:     fmt.Sprintf("exit=%d", res.ExitCode),
		Status:     "ok",
		DurationMS: res.Duration.Milliseconds(),
	})
	s.metering.RecordExec(id, res.Duration.Milliseconds())
	recordHist(&s.execHist, &s.execSumMS, res.Duration.Milliseconds())
	s.webhooks.Emit("sandbox.exec", id, map[string]any{"exit_code": res.ExitCode, "stdout": res.Stdout, "stderr": res.Stderr})
	s.recorder.Record(id, recorder.Frame{
		Kind:       "exec",
		Input:      map[string]any{"cmd": req.Cmd, "shell": req.Shell, "work_dir": req.WorkDir},
		Output:     map[string]any{"exit_code": res.ExitCode, "stdout": res.Stdout, "stderr": res.Stderr},
		DurationMS: res.Duration.Milliseconds(),
	})
	writeJSON(w, http.StatusOK, res)
}

type sseWriter struct {
	mu      *sync.Mutex
	w       http.ResponseWriter
	flusher http.Flusher
	stream  string
}

func (sw *sseWriter) Write(p []byte) (int, error) {
	sw.mu.Lock()
	defer sw.mu.Unlock()
	payload, _ := json.Marshal(map[string]string{
		"stream": sw.stream,
		"data":   string(p),
	})
	_, err := fmt.Fprintf(sw.w, "data: %s\n\n", payload)
	if sw.flusher != nil {
		sw.flusher.Flush()
	}
	if err != nil {
		return 0, err
	}
	return len(p), nil
}

func (s *Server) handleExecStream(w http.ResponseWriter, r *http.Request) {
	var req execAPIRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, err)
		return
	}
	execReq := sandbox.ExecRequest{
		Cmd:     req.Cmd,
		Shell:   req.Shell,
		WorkDir: req.WorkDir,
		Env:     req.Env,
		Stdin:   req.Stdin,
	}
	if req.TimeoutSec > 0 {
		execReq.Timeout = time.Duration(req.TimeoutSec * float64(time.Second))
	}

	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")
	flusher, _ := w.(http.Flusher)

	var mu sync.Mutex
	outW := &sseWriter{mu: &mu, w: w, flusher: flusher, stream: "stdout"}
	errW := &sseWriter{mu: &mu, w: w, flusher: flusher, stream: "stderr"}

	id := r.PathValue("id")
	code, err := s.mgr.ExecStream(r.Context(), id, execReq, outW, errW)

	mu.Lock()
	defer mu.Unlock()
	endPayload := map[string]any{"exit_code": code}
	if err != nil {
		endPayload["error"] = err.Error()
	}
	b, _ := json.Marshal(endPayload)
	_, _ = fmt.Fprintf(w, "data: %s\n\n", b)
	if flusher != nil {
		flusher.Flush()
	}
	s.audit.Record(audit.Event{Action: "sandbox.exec_stream", SandboxID: id, Detail: fmt.Sprintf("exit=%d", code), Status: "ok"})
}

type writeFileAPIRequest struct {
	Path    string `json:"path"`
	Content string `json:"content"`
	Mode    uint32 `json:"mode,omitempty"`
}

func (s *Server) handleWriteFile(w http.ResponseWriter, r *http.Request) {
	var req writeFileAPIRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, err)
		return
	}
	if req.Path == "" {
		writeError(w, http.StatusBadRequest, errors.New("path is required"))
		return
	}
	id := r.PathValue("id")
	if err := s.mgr.WriteFile(r.Context(), id, req.Path, []byte(req.Content), req.Mode); err != nil {
		writeMappedError(w, err)
		return
	}
	s.audit.Record(audit.Event{Action: "file.write", SandboxID: id, Detail: req.Path, Status: "ok"})
	s.recorder.Record(id, recorder.Frame{
		Kind:  "file_write",
		Input: map[string]any{"path": req.Path, "content": req.Content},
	})
	writeJSON(w, http.StatusOK, map[string]string{"status": "ok", "path": req.Path})
}

func (s *Server) handleBatchWriteFiles(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Files map[string]string `json:"files"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, err)
		return
	}
	rawFiles := make(map[string][]byte, len(req.Files))
	for k, v := range req.Files {
		rawFiles[k] = []byte(v)
	}
	id := r.PathValue("id")
	if err := s.mgr.WriteFiles(r.Context(), id, rawFiles); err != nil {
		writeMappedError(w, err)
		return
	}
	s.audit.Record(audit.Event{Action: "file.batch_write", SandboxID: id, Detail: fmt.Sprintf("%d files", len(rawFiles)), Status: "ok"})
	writeJSON(w, http.StatusOK, map[string]any{"status": "ok", "count": len(rawFiles)})
}

func (s *Server) handleReadOrListFile(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	p := r.URL.Query().Get("path")
	if r.URL.Query().Get("list") == "true" || p == "" {
		if p == "" {
			p = sandbox.DefaultWorkspaceDir
		}
		entries, err := s.mgr.ListDir(r.Context(), id, p)
		if err != nil {
			writeMappedError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"path": p, "entries": entries})
		return
	}

	data, err := s.mgr.ReadFile(r.Context(), id, p)
	if err != nil {
		writeMappedError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"path": p, "content": string(data)})
}

func (s *Server) handleCreateSnapshot(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Label string `json:"label"`
	}
	if r.Body != nil && r.ContentLength != 0 {
		_ = json.NewDecoder(r.Body).Decode(&body)
	}
	id := r.PathValue("id")
	snap, err := s.snaps.Create(r.Context(), id, body.Label)
	if err != nil {
		writeMappedError(w, err)
		return
	}
	s.audit.Record(audit.Event{Action: "snapshot.create", SandboxID: id, Detail: snap.ID, Status: "ok"})
	writeJSON(w, http.StatusCreated, snap)
}

func (s *Server) handleListSnapshots(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{
		"snapshots": s.snaps.List(r.PathValue("id")),
	})
}

func (s *Server) handleRestoreSnapshot(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	snapID := r.PathValue("snapId")
	if err := s.snaps.Restore(r.Context(), id, snapID); err != nil {
		writeMappedError(w, err)
		return
	}
	s.audit.Record(audit.Event{Action: "snapshot.restore", SandboxID: id, Detail: snapID, Status: "ok"})
	writeJSON(w, http.StatusOK, map[string]string{"status": "restored", "snapshot_id": snapID})
}

func (s *Server) handleForkSandbox(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Count int                   `json:"count"`
		Config sandbox.SandboxConfig `json:"config"`
	}
	if r.Body != nil && r.ContentLength != 0 {
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			writeError(w, http.StatusBadRequest, err)
			return
		}
	}
	id := r.PathValue("id")
	forks, err := s.snaps.Fork(r.Context(), id, body.Count, body.Config)
	if err != nil {
		writeMappedError(w, err)
		return
	}
	s.audit.Record(audit.Event{Action: "sandbox.fork", SandboxID: id, Detail: fmt.Sprintf("forks=%d", len(forks)), Status: "ok"})
	writeJSON(w, http.StatusCreated, map[string]any{"forks": forks})
}

func (s *Server) handleGitStatus(w http.ResponseWriter, r *http.Request) {
	res, err := s.mgr.Exec(r.Context(), r.PathValue("id"), sandbox.ExecRequest{
		Cmd: []string{"git", "status", "--short", "--branch"},
	})
	if err != nil {
		writeMappedError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) handleGitDiff(w http.ResponseWriter, r *http.Request) {
	res, err := s.mgr.Exec(r.Context(), r.PathValue("id"), sandbox.ExecRequest{
		Cmd: []string{"git", "diff"},
	})
	if err != nil {
		writeMappedError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) handleGitApply(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Patch string `json:"patch"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeError(w, http.StatusBadRequest, err)
		return
	}
	res, err := s.mgr.Exec(r.Context(), r.PathValue("id"), sandbox.ExecRequest{
		Cmd:   []string{"git", "apply", "-"},
		Stdin: body.Patch,
	})
	if err != nil {
		writeMappedError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) handleGitClone(w http.ResponseWriter, r *http.Request) {
	var body struct {
		URL    string `json:"url"`
		Branch string `json:"branch,omitempty"`
		Dest   string `json:"dest,omitempty"`
		Depth  int    `json:"depth,omitempty"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		writeError(w, http.StatusBadRequest, err)
		return
	}
	if strings.TrimSpace(body.URL) == "" {
		writeError(w, http.StatusBadRequest, errors.New("url is required"))
		return
	}
	cmd := []string{"git", "clone"}
	depth := body.Depth
	if depth <= 0 {
		depth = 1
	}
	cmd = append(cmd, "--depth", fmt.Sprintf("%d", depth))
	if body.Branch != "" {
		cmd = append(cmd, "--branch", body.Branch)
	}
	dest := body.Dest
	if dest == "" {
		dest = "."
	}
	cmd = append(cmd, body.URL, dest)

	id := r.PathValue("id")
	res, err := s.mgr.Exec(r.Context(), id, sandbox.ExecRequest{
		Cmd:     cmd,
		Timeout: 2 * time.Minute,
	})
	if err != nil {
		writeMappedError(w, err)
		return
	}
	s.audit.Record(audit.Event{Action: "git.clone", SandboxID: id, Detail: body.URL, Status: "ok"})
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) handleKernelExec(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Language   string  `json:"language"`
		Code       string  `json:"code"`
		TimeoutSec float64 `json:"timeout_sec,omitempty"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, err)
		return
	}
	kReq := kernel.ExecRequest{
		SandboxID: r.PathValue("id"),
		Language:  req.Language,
		Code:      req.Code,
	}
	if req.TimeoutSec > 0 {
		kReq.Timeout = time.Duration(req.TimeoutSec * float64(time.Second))
	}
	res, err := s.kernel.Exec(r.Context(), kReq)
	if err != nil {
		writeMappedError(w, err)
		return
	}
	s.audit.Record(audit.Event{Action: "kernel.exec", SandboxID: kReq.SandboxID, Detail: res.Language, Status: "ok", DurationMS: res.Duration.Milliseconds()})
	writeJSON(w, http.StatusOK, res)
}

type runCodeAPIRequest struct {
	Language   string  `json:"language"`
	Code       string  `json:"code"`
	SandboxID  string  `json:"sandbox_id,omitempty"`
	TimeoutSec float64 `json:"timeout_sec,omitempty"`
}

func (s *Server) handleRunCode(w http.ResponseWriter, r *http.Request) {
	var req runCodeAPIRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, err)
		return
	}
	cReq := interpreter.CodeRequest{
		Language:  req.Language,
		Code:      req.Code,
		SandboxID: req.SandboxID,
	}
	if req.TimeoutSec > 0 {
		cReq.Timeout = time.Duration(req.TimeoutSec * float64(time.Second))
	}
	res, err := s.runner.Run(r.Context(), cReq)
	if err != nil {
		s.audit.Record(audit.Event{Action: "code.run", SandboxID: req.SandboxID, Detail: err.Error(), Status: "error"})
		writeMappedError(w, err)
		return
	}
	tenantID := "default"
	if sk, ok := r.Context().Value(ctxKeyAuth).(auth.ScopedKey); ok {
		tenantID = sk.TenantID
	}
	res.Stdout = s.vault.Scrub(res.Stdout)
	res.Stderr = s.vault.Scrub(res.Stderr)
	s.metering.RecordCodeRun(tenantID, res.Duration.Milliseconds())
	recordHist(&s.codeHist, &s.codeSumMS, res.Duration.Milliseconds())
	s.audit.Record(audit.Event{Action: "code.run", SandboxID: res.SandboxID, Detail: res.Language, Status: "ok", DurationMS: res.Duration.Milliseconds()})
	s.recorder.Record(res.SandboxID, recorder.Frame{
		Kind:       "code_run",
		Input:      map[string]any{"language": req.Language, "code": req.Code},
		Output:     map[string]any{"exit_code": res.ExitCode, "stdout": res.Stdout, "stderr": res.Stderr},
		DurationMS: res.Duration.Milliseconds(),
	})
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) handleGetRecording(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	frames := s.recorder.Get(id)
	if len(frames) == 0 {
		if _, err := s.mgr.Get(id); err != nil {
			writeMappedError(w, err)
			return
		}
		frames = []recorder.Frame{}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"sandbox_id": id,
		"count":      len(frames),
		"frames":     frames,
	})
}

func (s *Server) handleForkAtFrame(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	seq, err := strconv.Atoi(r.PathValue("seq"))
	if err != nil || seq <= 0 {
		writeError(w, http.StatusBadRequest, errors.New("invalid frame sequence number"))
		return
	}
	frames := s.recorder.Get(id)
	if len(frames) == 0 {
		writeError(w, http.StatusNotFound, errors.New("no recording found for sandbox"))
		return
	}
	targetFrame, ok := s.recorder.GetFrame(id, seq)
	if !ok {
		writeError(w, http.StatusNotFound, fmt.Errorf("frame %d not found", seq))
		return
	}

	var cfg sandbox.SandboxConfig
	if orig, err := s.mgr.Get(id); err == nil {
		cfg = orig.Config
		cfg.ID = ""
		cfg.WorkspaceHostPath = ""
	}
	forked, err := s.mgr.Create(r.Context(), cfg)
	if err != nil {
		writeMappedError(w, err)
		return
	}

	if targetFrame.SnapshotID != "" {
		if err := s.snaps.Restore(r.Context(), forked.ID, targetFrame.SnapshotID); err != nil {
			_ = s.mgr.Destroy(r.Context(), forked.ID)
			writeMappedError(w, err)
			return
		}
	} else {
		// Reconstruct workspace file writes up to target seq
		for _, f := range frames {
			if f.Seq > seq {
				break
			}
			if f.Kind == "file_write" {
				path, _ := f.Input["path"].(string)
				content, _ := f.Input["content"].(string)
				if path != "" {
					_ = s.mgr.WriteFile(r.Context(), forked.ID, path, []byte(content), 0o644)
				}
			}
		}
	}

	s.audit.Record(audit.Event{Action: "replay.fork", SandboxID: id, Detail: fmt.Sprintf("seq=%d -> %s", seq, forked.ID), Status: "ok"})
	writeJSON(w, http.StatusCreated, map[string]any{"fork": forked, "seq": seq})
}

func (s *Server) handleBrowserAction(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if _, err := s.mgr.Get(id); err != nil {
		writeMappedError(w, err)
		return
	}
	var req browser.ActionRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, err)
		return
	}
	res, err := s.browser.Execute(r.Context(), id, req)
	if err != nil {
		writeError(w, http.StatusBadRequest, err)
		return
	}
	s.audit.Record(audit.Event{Action: "browser." + res.Action, SandboxID: id, Detail: res.URL, Status: "ok", DurationMS: res.DurationMS})
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) handleDesktopAction(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if _, err := s.mgr.Get(id); err != nil {
		writeMappedError(w, err)
		return
	}
	var req browser.DesktopRequest
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, err)
		return
	}
	res, err := s.browser.DesktopAction(r.Context(), id, req)
	if err != nil {
		writeError(w, http.StatusBadRequest, err)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func (s *Server) handleSandboxTest(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	var req struct {
		Framework string `json:"framework"` // go, pytest, npm, cargo, auto
		Target    string `json:"target"`
	}
	if r.Body != nil && r.ContentLength != 0 {
		_ = json.NewDecoder(r.Body).Decode(&req)
	}
	fw := strings.ToLower(strings.TrimSpace(req.Framework))
	if fw == "" || fw == "auto" {
		entries, _ := s.mgr.ListDir(r.Context(), id, sandbox.DefaultWorkspaceDir)
		for _, e := range entries {
			switch e.Name {
			case "go.mod":
				fw = "go"
			case "package.json":
				fw = "npm"
			case "Cargo.toml":
				fw = "cargo"
			case "pytest.ini", "pyproject.toml":
				fw = "pytest"
			}
		}
	}
	var cmd []string
	switch fw {
	case "go":
		target := req.Target
		if target == "" {
			target = "./..."
		}
		cmd = []string{"go", "test", target}
	case "npm", "node", "jest", "vitest":
		cmd = []string{"npm", "test"}
	case "cargo", "rust":
		cmd = []string{"cargo", "test"}
	default:
		fw = "pytest"
		cmd = []string{"pytest"}
		if req.Target != "" {
			cmd = append(cmd, req.Target)
		}
	}
	res, err := s.mgr.Exec(r.Context(), id, sandbox.ExecRequest{Cmd: cmd, WorkDir: sandbox.DefaultWorkspaceDir})
	if err != nil {
		writeMappedError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"framework":   fw,
		"passed":      res.ExitCode == 0,
		"exit_code":   res.ExitCode,
		"stdout":      s.vault.Scrub(res.Stdout),
		"stderr":      s.vault.Scrub(res.Stderr),
		"duration_ms": res.Duration.Milliseconds(),
	})
}

func (s *Server) handleAcquireLock(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if _, err := s.mgr.Get(id); err != nil {
		writeMappedError(w, err)
		return
	}
	var req struct {
		Resource string `json:"resource"`
		Owner    string `json:"owner"`
		TTLSec   int    `json:"ttl_sec"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, err)
		return
	}
	lk, err := s.collab.AcquireLock(id, req.Resource, req.Owner, time.Duration(req.TTLSec)*time.Second)
	if err != nil {
		if errors.Is(err, collab.ErrLockHeld) {
			writeError(w, http.StatusConflict, err)
			return
		}
		writeError(w, http.StatusBadRequest, err)
		return
	}
	writeJSON(w, http.StatusOK, lk)
}

func (s *Server) handleReleaseLock(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	var req struct {
		Resource string `json:"resource"`
		Owner    string `json:"owner"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, err)
		return
	}
	released := s.collab.ReleaseLock(id, req.Resource, req.Owner)
	writeJSON(w, http.StatusOK, map[string]any{"released": released})
}

func (s *Server) handleGetMemory(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if _, err := s.mgr.Get(id); err != nil {
		writeMappedError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"memory": s.collab.GetMemory(id)})
}

func (s *Server) handleSetMemory(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if _, err := s.mgr.Get(id); err != nil {
		writeMappedError(w, err)
		return
	}
	var req struct {
		Key   string `json:"key"`
		Value string `json:"value"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, err)
		return
	}
	if err := s.collab.SetMemory(id, req.Key, req.Value); err != nil {
		writeError(w, http.StatusBadRequest, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "ok", "key": req.Key})
}

func (s *Server) handleCaptureArtifact(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	var req struct {
		Path string `json:"path"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.Path == "" {
		writeError(w, http.StatusBadRequest, errors.New("path is required"))
		return
	}
	data, err := s.mgr.ReadFile(r.Context(), id, req.Path)
	if err != nil {
		writeMappedError(w, err)
		return
	}
	sum := sha256.Sum256(data)
	entry := artifactEntry{
		ID:        fmt.Sprintf("art-%d", s.traceSeq.Add(1)),
		SandboxID: id,
		Path:      req.Path,
		SHA256:    hex.EncodeToString(sum[:]),
		SizeBytes: len(data),
		CreatedAt: time.Now().UTC(),
		data:      data,
	}
	s.artMu.Lock()
	s.artifacts[id] = append(s.artifacts[id], entry)
	s.artMu.Unlock()
	writeJSON(w, http.StatusCreated, entry)
}

func (s *Server) handleListArtifacts(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	s.artMu.RLock()
	list := append([]artifactEntry(nil), s.artifacts[id]...)
	s.artMu.RUnlock()
	writeJSON(w, http.StatusOK, map[string]any{"artifacts": list})
}

func (s *Server) handlePreviewProxy(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	sb, err := s.mgr.Get(id)
	if err != nil {
		writeMappedError(w, err)
		return
	}
	portNum, err := strconv.Atoi(r.PathValue("port"))
	if err != nil || portNum < 1 || portNum > 65535 {
		writeError(w, http.StatusBadRequest, errors.New("invalid preview port"))
		return
	}
	host := "127.0.0.1"
	if h := sb.Config.Env["CELLBOX_PREVIEW_HOST"]; h != "" {
		host = h
	}
	target, _ := url.Parse(fmt.Sprintf("http://%s:%d", host, portNum))
	prefix := fmt.Sprintf("/v1/sandboxes/%s/preview/%d", id, portNum)
	proxy := httputil.NewSingleHostReverseProxy(target)
	origDirector := proxy.Director
	proxy.Director = func(req *http.Request) {
		origDirector(req)
		trimmed := strings.TrimPrefix(req.URL.Path, prefix)
		if trimmed == "" {
			trimmed = "/"
		}
		req.URL.Path = trimmed
		req.Host = target.Host
	}
	proxy.ServeHTTP(w, r)
}

func (s *Server) handleSetSecret(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Name    string   `json:"name"`
		Value   string   `json:"value"`
		Domains []string `json:"domains"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, err)
		return
	}
	if err := s.vault.Set(req.Name, req.Value, req.Domains); err != nil {
		writeError(w, http.StatusBadRequest, err)
		return
	}
	s.audit.Record(audit.Event{Action: "secret.set", Detail: req.Name, Status: "ok"})
	writeJSON(w, http.StatusCreated, map[string]string{"name": req.Name, "status": "stored"})
}

func (s *Server) handleListSecrets(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{"secrets": s.vault.List()})
}

func (s *Server) handleDeleteSecret(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	if err := s.vault.Delete(name); err != nil {
		writeMappedError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "deleted", "name": name})
}

func (s *Server) handleSyncVolume(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	var req struct {
		Direction string `json:"direction"` // push, pull
		Endpoint  string `json:"endpoint"`
		Bucket    string `json:"bucket"`
		Region    string `json:"region"`
		AccessKey string `json:"access_key"`
		SecretKey string `json:"secret_key"`
		Key       string `json:"key"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		writeError(w, http.StatusBadRequest, err)
		return
	}
	if req.Endpoint == "" || req.Bucket == "" {
		writeError(w, http.StatusBadRequest, errors.New("endpoint and bucket are required"))
		return
	}
	if req.Key == "" {
		req.Key = "volumes/" + id + ".tar.gz"
	}
	s3 := &snapshot.S3Store{
		Endpoint:  req.Endpoint,
		Bucket:    req.Bucket,
		Region:    req.Region,
		AccessKey: req.AccessKey,
		SecretKey: req.SecretKey,
	}
	switch strings.ToLower(strings.TrimSpace(req.Direction)) {
	case "", "push":
		data, err := s.volumes.ExportTarBytes(id)
		if err != nil {
			writeMappedError(w, err)
			return
		}
		if err := s3.Put(r.Context(), req.Key, data); err != nil {
			writeError(w, http.StatusBadGateway, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"status": "pushed", "key": req.Key, "bytes": len(data)})
	case "pull":
		data, err := s3.Get(r.Context(), req.Key)
		if err != nil {
			writeError(w, http.StatusBadGateway, err)
			return
		}
		if err := s.volumes.ImportTarBytes(id, data); err != nil {
			writeMappedError(w, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"status": "pulled", "key": req.Key, "bytes": len(data)})
	default:
		writeError(w, http.StatusBadRequest, errors.New("direction must be push or pull"))
	}
}

func (s *Server) handleCreateVolumeSnapshot(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	var req struct {
		Label string `json:"label"`
	}
	if r.Body != nil && r.ContentLength != 0 {
		_ = json.NewDecoder(r.Body).Decode(&req)
	}
	snap, err := s.volumes.CreateSnapshot(id, req.Label)
	if err != nil {
		writeMappedError(w, err)
		return
	}
	writeJSON(w, http.StatusCreated, snap)
}

func (s *Server) handleListVolumeSnapshots(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{"snapshots": s.volumes.ListSnapshots(r.PathValue("id"))})
}

func (s *Server) handleRestoreVolumeSnapshot(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	var req struct {
		SnapshotID string `json:"snapshot_id"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil || req.SnapshotID == "" {
		writeError(w, http.StatusBadRequest, errors.New("snapshot_id is required"))
		return
	}
	if err := s.volumes.RestoreSnapshot(id, req.SnapshotID); err != nil {
		writeError(w, http.StatusNotFound, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "restored", "snapshot_id": req.SnapshotID})
}

func (s *Server) handleRunWorkflow(w http.ResponseWriter, r *http.Request) {
	var wf workflow.Workflow
	if err := json.NewDecoder(r.Body).Decode(&wf); err != nil {
		writeError(w, http.StatusBadRequest, err)
		return
	}
	rep, err := s.workflows.Run(r.Context(), wf)
	if err != nil {
		writeError(w, http.StatusBadRequest, err)
		return
	}
	s.audit.Record(audit.Event{Action: "workflow.run", Detail: wf.Name, Status: "ok", DurationMS: rep.DurationMS})
	writeJSON(w, http.StatusOK, rep)
}

func (s *Server) handleCreateSchedule(w http.ResponseWriter, r *http.Request) {
	var job schedule.Job
	if err := json.NewDecoder(r.Body).Decode(&job); err != nil {
		writeError(w, http.StatusBadRequest, err)
		return
	}
	created, err := s.schedules.Create(job)
	if err != nil {
		writeError(w, http.StatusBadRequest, err)
		return
	}
	writeJSON(w, http.StatusCreated, created)
}

func (s *Server) handleListSchedules(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{"schedules": s.schedules.List()})
}

func (s *Server) handleTriggerSchedule(w http.ResponseWriter, r *http.Request) {
	job, err := s.schedules.Trigger(r.Context(), r.PathValue("id"))
	if err != nil {
		writeMappedError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, job)
}

func (s *Server) handleDeleteSchedule(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if err := s.schedules.Delete(id); err != nil {
		writeMappedError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "deleted", "id": id})
}

func (s *Server) handlePkgCacheStats(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, s.pkgcache.Stats())
}

func (s *Server) handlePkgCacheGC(w http.ResponseWriter, r *http.Request) {
	var req struct {
		MaxAgeSec int `json:"max_age_sec"`
	}
	if r.Body != nil && r.ContentLength != 0 {
		_ = json.NewDecoder(r.Body).Decode(&req)
	}
	if req.MaxAgeSec <= 0 {
		req.MaxAgeSec = 86400
	}
	removed := s.pkgcache.GC(time.Duration(req.MaxAgeSec) * time.Second)
	writeJSON(w, http.StatusOK, map[string]any{"removed": removed})
}

func (s *Server) handleSnapshotsGC(w http.ResponseWriter, r *http.Request) {
	var req struct {
		MaxAgeSec int `json:"max_age_sec"`
	}
	if r.Body != nil && r.ContentLength != 0 {
		_ = json.NewDecoder(r.Body).Decode(&req)
	}
	if req.MaxAgeSec <= 0 {
		req.MaxAgeSec = 86400
	}
	removed := s.snaps.GC(time.Duration(req.MaxAgeSec) * time.Second)
	writeJSON(w, http.StatusOK, map[string]any{"removed": removed})
}

func (s *Server) handlePkgCachePut(w http.ResponseWriter, r *http.Request) {
	eco := r.PathValue("ecosystem")
	key := r.PathValue("key")
	data, err := io.ReadAll(io.LimitReader(r.Body, 64*1024*1024))
	if err != nil {
		writeError(w, http.StatusBadRequest, err)
		return
	}
	if err := s.pkgcache.Put(eco, key, data); err != nil {
		writeError(w, http.StatusBadRequest, err)
		return
	}
	writeJSON(w, http.StatusCreated, map[string]any{"ecosystem": eco, "key": key, "bytes": len(data)})
}

func (s *Server) handlePkgCacheGet(w http.ResponseWriter, r *http.Request) {
	eco := r.PathValue("ecosystem")
	key := r.PathValue("key")
	data, err := s.pkgcache.Get(eco, key)
	if err != nil {
		if errors.Is(err, pkgcache.ErrCacheMiss) {
			writeError(w, http.StatusNotFound, err)
			return
		}
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	w.Header().Set("Content-Type", "application/octet-stream")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(data)
}

func (s *Server) handlePkgCacheProxy(w http.ResponseWriter, r *http.Request) {
	eco := r.PathValue("ecosystem")
	key := r.PathValue("key")
	upstream := r.URL.Query().Get("upstream")
	if upstream == "" {
		switch strings.ToLower(eco) {
		case "pypi", "pip":
			upstream = "https://pypi.org/simple/" + key
		case "npm":
			upstream = "https://registry.npmjs.org/" + key
		case "go", "gomod":
			upstream = "https://proxy.golang.org/" + key
		}
	}
	data, hit, err := s.pkgcache.FetchThrough(r.Context(), eco, key, upstream)
	if err != nil {
		writeError(w, http.StatusBadGateway, err)
		return
	}
	if hit {
		w.Header().Set("X-CellBox-Cache", "HIT")
	} else {
		w.Header().Set("X-CellBox-Cache", "MISS")
	}
	w.Header().Set("Content-Type", "application/octet-stream")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(data)
}

func writeMappedError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, sandbox.ErrSandboxNotFound), errors.Is(err, snapshot.ErrSnapshotNotFound), errors.Is(err, snapshot.ErrTemplateNotFound), errors.Is(err, volume.ErrVolumeNotFound), errors.Is(err, vault.ErrSecretNotFound), errors.Is(err, schedule.ErrJobNotFound):
		writeError(w, http.StatusNotFound, err)
	case errors.Is(err, volume.ErrVolumeExists):
		writeError(w, http.StatusConflict, err)
	case errors.Is(err, sandbox.ErrInvalidRequest), errors.Is(err, sandbox.ErrUnsafePath):
		writeError(w, http.StatusBadRequest, err)
	case errors.Is(err, policy.ErrPolicyDenied):
		writeError(w, http.StatusForbidden, err)
	case errors.Is(err, sandbox.ErrMaxSandboxesReached):
		writeError(w, http.StatusTooManyRequests, err)
	default:
		writeError(w, http.StatusInternalServerError, err)
	}
}

func writeError(w http.ResponseWriter, status int, err error) {
	writeJSON(w, status, map[string]string{"error": err.Error()})
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

var _ io.Writer = (*sseWriter)(nil)
