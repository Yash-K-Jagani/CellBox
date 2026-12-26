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
	dir    string
	cmd    *exec.Cmd
	stdin  io.WriteCloser
	stdout *bufio.Reader
	mu     sync.Mutex
}

// FastPool maintains pre-warmed isolated worker processes for sub-10ms code execution.
type FastPool struct {
	mu      sync.Mutex
	idle    map[string][]*fastWorker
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
		idle:  make(map[string][]*fastWorker),
		size:  sizePerLang,
		langs: []string{"python", "javascript", "typescript", "powershell", "ruby", "php", "perl", "bash", "sh"},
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

	fp.wg.Wait()
	for _, w := range all {
		fp.killWorker(w)
	}
}

func (fp *FastPool) Supports(canonicalLang string) bool {
	if canonicalLang == "sql" {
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
	isSQL := canonicalLang == "sql"
	if isSQL {
		workerLang = "python"
	}

	w := fp.pop(workerLang)
	if w == nil {
		// Pool temporarily empty; fall back to standard path while replenishing.
		fp.replenishAsync(workerLang)
		return nil, false, nil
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

	payload, _ := json.Marshal(map[string]any{
		"code": code,
		"ts":   canonicalLang == "typescript",
		"sql":  isSQL,
	})
	req, err := http.NewRequestWithContext(reqCtx, http.MethodPost, fmt.Sprintf("http://127.0.0.1:%d/exec", w.port), bytes.NewReader(payload))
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
	// Run in a subshell (...) so variables/cd don't leak across calls, then print marker + exit code.
	script := fmt.Sprintf("(\n%s\n)\nprintf '\\n%s:%%d\\n' $?\n", code, marker)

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

	w := &fastWorker{lang: lang, port: port, dir: dir, cmd: cmd}
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		resp, err := fp.client.Get(fmt.Sprintf("http://127.0.0.1:%d/health", port))
		if err == nil {
			_, _ = io.Copy(io.Discard, resp.Body)
			_ = resp.Body.Close()
			return w, nil
		}
		time.Sleep(25 * time.Millisecond)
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

const fastPyWorker = `import contextlib, io, json, sqlite3, sys, traceback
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
        out_buf, err_buf = io.StringIO(), io.StringIO()
        exit_code = 0
        if body.get("sql"):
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
                if last_rows is not None:
                    out_buf.write(json.dumps(last_rows) + "\n")
                else:
                    out_buf.write(json.dumps({"rows_affected": cur.rowcount}) + "\n")
                con.close()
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
