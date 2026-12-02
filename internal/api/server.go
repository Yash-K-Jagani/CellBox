package api

import (
	"encoding/json"
	"errors"
	"net/http"
	"time"

	"cellbox/internal/interpreter"
	"cellbox/internal/pool"
	"cellbox/internal/sandbox"
	"cellbox/internal/snapshot"
)

// Server exposes CellBox over HTTP/JSON.
type Server struct {
	mgr    *sandbox.Manager
	pool   *pool.Pool
	runner *interpreter.Runner
	snaps  *snapshot.Manager
	mux    *http.ServeMux
}

// NewServer creates an HTTP API server wired to the CellBox subsystems.
func NewServer(mgr *sandbox.Manager, p *pool.Pool, runner *interpreter.Runner, snaps *snapshot.Manager) *Server {
	s := &Server{
		mgr:    mgr,
		pool:   p,
		runner: runner,
		snaps:  snaps,
		mux:    http.NewServeMux(),
	}
	s.routes()
	return s
}

func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	s.mux.ServeHTTP(w, r)
}

func (s *Server) routes() {
	s.mux.HandleFunc("GET /healthz", s.handleHealth)
	s.mux.HandleFunc("POST /v1/sandboxes", s.handleCreateSandbox)
	s.mux.HandleFunc("GET /v1/sandboxes", s.handleListSandboxes)
	s.mux.HandleFunc("GET /v1/sandboxes/{id}", s.handleGetSandbox)
	s.mux.HandleFunc("DELETE /v1/sandboxes/{id}", s.handleDestroySandbox)
	s.mux.HandleFunc("POST /v1/sandboxes/{id}/exec", s.handleExec)
	s.mux.HandleFunc("POST /v1/sandboxes/{id}/files", s.handleWriteFile)
	s.mux.HandleFunc("GET /v1/sandboxes/{id}/files", s.handleReadOrListFile)
	s.mux.HandleFunc("POST /v1/sandboxes/{id}/snapshots", s.handleCreateSnapshot)
	s.mux.HandleFunc("GET /v1/sandboxes/{id}/snapshots", s.handleListSnapshots)
	s.mux.HandleFunc("POST /v1/sandboxes/{id}/snapshots/{snapId}/restore", s.handleRestoreSnapshot)
	s.mux.HandleFunc("POST /v1/code/run", s.handleRunCode)
}

func (s *Server) handleHealth(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{
		"status": "ok",
		"driver": s.mgr.Driver().Name(),
	})
}

func (s *Server) handleCreateSandbox(w http.ResponseWriter, r *http.Request) {
	var cfg sandbox.SandboxConfig
	if r.Body != nil && r.ContentLength != 0 {
		if err := json.NewDecoder(r.Body).Decode(&cfg); err != nil {
			writeError(w, http.StatusBadRequest, err)
			return
		}
	}

	var sb *sandbox.Sandbox
	var err error
	if s.pool != nil {
		sb, err = s.pool.Acquire(r.Context(), cfg)
	} else {
		sb, err = s.mgr.Create(r.Context(), cfg)
	}
	if err != nil {
		writeError(w, http.StatusInternalServerError, err)
		return
	}
	writeJSON(w, http.StatusCreated, sb)
}

func (s *Server) handleListSandboxes(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, map[string]any{
		"sandboxes": s.mgr.List(),
	})
}

func (s *Server) handleGetSandbox(w http.ResponseWriter, r *http.Request) {
	sb, err := s.mgr.Get(r.PathValue("id"))
	if err != nil {
		writeMappedError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, sb)
}

func (s *Server) handleDestroySandbox(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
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
	writeJSON(w, http.StatusOK, map[string]string{"status": "destroyed", "id": id})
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

	res, err := s.mgr.Exec(r.Context(), r.PathValue("id"), execReq)
	if err != nil {
		writeMappedError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, res)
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
	if err := s.mgr.WriteFile(r.Context(), r.PathValue("id"), req.Path, []byte(req.Content), req.Mode); err != nil {
		writeMappedError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]string{"status": "ok", "path": req.Path})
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
	snap, err := s.snaps.Create(r.Context(), r.PathValue("id"), body.Label)
	if err != nil {
		writeMappedError(w, err)
		return
	}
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
	writeJSON(w, http.StatusOK, map[string]string{"status": "restored", "snapshot_id": snapID})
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
		writeMappedError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, res)
}

func writeMappedError(w http.ResponseWriter, err error) {
	switch {
	case errors.Is(err, sandbox.ErrSandboxNotFound), errors.Is(err, snapshot.ErrSnapshotNotFound):
		writeError(w, http.StatusNotFound, err)
	case errors.Is(err, sandbox.ErrInvalidRequest):
		writeError(w, http.StatusBadRequest, err)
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
