package kernel

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"strings"
	"sync"
	"time"

	"cellbox/internal/sandbox"
)

const (
	pyKernelPort   = 19876
	nodeKernelPort = 19877
)

// ExecRequest runs code inside a persistent stateful kernel for a sandbox.
type ExecRequest struct {
	SandboxID string        `json:"sandbox_id"`
	Language  string        `json:"language"`
	Code      string        `json:"code"`
	Timeout   time.Duration `json:"timeout,omitempty"`
}

// ExecResult holds the output of a stateful kernel execution.
type ExecResult struct {
	SandboxID string        `json:"sandbox_id"`
	Language  string        `json:"language"`
	Stdout    string        `json:"stdout"`
	Stderr    string        `json:"stderr"`
	Error     string        `json:"error,omitempty"`
	Duration  time.Duration `json:"duration"`
}

// Manager manages stateful Python and Node.js REPL kernels inside sandboxes.
type Manager struct {
	sbMgr      *sandbox.Manager
	mu         sync.Mutex
	ports      map[string]int         // key: sandboxID + ":" + lang -> port
	localProcs map[string]*os.Process // key: sandboxID + ":" + lang -> local OS process
	httpClient *http.Client
}

// NewManager creates a stateful kernel Manager.
func NewManager(sbMgr *sandbox.Manager) *Manager {
	return &Manager{
		sbMgr:      sbMgr,
		ports:      make(map[string]int),
		localProcs: make(map[string]*os.Process),
		httpClient: &http.Client{
			Timeout: 30 * time.Second,
			Transport: &http.Transport{
				MaxIdleConns:    32,
				IdleConnTimeout: 60 * time.Second,
			},
		},
	}
}

func normalizeLang(lang string) (string, int, error) {
	switch strings.ToLower(strings.TrimSpace(lang)) {
	case "python", "py":
		return "python", pyKernelPort, nil
	case "javascript", "js", "node":
		return "javascript", nodeKernelPort, nil
	default:
		return "", 0, fmt.Errorf("%w: unsupported kernel language %q (supported: python, javascript)", sandbox.ErrInvalidRequest, lang)
	}
}

// Exec executes code in a persistent REPL kernel, starting the kernel on first use.
func (m *Manager) Exec(ctx context.Context, req ExecRequest) (*ExecResult, error) {
	if req.SandboxID == "" {
		return nil, fmt.Errorf("%w: sandbox_id is required", sandbox.ErrInvalidRequest)
	}
	if strings.TrimSpace(req.Code) == "" {
		return nil, fmt.Errorf("%w: code must not be empty", sandbox.ErrInvalidRequest)
	}
	lang, defaultPort, err := normalizeLang(req.Language)
	if err != nil {
		return nil, err
	}

	port, err := m.ensureStarted(ctx, req.SandboxID, lang, defaultPort)
	if err != nil {
		return nil, err
	}

	payload, _ := json.Marshal(map[string]string{"code": req.Code})
	start := time.Now()
	timeout := req.Timeout
	if timeout <= 0 {
		timeout = sandbox.DefaultExecTimeout
	}

	var out struct {
		Stdout string `json:"stdout"`
		Stderr string `json:"stderr"`
		Error  string `json:"error"`
	}

	if m.isHostDriver() {
		reqCtx, cancel := context.WithTimeout(ctx, timeout)
		defer cancel()
		httpReq, err := http.NewRequestWithContext(reqCtx, http.MethodPost, fmt.Sprintf("http://127.0.0.1:%d/exec", port), bytes.NewReader(payload))
		if err != nil {
			return nil, err
		}
		httpReq.Header.Set("Content-Type", "application/json")
		resp, err := m.httpClient.Do(httpReq)
		if err != nil {
			return nil, fmt.Errorf("local kernel exec: %w", err)
		}
		defer resp.Body.Close()
		raw, _ := io.ReadAll(resp.Body)
		if err := json.Unmarshal(raw, &out); err != nil {
			return nil, fmt.Errorf("decode kernel response: %w (raw: %q)", err, string(raw))
		}
	} else {
		res, err := m.sbMgr.Exec(ctx, req.SandboxID, sandbox.ExecRequest{
			Cmd:     []string{"curl", "-sS", "-X", "POST", "-H", "Content-Type: application/json", "--data-binary", "@-", fmt.Sprintf("http://127.0.0.1:%d/exec", port)},
			Stdin:   string(payload),
			Timeout: timeout,
		})
		if err != nil {
			return nil, fmt.Errorf("kernel exec: %w", err)
		}
		if res.ExitCode != 0 {
			return nil, fmt.Errorf("kernel request failed (exit %d): %s", res.ExitCode, strings.TrimSpace(res.Stderr))
		}
		if err := json.Unmarshal([]byte(res.Stdout), &out); err != nil {
			return nil, fmt.Errorf("decode kernel response: %w (raw: %q)", err, res.Stdout)
		}
	}

	return &ExecResult{
		SandboxID: req.SandboxID,
		Language:  lang,
		Stdout:    out.Stdout,
		Stderr:    out.Stderr,
		Error:     out.Error,
		Duration:  time.Since(start),
	}, nil
}

func freePort() (int, error) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return 0, err
	}
	port := ln.Addr().(*net.TCPAddr).Port
	_ = ln.Close()
	return port, nil
}

func (m *Manager) ensureStarted(ctx context.Context, sbID, lang string, defaultPort int) (int, error) {
	key := sbID + ":" + lang
	m.mu.Lock()
	if port, ok := m.ports[key]; ok {
		m.mu.Unlock()
		return port, nil
	}
	m.mu.Unlock()

	port := defaultPort
	var scriptName, scriptBody string
	if lang == "python" {
		scriptName = ".cellbox_py_kernel.py"
		scriptBody = pyKernelScript
	} else {
		scriptName = ".cellbox_js_kernel.js"
		scriptBody = jsKernelScript
	}
	scriptPath := "/workspace/" + scriptName

	if err := m.sbMgr.WriteFile(ctx, sbID, scriptPath, []byte(scriptBody), 0o600); err != nil {
		return 0, fmt.Errorf("write kernel script: %w", err)
	}

	if m.isHostDriver() {
		var err error
		port, err = freePort()
		if err != nil {
			return 0, fmt.Errorf("allocate local kernel port: %w", err)
		}
		bin := "python3"
		args := []string{"-u", scriptName, fmt.Sprintf("%d", port)}
		if lang != "python" {
			bin = "node"
			args = []string{scriptName, fmt.Sprintf("%d", port)}
		}
		cmd := exec.Command(bin, args...)
		if wsProvider, ok := m.sbMgr.Driver().(interface{ WorkspaceDir(string) string }); ok {
			if dir := wsProvider.WorkspaceDir(sbID); dir != "" {
				cmd.Dir = dir
			}
		}
		if err := cmd.Start(); err != nil {
			return 0, fmt.Errorf("start local %s kernel: %w", lang, err)
		}

		deadline := time.Now().Add(10 * time.Second)
		for time.Now().Before(deadline) {
			resp, hErr := m.httpClient.Get(fmt.Sprintf("http://127.0.0.1:%d/health", port))
			if hErr == nil {
				_ = resp.Body.Close()
				m.mu.Lock()
				m.ports[key] = port
				m.localProcs[key] = cmd.Process
				m.mu.Unlock()
				return port, nil
			}
			time.Sleep(25 * time.Millisecond)
		}
		_ = cmd.Process.Kill()
		return 0, fmt.Errorf("local %s kernel did not become healthy on port %d", lang, port)
	}

	launchCmd := fmt.Sprintf("nohup python3 -u %s %d >/tmp/_cellbox_py_kernel.log 2>&1 &", scriptName, port)
	if lang != "python" {
		launchCmd = fmt.Sprintf("nohup node %s %d >/tmp/_cellbox_js_kernel.log 2>&1 &", scriptName, port)
	}

	// Start background server and poll localhost until ready (up to ~2s).
	waitScript := fmt.Sprintf(`%s
for i in $(seq 1 20); do
  if curl -sS http://127.0.0.1:%d/health >/dev/null 2>&1; then exit 0; fi
  sleep 0.1
done
exit 1`, launchCmd, port)

	res, err := m.sbMgr.Exec(ctx, sbID, sandbox.ExecRequest{
		Shell:   waitScript,
		Timeout: 10 * time.Second,
	})
	if err != nil {
		return 0, fmt.Errorf("start %s kernel: %w", lang, err)
	}
	if res.ExitCode != 0 {
		return 0, fmt.Errorf("start %s kernel failed (exit %d): %s", lang, res.ExitCode, res.Stderr)
	}

	m.mu.Lock()
	m.ports[key] = port
	m.mu.Unlock()
	return port, nil
}

func (m *Manager) isHostDriver() bool {
	name := m.sbMgr.Driver().Name()
	return name == "local" || name == "osbox"
}

// StopSandbox kills any local kernel processes associated with sandboxID.
func (m *Manager) StopSandbox(sandboxID string) {
	prefix := sandboxID + ":"
	m.mu.Lock()
	var procs []*os.Process
	for k, p := range m.localProcs {
		if strings.HasPrefix(k, prefix) {
			procs = append(procs, p)
			delete(m.localProcs, k)
			delete(m.ports, k)
		}
	}
	m.mu.Unlock()
	for _, p := range procs {
		if p != nil {
			_ = p.Kill()
			_, _ = p.Wait()
		}
	}
}

const pyKernelScript = `import contextlib, io, json, sys, traceback
from http.server import BaseHTTPRequestHandler, HTTPServer

NS = {"__name__": "__main__"}

class Handler(BaseHTTPRequestHandler):
    def log_message(self, *args): pass
    def do_GET(self):
        self.send_response(200)
        self.end_headers()
        self.wfile.write(b"ok")
    def do_POST(self):
        length = int(self.headers.get("Content-Length", "0"))
        body = json.loads(self.rfile.read(length).decode("utf-8"))
        code = body.get("code", "")
        out_buf, err_buf = io.StringIO(), io.StringIO()
        err_msg = ""
        try:
            with contextlib.redirect_stdout(out_buf), contextlib.redirect_stderr(err_buf):
                exec(compile(code, "<cellbox>", "exec"), NS)
        except Exception:
            err_msg = traceback.format_exc()
        resp = json.dumps({"stdout": out_buf.getvalue(), "stderr": err_buf.getvalue(), "error": err_msg}).encode("utf-8")
        self.send_response(200)
        self.send_header("Content-Type", "application/json")
        self.end_headers()
        self.wfile.write(resp)

HTTPServer(("127.0.0.1", int(sys.argv[1])), Handler).serve_forever()
`

const jsKernelScript = `const http = require("http");
const vm = require("vm");
const util = require("util");

const ctx = vm.createContext({ console: {}, process, Buffer, setTimeout, clearTimeout });

const server = http.createServer((req, res) => {
  if (req.method === "GET") {
    res.writeHead(200);
    return res.end("ok");
  }
  let data = "";
  req.on("data", c => data += c);
  req.on("end", () => {
    let stdout = "", stderr = "", error = "";
    ctx.console = {
      log: (...a) => { stdout += util.format(...a) + "\n"; },
      error: (...a) => { stderr += util.format(...a) + "\n"; },
      warn: (...a) => { stderr += util.format(...a) + "\n"; },
    };
    try {
      const { code } = JSON.parse(data || "{}");
      const val = vm.runInContext(code || "", ctx);
      if (val !== undefined && stdout === "") {
        stdout = util.inspect(val) + "\n";
      }
    } catch (e) {
      error = e && e.stack ? e.stack : String(e);
    }
    res.writeHead(200, { "Content-Type": "application/json" });
    res.end(JSON.stringify({ stdout, stderr, error }));
  });
});

server.listen(parseInt(process.argv[2], 10), "127.0.0.1");
`
