package api

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os/exec"
	"strings"
	"testing"

	"cellbox/internal/driver/local"
	"cellbox/internal/interpreter"
	"cellbox/internal/sandbox"
	"cellbox/internal/snapshot"
)

func doJSON(t *testing.T, client *http.Client, method, url string, body any) (int, map[string]any) {
	t.Helper()
	var r bytes.Buffer
	if body != nil {
		if err := json.NewEncoder(&r).Encode(body); err != nil {
			t.Fatalf("encode %s %s: %v", method, url, err)
		}
	}
	req, err := http.NewRequest(method, url, &r)
	if err != nil {
		t.Fatalf("new request %s %s: %v", method, url, err)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := client.Do(req)
	if err != nil {
		t.Fatalf("do %s %s: %v", method, url, err)
	}
	defer resp.Body.Close()
	var out map[string]any
	_ = json.NewDecoder(resp.Body).Decode(&out)
	return resp.StatusCode, out
}

func TestEndToEndAllFeaturesAndLanguages(t *testing.T) {
	drv := local.NewDriver()
	mgr := sandbox.NewManager(drv)
	runner := interpreter.NewRunner(mgr, nil)
	runner.SetCompileCache(interpreter.NewCompileCache())
	snaps := snapshot.NewManager(mgr, t.TempDir())
	srv := NewServer(mgr, nil, runner, snaps)
	if err := srv.EnablePersistence(t.TempDir() + "/state.json"); err != nil {
		t.Fatalf("EnablePersistence failed: %v", err)
	}

	ts := httptest.NewServer(srv)
	defer ts.Close()
	cli := ts.Client()

	// 1. Control & metadata endpoints
	for _, ep := range []string{"/healthz", "/v1/specs", "/v1/languages", "/v1/stats", "/v1/policy", "/v1/audit", "/v1/usage"} {
		code, _ := doJSON(t, cli, http.MethodGet, ts.URL+ep, nil)
		if code != http.StatusOK {
			t.Fatalf("GET %s returned %d", ep, code)
		}
	}

	// 1b. Trace ID & Rate Limit middleware check
	resp, err := cli.Get(ts.URL + "/v1/specs")
	if err != nil {
		t.Fatalf("GET /v1/specs failed: %v", err)
	}
	_ = resp.Body.Close()
	if resp.Header.Get("X-CellBox-Trace-ID") == "" {
		t.Fatalf("expected X-CellBox-Trace-ID header")
	}
	srv.SetRateLimit(1000)

	if cols, rows, ok := parseTTYResize(`{"type":"resize","cols":140,"rows":40}`); !ok || cols != 140 || rows != 40 {
		t.Fatalf("parseTTYResize failed: %d %d %v", cols, rows, ok)
	}

	// 2. Persistent Volume lifecycle
	code, vol := doJSON(t, cli, http.MethodPost, ts.URL+"/v1/volumes", map[string]any{"name": "e2e-vol"})
	if code != http.StatusCreated {
		t.Fatalf("create volume failed: %d %v", code, vol)
	}
	volID := vol["id"].(string)

	// 2b. Secret Vault + zero-leak scrubbing
	code, _ = doJSON(t, cli, http.MethodPost, ts.URL+"/v1/secrets", map[string]any{
		"name":  "MY_API_TOKEN",
		"value": "tok-super-secret-999",
	})
	if code != http.StatusCreated {
		t.Fatalf("set secret failed: %d", code)
	}
	code, codeRes := doJSON(t, cli, http.MethodPost, ts.URL+"/v1/code/run", map[string]any{
		"language": "base64",
		"code":     "decode:dG9rLXN1cGVyLXNlY3JldC05OTk=",
	})
	if code != http.StatusOK || !strings.Contains(codeRes["stdout"].(string), "[REDACTED:MY_API_TOKEN]") {
		t.Fatalf("expected scrubbed secret in stdout, got %d %v", code, codeRes)
	}
	_, _ = doJSON(t, cli, http.MethodDelete, ts.URL+"/v1/secrets/MY_API_TOKEN", nil)

	// Check Prometheus /metrics histogram output
	mResp, mErr := cli.Get(ts.URL + "/metrics")
	if mErr != nil || mResp.StatusCode != http.StatusOK {
		t.Fatalf("GET /metrics failed: %v", mErr)
	}
	mBody, _ := io.ReadAll(mResp.Body)
	_ = mResp.Body.Close()
	if !strings.Contains(string(mBody), "cellbox_code_run_duration_ms_bucket") {
		t.Fatalf("expected prometheus histogram in /metrics, got %s", string(mBody))
	}

	// 3. Sandbox create with volume, files, exec, snapshot, fork, recording
	code, sb := doJSON(t, cli, http.MethodPost, ts.URL+"/v1/sandboxes", map[string]any{
		"spec":   "coding",
		"volume": volID,
	})
	if code != http.StatusCreated {
		t.Fatalf("create sandbox failed: %d %v", code, sb)
	}
	sbID := sb["id"].(string)

	code, _ = doJSON(t, cli, http.MethodPost, ts.URL+"/v1/sandboxes/"+sbID+"/files", map[string]any{
		"path":    "/workspace/hello.txt",
		"content": "hello-cellbox",
	})
	if code != http.StatusOK {
		t.Fatalf("write file failed: %d", code)
	}

	code, fRes := doJSON(t, cli, http.MethodGet, ts.URL+"/v1/sandboxes/"+sbID+"/files?path=/workspace/hello.txt", nil)
	if code != http.StatusOK || fRes["content"] != "hello-cellbox" {
		t.Fatalf("read file failed: %d %v", code, fRes)
	}

	// Capture artifact with SHA-256 provenance
	code, artRes := doJSON(t, cli, http.MethodPost, ts.URL+"/v1/sandboxes/"+sbID+"/artifacts", map[string]any{
		"path": "/workspace/hello.txt",
	})
	if code != http.StatusCreated || artRes["sha256"] == "" {
		t.Fatalf("capture artifact failed: %d %v", code, artRes)
	}

	// Workspace tar export + import round-trip
	expResp, expErr := cli.Get(ts.URL + "/v1/sandboxes/" + sbID + "/export")
	if expErr != nil || expResp.StatusCode != http.StatusOK {
		t.Fatalf("export tar failed: %v %v", expErr, expResp)
	}
	tarBytes, _ := io.ReadAll(expResp.Body)
	_ = expResp.Body.Close()
	if len(tarBytes) == 0 {
		t.Fatalf("expected non-empty tar export")
	}
	impReq, _ := http.NewRequest(http.MethodPost, ts.URL+"/v1/sandboxes/"+sbID+"/import", bytes.NewReader(tarBytes))
	impResp, impErr := cli.Do(impReq)
	if impErr != nil || impResp.StatusCode != http.StatusOK {
		t.Fatalf("import tar failed: %v", impErr)
	}
	_ = impResp.Body.Close()

	code, snap := doJSON(t, cli, http.MethodPost, ts.URL+"/v1/sandboxes/"+sbID+"/snapshots", map[string]any{"label": "v1"})
	if code != http.StatusCreated {
		t.Fatalf("create snapshot failed: %d %v", code, snap)
	}

	code, fork := doJSON(t, cli, http.MethodPost, ts.URL+"/v1/sandboxes/"+sbID+"/fork", nil)
	if code != http.StatusCreated {
		t.Fatalf("fork failed: %d %v", code, fork)
	}
	forks := fork["forks"].([]any)
	forkID := forks[0].(map[string]any)["id"].(string)
	_, _ = doJSON(t, cli, http.MethodDelete, ts.URL+"/v1/sandboxes/"+forkID, nil)

	code, rec := doJSON(t, cli, http.MethodGet, ts.URL+"/v1/sandboxes/"+sbID+"/recording", nil)
	if code != http.StatusOK || rec["count"].(float64) < 1 {
		t.Fatalf("recording failed: %d %v", code, rec)
	}

	// 3a2. Time-Travel Fork-at-Frame
	code, ttFork := doJSON(t, cli, http.MethodPost, ts.URL+"/v1/sandboxes/"+sbID+"/replay/1/fork", nil)
	if code != http.StatusCreated {
		t.Fatalf("fork at frame 1 failed: %d %v", code, ttFork)
	}
	ttID := ttFork["fork"].(map[string]any)["id"].(string)
	code, ttFile := doJSON(t, cli, http.MethodGet, ts.URL+"/v1/sandboxes/"+ttID+"/files?path=/workspace/hello.txt", nil)
	if code != http.StatusOK || ttFile["content"] != "hello-cellbox" {
		t.Fatalf("time-travel forked file mismatch: %d %v", code, ttFile)
	}
	_, _ = doJSON(t, cli, http.MethodDelete, ts.URL+"/v1/sandboxes/"+ttID, nil)

	// 3a. Live Preview Port Forwarding Proxy
	appSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, http.StatusOK, map[string]any{"preview": "ok", "path": r.URL.Path})
	}))
	defer appSrv.Close()
	appURL, _ := url.Parse(appSrv.URL)
	code, prevRes := doJSON(t, cli, http.MethodGet, ts.URL+"/v1/sandboxes/"+sbID+"/preview/"+appURL.Port()+"/hello", nil)
	if code != http.StatusOK || prevRes["preview"] != "ok" || prevRes["path"] != "/hello" {
		t.Fatalf("preview proxy failed: %d %v", code, prevRes)
	}

	_, _ = doJSON(t, cli, http.MethodDelete, ts.URL+"/v1/sandboxes/"+sbID, nil)
	_, _ = doJSON(t, cli, http.MethodDelete, ts.URL+"/v1/volumes/"+volID, nil)

	// 3c. Cross-Node Sandbox Migration
	workerDrv := local.NewDriver()
	workerMgr := sandbox.NewManager(workerDrv)
	workerSrv := NewServer(workerMgr, nil, interpreter.NewRunner(workerMgr, nil), snapshot.NewManager(workerMgr, t.TempDir()))
	workerTS := httptest.NewServer(workerSrv)
	defer workerTS.Close()

	_, _ = doJSON(t, cli, http.MethodPost, ts.URL+"/v1/cluster/workers", map[string]any{
		"id": "w-mig", "addr": workerTS.URL, "driver": "local", "max_sandboxes": 8,
	})
	_, migSrc := doJSON(t, cli, http.MethodPost, ts.URL+"/v1/sandboxes", map[string]any{"spec": "coding"})
	migSrcID := migSrc["id"].(string)
	_, _ = doJSON(t, cli, http.MethodPost, ts.URL+"/v1/sandboxes/"+migSrcID+"/files", map[string]any{
		"path": "/workspace/mig.txt", "content": "migrated-ok",
	})
	code, migRes := doJSON(t, cli, http.MethodPost, ts.URL+"/v1/cluster/migrate", map[string]any{
		"sandbox_id": migSrcID, "target_worker_id": "w-mig",
	})
	if code != http.StatusOK || migRes["target_worker_id"] != "w-mig" {
		t.Fatalf("migrate failed: %d %v", code, migRes)
	}
	migNewID := migRes["migrated_id"].(string)
	code, migFile := doJSON(t, cli, http.MethodGet, workerTS.URL+"/v1/sandboxes/"+migNewID+"/files?path=/workspace/mig.txt", nil)
	if code != http.StatusOK || migFile["content"] != "migrated-ok" {
		t.Fatalf("migrated file mismatch: %d %v", code, migFile)
	}
	code, saveRes := doJSON(t, cli, http.MethodPost, ts.URL+"/v1/state/save", nil)
	if code != http.StatusOK || saveRes["status"] != "saved" {
		t.Fatalf("state save failed: %d %v", code, saveRes)
	}

	// 3b. Multi-sandbox batch create, summary, batch exec, batch destroy
	code, batchCreate := doJSON(t, cli, http.MethodPost, ts.URL+"/v1/sandboxes/batch", map[string]any{
		"action": "create",
		"count":  2,
		"config": map[string]any{"spec": "coding"},
	})
	if code != http.StatusOK || len(batchCreate["sandboxes"].([]any)) != 2 {
		t.Fatalf("batch create failed: %d %v", code, batchCreate)
	}
	code, summary := doJSON(t, cli, http.MethodGet, ts.URL+"/v1/sandboxes/summary", nil)
	if code != http.StatusOK || summary["total"].(float64) != 2 {
		t.Fatalf("sandboxes summary failed: %d %v", code, summary)
	}
	code, batchExec := doJSON(t, cli, http.MethodPost, ts.URL+"/v1/sandboxes/batch", map[string]any{
		"action": "exec",
		"all":    true,
		"shell":  "echo fleet-ok",
	})
	if code != http.StatusOK || len(batchExec["results"].([]any)) != 2 {
		t.Fatalf("batch exec failed: %d %v", code, batchExec)
	}
	code, batchDestroy := doJSON(t, cli, http.MethodPost, ts.URL+"/v1/sandboxes/batch", map[string]any{
		"action": "destroy",
		"all":    true,
	})
	if code != http.StatusOK || batchDestroy["destroyed"].(float64) != 2 {
		t.Fatalf("batch destroy failed: %d %v", code, batchDestroy)
	}

	// 4. Test all supported utility & available runtime languages via /v1/code/run
	cases := []struct {
		lang     string
		code     string
		wantSub  string
		needBin  string
	}{
		{"math", "sqrt(144) + 2**3", "20", ""},
		{"json", `{"b":2,"a":1}`, `"a": 1`, ""},
		{"csv", "k,v\nx,1\n", `"x"`, ""},
		{"ini", "[sec]\na=1\n", `"a": "1"`, ""},
		{"crypto", "cellbox", "sha256:", ""},
		{"markdown", "# Hello", "<h1>Hello</h1>", "python"},
		{"html", "<p>Hi</p><script>bad()</script>", "<p>Hi</p>", "python"},
		{"regex", "\\d+\nabc 123 def 456", "123", "python"},
		{"diff", "--- a\n+++ b\n@@ -1 +1 @@\n-old\n+new\n", "+new", "python"},
		{"sql", "SELECT 6 * 7 AS ans;", "42", "python"},
		{"toml", "[app]\nname = \"cellbox\"\n", "cellbox", "python"},
		{"xml", "<root><item>cellbox</item></root>", "cellbox", "python"},
		{"base64", "cellbox", "Y2VsbGJveA==", ""},
		{"url", "https://cellbox.dev/v1/sandboxes?spec=coding", "cellbox.dev", ""},
		{"jwt", "eyJhbGciOiJIUzI1NiJ9.eyJzdWIiOiJjZWxsYm94In0.sig", "cellbox", ""},
		{"uuid", "gen", "-", ""},
		{"yaml", "name: cellbox\nmode: fast\n", `"name": "cellbox"`, ""},
		{"powershell", "Write-Output (6*7)", "42", "powershell"},
		{"python", "print(6*7)", "42", "python"},
		{"javascript", "console.log(6*7)", "42", "node"},
		{"typescript", "const x: number = 42; console.log(x);", "42", "node"},
		{"go", "package main\nimport \"fmt\"\nfunc main(){fmt.Println(42)}", "42", "go"},
	}

	for _, tc := range cases {
		if tc.needBin != "" {
			if _, err := exec.LookPath(tc.needBin); err != nil {
				continue
			}
		}
		code, res := doJSON(t, cli, http.MethodPost, ts.URL+"/v1/code/run", map[string]any{
			"language": tc.lang,
			"code":     tc.code,
		})
		if code != http.StatusOK {
			t.Fatalf("lang %s HTTP %d: %v", tc.lang, code, res)
		}
		stdout, _ := res["stdout"].(string)
		if !strings.Contains(stdout, tc.wantSub) {
			t.Fatalf("lang %s expected %q in stdout, got %q (stderr=%v)", tc.lang, tc.wantSub, stdout, res["stderr"])
		}
	}
}
