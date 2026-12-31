package interpreter

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"
)

type fastWorker struct {
	lang   string
	port   int
	url    string
	dir    string
	cmd    *exec.Cmd
	stdin  io.WriteCloser
	stdout *bufio.Reader
	mu     sync.Mutex
}

type fastExecReq struct {
	Code string `json:"code"`
	TS   bool   `json:"ts,omitempty"`
	Mode string `json:"mode,omitempty"`
}

// FastPool maintains pre-warmed isolated worker processes for sub-10ms code execution.
type FastPool struct {
	mu      sync.Mutex
	idle    map[string][]*fastWorker
	notify  chan struct{}
	size    int
	closed  bool
	client  *http.Client
	langs   []string
	wg      sync.WaitGroup
}

// NewFastPool creates a FastPool pre-warming `sizePerLang` workers per fast language.
func NewFastPool(sizePerLang int) *FastPool {
	if sizePerLang <= 0 {
		sizePerLang = 2
	}
	return &FastPool{
		idle:   make(map[string][]*fastWorker),
		notify: make(chan struct{}, 32),
		size:   sizePerLang,
		langs: []string{"python", "javascript", "typescript", "powershell", "ruby", "php", "perl", "java", "bash", "sh"},
		client: &http.Client{
			Timeout: 60 * time.Second,
			Transport: &http.Transport{
				MaxIdleConns:        64,
				MaxIdleConnsPerHost: 16,
				IdleConnTimeout:     90 * time.Second,
			},
		},
	}
}

// Start pre-warms workers asynchronously in the background.
func (fp *FastPool) Start() {
	for _, lang := range fp.langs {
		for i := 0; i < fp.size; i++ {
			fp.replenishAsync(lang)
		}
	}
}

// Close shuts down all idle fast workers and removes their temp directories.
func (fp *FastPool) Close() {
	fp.mu.Lock()
	fp.closed = true
	var all []*fastWorker
	for k, list := range fp.idle {
		all = append(all, list...)
		delete(fp.idle, k)
	}
	fp.mu.Unlock()

	for _, w := range all {
		fp.killWorker(w)
	}

	done := make(chan struct{})
	go func() {
		fp.wg.Wait()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(500 * time.Millisecond):
	}
}

func (fp *FastPool) Supports(canonicalLang string) bool {
	switch canonicalLang {
	case "sql", "markdown", "math", "regex", "csv", "json", "xml", "toml", "diff", "ini", "crypto", "html":
		return true
	}
	for _, l := range fp.langs {
		if l == canonicalLang {
			return true
		}
	}
	return false
}

// Run executes code in a pre-warmed isolated worker, returning (result, handled, err).
func (fp *FastPool) Run(ctx context.Context, canonicalLang, code string, timeout time.Duration) (*CodeResult, bool, error) {
	if !fp.Supports(canonicalLang) {
		return nil, false, nil
	}

	workerLang := canonicalLang
	pyMode := ""
	switch canonicalLang {
	case "sql", "markdown", "math", "regex", "csv", "json", "xml", "toml", "diff", "ini", "crypto", "html":
		workerLang = "python"
		pyMode = canonicalLang
	}

	w := fp.pop(workerLang)
	if w == nil {
		// Wait on worker return notification (instant wakeup vs 3ms sleep polling).
		fp.replenishAsync(workerLang)
		timer := time.NewTimer(150 * time.Millisecond)
		defer timer.Stop()
		for w == nil {
			select {
			case <-fp.notify:
				w = fp.pop(workerLang)
			case <-timer.C:
				w = fp.pop(workerLang)
				goto doneWait
			case <-ctx.Done():
				return nil, true, ctx.Err()
			}
		}
	doneWait:
		if w == nil {
			return nil, false, nil
		}
	}

	start := time.Now()
	if timeout <= 0 {
		timeout = 30 * time.Second
	}

	if workerLang == "bash" || workerLang == "sh" {
		return fp.runShellPipe(ctx, w, canonicalLang, code, timeout, start)
	}

	reqCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	payload, _ := json.Marshal(fastExecReq{
		Code: code,
		TS:   canonicalLang == "typescript",
		Mode: pyMode,
	})
	url := w.url
	if url == "" {
		url = fmt.Sprintf("http://127.0.0.1:%d/exec", w.port)
	}
	req, err := http.NewRequestWithContext(reqCtx, http.MethodPost, url, bytes.NewReader(payload))
	if err != nil {
		fp.pushOrKill(w)
		return nil, true, err
	}
	req.Header.Set("Content-Type", "application/json")

	resp, err := fp.client.Do(req)
	if err != nil {
		// Worker timed out or crashed -> kill and replace asynchronously.
		timedOut := reqCtx.Err() == context.DeadlineExceeded
		go fp.killWorker(w)
		fp.replenishAsync(canonicalLang)
		if timedOut {
			return &CodeResult{
				SandboxID: "fast-" + canonicalLang,
				Language:  canonicalLang,
				ExitCode:  -1,
				Duration:  time.Since(start),
				TimedOut:  true,
			}, true, nil
		}
		return nil, false, nil // Fall back gracefully if worker died mid-request
	}
	defer resp.Body.Close()

	var out struct {
		ExitCode int    `json:"exit_code"`
		Stdout   string `json:"stdout"`
		Stderr   string `json:"stderr"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		go fp.killWorker(w)
		fp.replenishAsync(canonicalLang)
		return nil, false, nil
	}

	// Return healthy worker to pool.
	fp.pushOrKill(w)

	return &CodeResult{
		SandboxID: "fast-" + canonicalLang,
		Language:  canonicalLang,
		ExitCode:  out.ExitCode,
		Stdout:    out.Stdout,
		Stderr:    out.Stderr,
		Duration:  time.Since(start),
		TimedOut:  false,
	}, true, nil
}

func (fp *FastPool) runShellPipe(ctx context.Context, w *fastWorker, lang, code string, timeout time.Duration, start time.Time) (*CodeResult, bool, error) {
	marker := fmt.Sprintf("__CB_DONE_%d__", time.Now().UnixNano())
	// Use brace group { ...; } instead of (...) subshell to avoid costly MSYS2 fork() on Windows,
	// while saving/restoring PWD so directory changes don't leak across calls.
	script := fmt.Sprintf("_cb_pwd=\"$PWD\"\n{\n%s\n}\n_cb_ec=$?\ncd \"$_cb_pwd\" 2>/dev/null || true\nprintf '\\n%s:%%d\\n' $_cb_ec\n", code, marker)

	type pipeResult struct {
		out      string
		exitCode int
		err      error
	}
	ch := make(chan pipeResult, 1)
	go func() {
		w.mu.Lock()
		defer w.mu.Unlock()
		if _, err := io.WriteString(w.stdin, script); err != nil {
			ch <- pipeResult{err: err}
			return
		}
		var buf strings.Builder
		for {
			line, err := w.stdout.ReadString('\n')
			if strings.HasPrefix(line, marker+":") {
				codeStr := strings.TrimSpace(strings.TrimPrefix(line, marker+":"))
				ec, _ := strconv.Atoi(codeStr)
				ch <- pipeResult{out: strings.TrimSuffix(buf.String(), "\n"), exitCode: ec}
				return
			}
			buf.WriteString(line)
			if err != nil {
				ch <- pipeResult{err: err}
				return
			}
		}
	}()

	select {
	case <-ctx.Done():
		go fp.killWorker(w)
		fp.replenishAsync(lang)
		return &CodeResult{SandboxID: "fast-" + lang, Language: lang, ExitCode: -1, Duration: time.Since(start), TimedOut: true}, true, nil
	case <-time.After(timeout):
		go fp.killWorker(w)
		fp.replenishAsync(lang)
		return &CodeResult{SandboxID: "fast-" + lang, Language: lang, ExitCode: -1, Duration: time.Since(start), TimedOut: true}, true, nil
	case r := <-ch:
		if r.err != nil {
			go fp.killWorker(w)
			fp.replenishAsync(lang)
			return nil, false, nil
		}
		fp.pushOrKill(w)
		return &CodeResult{
			SandboxID: "fast-" + lang,
			Language:  lang,
			ExitCode:  r.exitCode,
			Stdout:    r.out,
			Duration:  time.Since(start),
		}, true, nil
	}
}

func (fp *FastPool) pop(lang string) *fastWorker {
	fp.mu.Lock()
	defer fp.mu.Unlock()
	list := fp.idle[lang]
	if len(list) == 0 {
		return nil
	}
	w := list[len(list)-1]
	fp.idle[lang] = list[:len(list)-1]
	return w
}

func (fp *FastPool) pushOrKill(w *fastWorker) {
	fp.mu.Lock()
	if fp.closed || len(fp.idle[w.lang]) >= fp.size {
		fp.mu.Unlock()
		fp.killWorker(w)
		return
	}
	fp.idle[w.lang] = append(fp.idle[w.lang], w)
	fp.mu.Unlock()
	select {
	case fp.notify <- struct{}{}:
	default:
	}
}

func (fp *FastPool) replenishAsync(lang string) {
	fp.mu.Lock()
	if fp.closed {
		fp.mu.Unlock()
		return
	}
	fp.wg.Add(1)
	fp.mu.Unlock()

	go func() {
		defer fp.wg.Done()
		w, err := fp.spawnWorker(lang)
		if err != nil {
			return
		}
		fp.pushOrKill(w)
	}()
}

func (fp *FastPool) spawnWorker(lang string) (*fastWorker, error) {
	dir, err := os.MkdirTemp("", "cellbox-fast-"+lang+"-")
	if err != nil {
		return nil, err
	}

	if lang == "bash" || lang == "sh" {
		bin := lang
		if runtime.GOOS == "windows" {
			bin = resolveWinShell(lang)
		}
		var args []string
		if lang == "bash" {
			args = []string{"--norc", "--noprofile"}
		}
		cmd := exec.Command(bin, args...)
		cmd.Dir = dir
		stdin, err := cmd.StdinPipe()
		if err != nil {
			_ = os.RemoveAll(dir)
			return nil, err
		}
		stdoutPipe, err := cmd.StdoutPipe()
		if err != nil {
			_ = os.RemoveAll(dir)
			return nil, err
		}
		cmd.Stderr = cmd.Stdout
		if err := cmd.Start(); err != nil {
			_ = os.RemoveAll(dir)
			return nil, err
		}
		return &fastWorker{
			lang:   lang,
			dir:    dir,
			cmd:    cmd,
			stdin:  stdin,
			stdout: bufio.NewReader(stdoutPipe),
		}, nil
	}

	port, err := allocFreePort()
	if err != nil {
		_ = os.RemoveAll(dir)
		return nil, err
	}

	var scriptName, scriptBody string
	var cmd *exec.Cmd
	switch lang {
	case "python":
		scriptName = "worker.py"
		scriptBody = fastPyWorker
		cmd = exec.Command("python3", "-u", scriptName, fmt.Sprintf("%d", port))
	case "javascript", "typescript":
		scriptName = "worker.js"
		scriptBody = fastJSWorker
		cmd = exec.Command("node", scriptName, fmt.Sprintf("%d", port))
	case "powershell":
		scriptName = "worker.ps1"
		scriptBody = fastPwshWorker
		cmd = exec.Command("pwsh", "-NoProfile", "-NonInteractive", "-File", scriptName, fmt.Sprintf("%d", port))
	case "ruby":
		scriptName = "worker.rb"
		scriptBody = fastRubyWorker
		cmd = exec.Command("ruby", scriptName, fmt.Sprintf("%d", port))
	case "php":
		scriptName = "worker.php"
		scriptBody = fastPHPWorker
		cmd = exec.Command("php", "-S", fmt.Sprintf("127.0.0.1:%d", port), scriptName)
	case "perl":
		scriptName = "worker.pl"
		scriptBody = fastPerlWorker
		cmd = exec.Command("perl", scriptName, fmt.Sprintf("%d", port))
	case "java":
		scriptName = "CellBoxJavaWorker.java"
		scriptBody = fastJavaWorker
		cmd = exec.Command("java", scriptName, fmt.Sprintf("%d", port))
	default:
		_ = os.RemoveAll(dir)
		return nil, fmt.Errorf("unsupported fast worker lang: %s", lang)
	}

	if err := os.WriteFile(filepath.Join(dir, scriptName), []byte(scriptBody), 0o600); err != nil {
		_ = os.RemoveAll(dir)
		return nil, err
	}
	cmd.Dir = dir
	if err := cmd.Start(); err != nil {
		_ = os.RemoveAll(dir)
		return nil, err
	}

	w := &fastWorker{
		lang: lang,
		port: port,
		url:  fmt.Sprintf("http://127.0.0.1:%d/exec", port),
		dir:  dir,
		cmd:  cmd,
	}
	deadline := time.Now().Add(5 * time.Second)
	healthURL := fmt.Sprintf("http://127.0.0.1:%d/health", port)
	for time.Now().Before(deadline) {
		resp, err := fp.client.Get(healthURL)
		if err == nil {
			_, _ = io.Copy(io.Discard, resp.Body)
			_ = resp.Body.Close()
			return w, nil
		}
		time.Sleep(5 * time.Millisecond)
	}
	fp.killWorker(w)
	return nil, fmt.Errorf("fast worker %s failed to become healthy", lang)
}

func (fp *FastPool) killWorker(w *fastWorker) {
	if w.cmd != nil && w.cmd.Process != nil {
		_ = w.cmd.Process.Kill()
		_, _ = w.cmd.Process.Wait()
	}
	if w.dir != "" {
		// Retry briefly on Windows if OS handle release lags by a few ms.
		for i := 0; i < 5; i++ {
			if err := os.RemoveAll(w.dir); err == nil {
				break
			}
			time.Sleep(20 * time.Millisecond)
		}
	}
}

func allocFreePort() (int, error) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return 0, err
	}
	p := ln.Addr().(*net.TCPAddr).Port
	_ = ln.Close()
	return p, nil
}

const fastPyWorker = `import base64, configparser, contextlib, csv, decimal, difflib, hashlib, html, io, json, math, re, sqlite3, statistics, sys, tomllib, traceback, xml.etree.ElementTree as ET
from http.server import BaseHTTPRequestHandler, HTTPServer

class Handler(BaseHTTPRequestHandler):
    protocol_version = "HTTP/1.1"
    def log_message(self, *args): pass
    def do_GET(self):
        self.send_response(200)
        self.send_header("Content-Length", "2")
        self.end_headers()
        self.wfile.write(b"ok")
    def do_POST(self):
        length = int(self.headers.get("Content-Length", "0"))
        body = json.loads(self.rfile.read(length).decode("utf-8"))
        code = body.get("code", "")
        mode = body.get("mode", "")
        out_buf, err_buf = io.StringIO(), io.StringIO()
        exit_code = 0
        if mode == "sql":
            try:
                con = sqlite3.connect(":memory:")
                cur = con.cursor()
                stmts = [s.strip() for s in code.split(";") if s.strip()]
                last_rows = None
                for st in stmts:
                    cur.execute(st)
                    if cur.description:
                        cols = [d[0] for d in cur.description]
                        last_rows = [dict(zip(cols, r)) for r in cur.fetchall()]
                out_buf.write(json.dumps(last_rows if last_rows is not None else {"rows_affected": cur.rowcount}) + "\n")
                con.close()
            except Exception as e:
                exit_code = 1
                err_buf.write(str(e) + "\n")
        elif mode == "markdown":
            s = re.sub(r'^### (.+)$', r'<h3>\1</h3>', code, flags=re.M)
            s = re.sub(r'^## (.+)$', r'<h2>\1</h2>', s, flags=re.M)
            s = re.sub(r'^# (.+)$', r'<h1>\1</h1>', s, flags=re.M)
            s = re.sub(r'\*\*(.+?)\*\*', r'<b>\1</b>', s)
            out_buf.write(s + "\n")
        elif mode == "math":
            try:
                env = {"__builtins__": {}, "math": math, "Decimal": decimal.Decimal, "mean": statistics.mean, "median": statistics.median, "sqrt": math.sqrt, "sin": math.sin, "cos": math.cos, "pi": math.pi, "e": math.e, "sum": sum, "abs": abs, "round": round, "min": min, "max": max, "pow": pow}
                val = eval(code.strip(), env, {})
                out_buf.write(json.dumps({"result": val}) + "\n")
            except Exception as e:
                exit_code = 1
                err_buf.write(str(e) + "\n")
        elif mode == "regex":
            try:
                lines = code.split("\n", 1)
                pat = lines[0]
                text = lines[1] if len(lines) > 1 else ""
                matches = [m.group(0) if not m.groups() else list(m.groups()) for m in re.finditer(pat, text)]
                out_buf.write(json.dumps({"count": len(matches), "matches": matches}) + "\n")
            except Exception as e:
                exit_code = 1
                err_buf.write(str(e) + "\n")
        elif mode == "csv":
            try:
                rows = list(csv.DictReader(io.StringIO(code.strip())))
                out_buf.write(json.dumps({"count": len(rows), "rows": rows}) + "\n")
            except Exception as e:
                exit_code = 1
                err_buf.write(str(e) + "\n")
        elif mode == "json":
            try:
                lines = code.strip().split("\n", 1)
                if len(lines) == 2 and not lines[0].lstrip().startswith(("{", "[")):
                    q, raw = lines[0].strip(), lines[1]
                else:
                    q, raw = ".", code
                obj = json.loads(raw)
                if q not in ("", "."):
                    for part in [p for p in q.strip(".").split(".") if p]:
                        if "[" in part and part.endswith("]"):
                            k, idx = part[:-1].split("[", 1)
                            if k: obj = obj[k]
                            obj = obj[int(idx)]
                        else:
                            obj = obj[int(part)] if isinstance(obj, list) else obj[part]
                out_buf.write(json.dumps(obj, indent=2) + "\n")
            except Exception as e:
                exit_code = 1
                err_buf.write(str(e) + "\n")
        elif mode == "toml":
            try:
                out_buf.write(json.dumps(tomllib.loads(code), indent=2) + "\n")
            except Exception as e:
                exit_code = 1
                err_buf.write(str(e) + "\n")
        elif mode == "xml":
            try:
                def elem_to_dict(el):
                    d = {"tag": el.tag}
                    if el.attrib: d["attrib"] = dict(el.attrib)
                    txt = (el.text or "").strip()
                    if txt: d["text"] = txt
                    children = [elem_to_dict(c) for c in el]
                    if children: d["children"] = children
                    return d
                out_buf.write(json.dumps(elem_to_dict(ET.fromstring(code.strip())), indent=2) + "\n")
            except Exception as e:
                exit_code = 1
                err_buf.write(str(e) + "\n")
        elif mode == "diff":
            try:
                parts = code.split("---CELLBOX_DIFF---", 1)
                a = parts[0].splitlines(keepends=True)
                b = (parts[1] if len(parts) > 1 else "").splitlines(keepends=True)
                out_buf.write("".join(difflib.unified_diff(a, b, fromfile="a", tofile="b")))
            except Exception as e:
                exit_code = 1
                err_buf.write(str(e) + "\n")
        elif mode == "ini":
            try:
                cp = configparser.ConfigParser()
                cp.read_string(code)
                out_buf.write(json.dumps({s: dict(cp[s]) for s in cp.sections()}, indent=2) + "\n")
            except Exception as e:
                exit_code = 1
                err_buf.write(str(e) + "\n")
        elif mode == "crypto":
            try:
                lines = code.strip().split("\n", 1)
                op = lines[0].strip().lower()
                data = (lines[1] if len(lines) > 1 else "").encode("utf-8")
                if op == "sha256": res = hashlib.sha256(data).hexdigest()
                elif op == "sha512": res = hashlib.sha512(data).hexdigest()
                elif op == "md5": res = hashlib.md5(data).hexdigest()
                elif op == "b64encode": res = base64.b64encode(data).decode("ascii")
                elif op == "b64decode": res = base64.b64decode(data).decode("utf-8", errors="replace")
                else: raise ValueError("unsupported op: " + op)
                out_buf.write(json.dumps({"op": op, "result": res}) + "\n")
            except Exception as e:
                exit_code = 1
                err_buf.write(str(e) + "\n")
        elif mode == "html":
            try:
                cleaned = re.sub(r'(?is)<script.*?>.*?</script>', '', code)
                cleaned = re.sub(r'(?i)\son\w+\s*=\s*(".*?"|\'.*?\'|[^\s>]+)', '', cleaned)
                out_buf.write(cleaned.strip() + "\n")
            except Exception as e:
                exit_code = 1
                err_buf.write(str(e) + "\n")
        else:
            ns = {"__name__": "__main__"}
            try:
                with contextlib.redirect_stdout(out_buf), contextlib.redirect_stderr(err_buf):
                    exec(compile(code, "<cellbox>", "exec"), ns)
            except SystemExit as e:
                exit_code = int(e.code) if isinstance(e.code, int) else (1 if e.code else 0)
            except Exception:
                exit_code = 1
                err_buf.write(traceback.format_exc())
        resp = json.dumps({"exit_code": exit_code, "stdout": out_buf.getvalue(), "stderr": err_buf.getvalue()}).encode("utf-8")
        self.send_response(200)
        self.send_header("Content-Type", "application/json")
        self.send_header("Content-Length", str(len(resp)))
        self.end_headers()
        self.wfile.write(resp)

HTTPServer(("127.0.0.1", int(sys.argv[1])), Handler).serve_forever()
`

const fastJSWorker = `const http = require("http");
const vm = require("vm");
const util = require("util");
const mod = require("module");

const server = http.createServer((req, res) => {
  if (req.method === "GET") {
    res.writeHead(200, { "Content-Length": "2" });
    return res.end("ok");
  }
  let data = "";
  req.on("data", c => data += c);
  req.on("end", () => {
    let stdout = "", stderr = "", exit_code = 0;
    const ctx = vm.createContext({
      console: {
        log: (...a) => { stdout += util.format(...a) + "\n"; },
        error: (...a) => { stderr += util.format(...a) + "\n"; },
        warn: (...a) => { stderr += util.format(...a) + "\n"; },
      },
      Buffer, setTimeout, clearTimeout,
      process: { env: {}, exit: (c = 0) => { const e = new Error("__EXIT__"); e.exitCode = c; throw e; } },
    });
    try {
      const parsed = JSON.parse(data || "{}");
      let code = parsed.code || "";
      if (parsed.ts && typeof mod.stripTypeScriptTypes === "function") {
        code = mod.stripTypeScriptTypes(code);
      }
      vm.runInContext(code, ctx);
    } catch (e) {
      if (e && e.message === "__EXIT__") {
        exit_code = e.exitCode || 0;
      } else {
        exit_code = 1;
        stderr += (e && e.stack ? e.stack : String(e)) + "\n";
      }
    }
    const resp = Buffer.from(JSON.stringify({ exit_code, stdout, stderr }), "utf8");
    res.writeHead(200, { "Content-Type": "application/json", "Content-Length": String(resp.length) });
    res.end(resp);
  });
});

server.keepAliveTimeout = 60000;
server.listen(parseInt(process.argv[2], 10), "127.0.0.1");
`

const fastPwshWorker = `param([int]$Port)
$listener = [System.Net.HttpListener]::new()
$listener.Prefixes.Add("http://127.0.0.1:$Port/")
$listener.Start()
while ($listener.IsListening) {
    $ctx = $listener.GetContext()
    $req = $ctx.Request
    $resp = $ctx.Response
    if ($req.HttpMethod -eq "GET") {
        $b = [System.Text.Encoding]::UTF8.GetBytes("ok")
        $resp.ContentLength64 = $b.Length
        $resp.OutputStream.Write($b, 0, $b.Length)
        $resp.Close()
        continue
    }
    $sr = [System.IO.StreamReader]::new($req.InputStream, [System.Text.Encoding]::UTF8)
    $body = $sr.ReadToEnd() | ConvertFrom-Json
    $exitCode = 0
    $errOut = ""
    $outStr = ""
    try {
        $sb = [scriptblock]::Create($body.code)
        $outStr = (& { & $sb } 2>&1 | Out-String)
    } catch {
        $exitCode = 1
        $errOut = $_.ToString()
    }
    $json = (@{ exit_code = $exitCode; stdout = $outStr; stderr = $errOut } | ConvertTo-Json -Compress)
    $b = [System.Text.Encoding]::UTF8.GetBytes($json)
    $resp.ContentType = "application/json"
    $resp.ContentLength64 = $b.Length
    $resp.OutputStream.Write($b, 0, $b.Length)
    $resp.Close()
}
`
var _ = strings.TrimSpace

const fastRubyWorker = `require 'socket'
require 'json'
require 'stringio'

server = TCPServer.new('127.0.0.1', ARGV[0].to_i)
loop do
  client = server.accept
  begin
    req_line = client.gets
    next unless req_line
    len = 0
    while (line = client.gets) && line != "\r\n"
      len = $1.to_i if line =~ /^Content-Length:\s*(\d+)/i
    end
    if req_line.start_with?('GET')
      client.write("HTTP/1.1 200 OK\r\nContent-Length: 2\r\nConnection: close\r\n\r\nok")
    else
      raw = len > 0 ? client.read(len) : '{}'
      code = JSON.parse(raw)['code'].to_s
      old_out, old_err = $stdout, $stderr
      out_io, err_io = StringIO.new, StringIO.new
      $stdout, $stderr = out_io, err_io
      exit_code = 0
      begin
        Object.new.instance_eval(code)
      rescue SystemExit => e
        exit_code = e.status
      rescue Exception => e
        exit_code = 1
        err_io.puts "#{e.class}: #{e.message}"
      ensure
        $stdout, $stderr = old_out, old_err
      end
      payload = JSON.generate({ exit_code: exit_code, stdout: out_io.string, stderr: err_io.string })
      client.write("HTTP/1.1 200 OK\r\nContent-Type: application/json\r\nContent-Length: #{payload.bytesize}\r\nConnection: close\r\n\r\n#{payload}")
    end
  ensure
    client.close
  end
end
`

const fastPHPWorker = `<?php
if ($_SERVER['REQUEST_METHOD'] === 'GET') {
    echo "ok";
    exit;
}
$body = json_decode(file_get_contents('php://input'), true);
$code = $body['code'] ?? '';
$code = preg_replace('/^\s*<\?php\s*/i', '', $code);
ob_start();
$exit_code = 0;
$stderr = '';
try {
    eval($code);
} catch (Throwable $e) {
    $exit_code = 1;
    $stderr = $e->getMessage() . "\n";
}
$stdout = ob_get_clean();
header('Content-Type: application/json');
echo json_encode(['exit_code' => $exit_code, 'stdout' => $stdout, 'stderr' => $stderr]);
`

const fastPerlWorker = `use strict;
use warnings;
use IO::Socket::INET;
use JSON::PP qw(decode_json encode_json);

my $srv = IO::Socket::INET->new(LocalAddr => '127.0.0.1', LocalPort => $ARGV[0], Listen => 16, Reuse => 1) or die $!;
while (my $c = $srv->accept()) {
    my $req = <$c>;
    if (!$req) { close($c); next; }
    my $len = 0;
    while (my $h = <$c>) {
        last if $h eq "\r\n";
        $len = $1 if $h =~ /^Content-Length:\s*(\d+)/i;
    }
    if ($req =~ /^GET/) {
        print $c "HTTP/1.1 200 OK\r\nContent-Length: 2\r\nConnection: close\r\n\r\nok";
    } else {
        my $raw = '';
        read($c, $raw, $len) if $len > 0;
        my $data = eval { decode_json($raw) } || {};
        my $code = $data->{code} || '';
        my $out = '';
        my $err = '';
        my $exit_code = 0;
        {
            open my $fh, '>', \$out;
            my $old = select($fh);
            eval("package CellBoxSandbox;\n$code");
            select($old);
            close $fh;
            if ($@) { $exit_code = 1; $err = "$@"; }
        }
        my $resp = encode_json({ exit_code => $exit_code, stdout => $out, stderr => $err });
        print $c "HTTP/1.1 200 OK\r\nContent-Type: application/json\r\nContent-Length: " . length($resp) . "\r\nConnection: close\r\n\r\n$resp";
    }
    close($c);
}
`

const fastJavaWorker = `import com.sun.net.httpserver.*;
import javax.tools.*;
import java.io.*;
import java.lang.reflect.*;
import java.net.*;
import java.nio.charset.StandardCharsets;
import java.nio.file.*;
import java.util.concurrent.atomic.AtomicInteger;

public class CellBoxJavaWorker {
    private static final AtomicInteger SEQ = new AtomicInteger(1);

    public static void main(String[] args) throws Exception {
        int port = Integer.parseInt(args[0]);
        HttpServer srv = HttpServer.create(new InetSocketAddress("127.0.0.1", port), 16);
        srv.createContext("/health", ex -> {
            byte[] b = "ok".getBytes(StandardCharsets.UTF_8);
            ex.sendResponseHeaders(200, b.length);
            try (OutputStream os = ex.getResponseBody()) { os.write(b); }
        });
        srv.createContext("/exec", ex -> {
            String body = new String(ex.getRequestBody().readAllBytes(), StandardCharsets.UTF_8);
            String code = extractCode(body);
            Path tmp = Files.createTempDirectory("cbj-" + SEQ.getAndIncrement());
            String stdout = "", stderr = "";
            int exitCode = 0;
            PrintStream oldOut = System.out, oldErr = System.err;
            ByteArrayOutputStream baosOut = new ByteArrayOutputStream();
            ByteArrayOutputStream baosErr = new ByteArrayOutputStream();
            try {
                String clsName = "Main";
                if (code.contains("public class ")) {
                    int idx = code.indexOf("public class ") + 13;
                    int end = idx;
                    while (end < code.length() && Character.isJavaIdentifierPart(code.charAt(end))) end++;
                    if (end > idx) clsName = code.substring(idx, end);
                }
                Path src = tmp.resolve(clsName + ".java");
                Files.writeString(src, code, StandardCharsets.UTF_8);
                JavaCompiler jc = ToolProvider.getSystemJavaCompiler();
                int rc = jc.run(null, baosOut, baosErr, "-d", tmp.toString(), src.toString());
                if (rc != 0) {
                    exitCode = rc;
                } else {
                    System.setOut(new PrintStream(baosOut, true, StandardCharsets.UTF_8));
                    System.setErr(new PrintStream(baosErr, true, StandardCharsets.UTF_8));
                    try (URLClassLoader cl = new URLClassLoader(new URL[]{tmp.toUri().toURL()})) {
                        Class<?> c = cl.loadClass(clsName);
                        Method m = c.getMethod("main", String[].class);
                        m.invoke(null, (Object) new String[0]);
                    }
                }
            } catch (InvocationTargetException ite) {
                exitCode = 1;
                ite.getCause().printStackTrace(new PrintStream(baosErr, true, StandardCharsets.UTF_8));
            } catch (Throwable t) {
                exitCode = 1;
                t.printStackTrace(new PrintStream(baosErr, true, StandardCharsets.UTF_8));
            } finally {
                System.setOut(oldOut);
                System.setErr(oldErr);
                stdout = baosOut.toString(StandardCharsets.UTF_8);
                stderr = baosErr.toString(StandardCharsets.UTF_8);
            }
            String json = "{\"exit_code\":" + exitCode + ",\"stdout\":" + jsonStr(stdout) + ",\"stderr\":" + jsonStr(stderr) + "}";
            byte[] resp = json.getBytes(StandardCharsets.UTF_8);
            ex.getResponseHeaders().set("Content-Type", "application/json");
            ex.sendResponseHeaders(200, resp.length);
            try (OutputStream os = ex.getResponseBody()) { os.write(resp); }
        });
        srv.start();
    }

    private static String extractCode(String json) {
        int k = json.indexOf("\"code\"");
        if (k < 0) return "";
        int q1 = json.indexOf('"', json.indexOf(':', k) + 1);
        StringBuilder sb = new StringBuilder();
        for (int i = q1 + 1; i < json.length(); i++) {
            char ch = json.charAt(i);
            if (ch == '\\' && i + 1 < json.length()) {
                char nx = json.charAt(++i);
                if (nx == 'n') sb.append('\n');
                else if (nx == 'r') sb.append('\r');
                else if (nx == 't') sb.append('\t');
                else sb.append(nx);
            } else if (ch == '"') break;
            else sb.append(ch);
        }
        return sb.toString();
    }

    private static String jsonStr(String s) {
        StringBuilder sb = new StringBuilder("\"");
        for (int i = 0; i < s.length(); i++) {
            char c = s.charAt(i);
            if (c == '"') sb.append("\\\"");
            else if (c == '\\') sb.append("\\\\");
            else if (c == '\n') sb.append("\\n");
            else if (c == '\r') sb.append("\\r");
            else if (c == '\t') sb.append("\\t");
            else sb.append(c);
        }
        return sb.append("\"").toString();
    }
}
`
