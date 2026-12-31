package main

import (
	"context"
	"encoding/json"
	"net"
	"net/http"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

func TestBuildMCPConfigJSON(t *testing.T) {
	raw, err := buildMCPConfigJSON("/usr/local/bin/cellbox", "os")
	if err != nil {
		t.Fatalf("buildMCPConfigJSON failed: %v", err)
	}
	var parsed map[string]any
	if err := json.Unmarshal(raw, &parsed); err != nil {
		t.Fatalf("invalid json: %v", err)
	}
	servers := parsed["mcpServers"].(map[string]any)
	cb := servers["cellbox"].(map[string]any)
	if cb["command"] != "/usr/local/bin/cellbox" {
		t.Fatalf("unexpected command: %v", cb["command"])
	}
}

func TestDaemonAndFleetCLISubprocess(t *testing.T) {
	bin := filepath.Join(t.TempDir(), "cellbox")
	if runtime.GOOS == "windows" {
		bin += ".exe"
	}
	buildCmd := exec.Command("go", "build", "-o", bin, ".")
	if out, err := buildCmd.CombinedOutput(); err != nil {
		t.Fatalf("go build failed: %v\n%s", err, out)
	}

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen failed: %v", err)
	}
	addr := ln.Addr().String()
	_ = ln.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()

	daemonCmd := exec.CommandContext(ctx, bin, "daemon", "--driver", "local", "--addr", addr, "--pool", "0")
	if err := daemonCmd.Start(); err != nil {
		t.Fatalf("start daemon failed: %v", err)
	}
	defer func() {
		cancel()
		_ = daemonCmd.Wait()
	}()

	cli := &http.Client{Timeout: time.Second}
	ready := false
	for i := 0; i < 40; i++ {
		if resp, err := cli.Get("http://" + addr + "/healthz"); err == nil {
			_ = resp.Body.Close()
			if resp.StatusCode == http.StatusOK {
				ready = true
				break
			}
		}
		time.Sleep(100 * time.Millisecond)
	}
	if !ready {
		t.Fatalf("daemon did not become healthy on %s", addr)
	}

	fleetOut, err := exec.CommandContext(ctx, bin, "fleet", "--addr", "http://"+addr).CombinedOutput()
	if err != nil || !strings.Contains(string(fleetOut), "driver=local") {
		t.Fatalf("fleet CLI failed: err=%v out=%q", err, fleetOut)
	}

	codeOut, err := exec.CommandContext(ctx, bin, "code", "--driver", "local", "--lang", "math", "sqrt(144)").CombinedOutput()
	if err != nil || !strings.Contains(string(codeOut), "12") {
		t.Fatalf("code CLI failed: err=%v out=%q", err, codeOut)
	}
}
