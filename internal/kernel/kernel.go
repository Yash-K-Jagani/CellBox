package kernel

import (
	"context"
	"encoding/json"
	"fmt"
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
	sbMgr   *sandbox.Manager
	mu      sync.Mutex
	started map[string]bool // key: sandboxID + ":" + lang
}

// NewManager creates a stateful kernel Manager.
func NewManager(sbMgr *sandbox.Manager) *Manager {
	return &Manager{
		sbMgr:   sbMgr,
		started: make(map[string]bool),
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
	lang, port, err := normalizeLang(req.Language)
	if err != nil {
		return nil, err
	}

	if err := m.ensureStarted(ctx, req.SandboxID, lang, port); err != nil {
		return nil, err
	}

	payload, _ := json.Marshal(map[string]string{"code": req.Code})
	start := time.Now()
	timeout := req.Timeout
	if timeout <= 0 {
		timeout = sandbox.DefaultExecTimeout
	}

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

	var out struct {
		Stdout string `json:"stdout"`
		Stderr string `json:"stderr"`
		Error  string `json:"error"`
	}
	if err := json.Unmarshal([]byte(res.Stdout), &out); err != nil {
		return nil, fmt.Errorf("decode kernel response: %w (raw: %q)", err, res.Stdout)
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

func (m *Manager) ensureStarted(ctx context.Context, sbID, lang string, port int) error {
	key := sbID + ":" + lang
	m.mu.Lock()
	already := m.started[key]
	m.mu.Unlock()
	if already {
		return nil
	}

	var scriptPath, scriptBody, launchCmd string
	if lang == "python" {
		scriptPath = "/tmp/_cellbox_py_kernel.py"
		scriptBody = pyKernelScript
		launchCmd = fmt.Sprintf("nohup python3 -u %s %d >/tmp/_cellbox_py_kernel.log 2>&1 &", scriptPath, port)
	} else {
		scriptPath = "/tmp/_cellbox_js_kernel.js"
		scriptBody = jsKernelScript
		launchCmd = fmt.Sprintf("nohup node %s %d >/tmp/_cellbox_js_kernel.log 2>&1 &", scriptPath, port)
	}

	if err := m.sbMgr.WriteFile(ctx, sbID, scriptPath, []byte(scriptBody), 0o600); err != nil {
		return fmt.Errorf("write kernel script: %w", err)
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
		return fmt.Errorf("start %s kernel: %w", lang, err)
	}
	if res.ExitCode != 0 {
		return fmt.Errorf("start %s kernel failed (exit %d): %s", lang, res.ExitCode, res.Stderr)
	}

	m.mu.Lock()
	m.started[key] = true
	m.mu.Unlock()
	return nil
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
