package main

import (
	"bytes"
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"cellbox/internal/api"
	"cellbox/internal/audit"
	"cellbox/internal/cluster"
	"cellbox/internal/driver/docker"
	"cellbox/internal/driver/k8s"
	"cellbox/internal/driver/local"
	"cellbox/internal/driver/osbox"
	"cellbox/internal/driver/podman"
	"cellbox/internal/driver/wasm"
	"cellbox/internal/eval"
	"cellbox/internal/interpreter"
	"cellbox/internal/mcp"
	"cellbox/internal/pool"
	"cellbox/internal/proxy"
	"cellbox/internal/sandbox"
	"cellbox/internal/snapshot"
	"cellbox/internal/store"
)

const version = "0.5.0"

func main() {
	if len(os.Args) < 2 {
		printUsage()
		os.Exit(1)
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	switch os.Args[1] {
	case "version":
		fmt.Printf("cellbox %s\n", version)
	case "ping":
		cmdPing(ctx)
	case "doctor":
		cmdDoctor(ctx)
	case "specs":
		cmdSpecs()
	case "run":
		cmdRun(ctx, os.Args[2:])
	case "code":
		cmdCode(ctx, os.Args[2:])
	case "daemon":
		cmdDaemon(ctx, os.Args[2:])
	case "mcp":
		cmdMCP(ctx, os.Args[2:])
	case "mcp-config":
		cmdMCPConfig(os.Args[2:])
	case "fleet":
		cmdFleet(ctx, os.Args[2:])
	case "eval":
		cmdEval(ctx, os.Args[2:])
	case "sync":
		cmdSync(ctx, os.Args[2:])
	case "worker":
		cmdWorker(ctx, os.Args[2:])
	default:
		printUsage()
		os.Exit(1)
	}
}

func printUsage() {
	fmt.Fprintf(os.Stderr, `CellBox - AI Agent Sandbox (%s)

Usage:
  cellbox <command> [flags]

Commands:
  ping       Check connectivity to the Docker daemon
  doctor     Verify Docker, base image, and local environment readiness
  specs      List built-in sandbox spec presets
  run        Create an ephemeral sandbox, run a command, and destroy it
  code       Run a Python, JavaScript, or Bash snippet in a sandbox
  daemon     Start the CellBox Web UI, HTTP/SSE/WS API, warm pool, and egress proxy
  mcp        Start the CellBox MCP server over stdio
  mcp-config Print MCP client JSON configuration for Claude/Cursor/Antigravity
  fleet      Show live multi-sandbox fleet summary from a running CellBox daemon
  eval       Run a JSON eval suite across parallel sandboxes
  sync       Continuously sync a local directory to a running sandbox /workspace
  worker     Run a worker node that registers with a CellBox control-plane daemon
  version    Print CellBox version
`, version)
}

func cmdPing(ctx context.Context) {
	drv, err := docker.NewDriver("")
	if err != nil {
		fmt.Fprintf(os.Stderr, "error: %v\n", err)
		os.Exit(1)
	}
	defer drv.Close()

	if err := drv.Ping(ctx); err != nil {
		fmt.Fprintf(os.Stderr, "docker ping failed: %v\n", err)
		os.Exit(1)
	}
	fmt.Println("docker daemon: ok")
}

func cmdDoctor(ctx context.Context) {
	fmt.Printf("CellBox %s Doctor\n", version)
	drv, err := docker.NewDriver("")
	if err != nil {
		fmt.Fprintf(os.Stderr, "[FAIL] Docker client init: %v\n", err)
		os.Exit(1)
	}
	defer drv.Close()

	if err := drv.Ping(ctx); err != nil {
		fmt.Fprintf(os.Stderr, "[FAIL] Docker daemon unreachable: %v\n", err)
		os.Exit(1)
	}
	fmt.Println("[OK]   Docker daemon connected")

	mgr := sandbox.NewManager(drv)
	sb, err := mgr.Create(ctx, sandbox.SandboxConfig{Spec: "strict-interpreter"})
	if err != nil {
		fmt.Fprintf(os.Stderr, "[FAIL] Create test sandbox (%s): %v\n", docker.DefaultImage, err)
		fmt.Fprintln(os.Stderr, "       Hint: run 'docker build -t cellbox-base:latest -f docker/base.Dockerfile .'")
		os.Exit(1)
	}
	defer func() { _ = mgr.Destroy(context.Background(), sb.ID) }()

	res, err := mgr.Exec(ctx, sb.ID, sandbox.ExecRequest{
		Shell: "git --version && python3 --version && node --version",
	})
	if err != nil || res.ExitCode != 0 {
		fmt.Fprintf(os.Stderr, "[FAIL] Toolchain check inside sandbox: err=%v exit=%d stderr=%s\n", err, res.ExitCode, res.Stderr)
		os.Exit(1)
	}
	fmt.Println("[OK]   Base image & toolchains:")
	for _, line := range strings.Split(strings.TrimSpace(res.Stdout), "\n") {
		fmt.Printf("       %s\n", line)
	}
}

func cmdSpecs() {
	fmt.Printf("%-20s %-8s %-6s %-10s %s\n", "SPEC", "MEM(MB)", "CPUS", "NETWORK", "DESCRIPTION")
	for _, sp := range sandbox.ListSpecs() {
		fmt.Printf("%-20s %-8d %-6.1f %-10s %s\n",
			sp.Name, sp.Limits.MemoryMB, sp.Limits.CPUs, sp.NetworkMode, sp.Description)
	}
}

func newDriver(name, image string) (sandbox.Driver, func() error, error) {
	switch strings.ToLower(strings.TrimSpace(name)) {
	case "", "docker":
		drv, err := docker.NewDriver(image)
		if err != nil {
			return nil, nil, err
		}
		return drv, drv.Close, nil
	case "local":
		return local.NewDriver(), func() error { return nil }, nil
	case "os", "osbox":
		return osbox.NewDriver(), func() error { return nil }, nil
	case "wasm", "wasi":
		return wasm.NewDriver(), func() error { return nil }, nil
	case "podman":
		return podman.NewDriver("podman", image), func() error { return nil }, nil
	case "containerd", "nerdctl":
		return podman.NewDriver("nerdctl", image), func() error { return nil }, nil
	case "k8s", "kubernetes":
		return k8s.NewDriver("", image), func() error { return nil }, nil
	default:
		return nil, nil, fmt.Errorf("unknown driver %q (supported: docker, local, os, wasm, podman, containerd, k8s)", name)
	}
}

func cmdRun(ctx context.Context, args []string) {
	fs := flag.NewFlagSet("run", flag.ExitOnError)
	driverName := fs.String("driver", "docker", "Sandbox driver (docker|local)")
	spec := fs.String("spec", "", "Named spec preset (coding|python-dev|node-dev|strict-interpreter|browser)")
	image := fs.String("image", "", "Container image (default: cellbox-base:latest)")
	profile := fs.String("profile", "", "Sandbox profile (coding|python|node)")
	workspace := fs.String("workspace", "", "Optional host directory to mount at /workspace")
	network := fs.String("network", "", "Network mode (none|bridge)")
	memMB := fs.Int64("memory", 0, "Memory limit in MB")
	cpus := fs.Float64("cpus", 0, "CPU limit")
	runtime := fs.String("runtime", "", "OCI runtime (e.g. runsc for gVisor, kata)")
	timeout := fs.Duration("timeout", 30*time.Second, "Command execution timeout")
	_ = fs.Parse(args)

	cmdArgs := fs.Args()
	if len(cmdArgs) == 0 {
		fmt.Fprintln(os.Stderr, "error: missing command to run (e.g. cellbox run -- python3 -c 'print(1+1)')")
		os.Exit(1)
	}

	drv, closeDrv, err := newDriver(*driverName, *image)
	if err != nil {
		fmt.Fprintf(os.Stderr, "error: %v\n", err)
		os.Exit(1)
	}
	defer closeDrv()

	mgr := sandbox.NewManager(drv)
	sb, err := mgr.Create(ctx, sandbox.SandboxConfig{
		Spec:              *spec,
		Profile:           *profile,
		Image:             *image,
		WorkspaceHostPath: *workspace,
		NetworkMode:       *network,
		Runtime:           *runtime,
		Limits: sandbox.ResourceLimits{
			MemoryMB: *memMB,
			CPUs:     *cpus,
		},
	})
	if err != nil {
		fmt.Fprintf(os.Stderr, "create sandbox failed: %v\n", err)
		os.Exit(1)
	}
	defer func() {
		_ = mgr.Destroy(context.Background(), sb.ID)
	}()

	req := sandbox.ExecRequest{
		Timeout: *timeout,
		Shell:   strings.Join(cmdArgs, " "),
	}

	code, err := mgr.ExecStream(ctx, sb.ID, req, os.Stdout, os.Stderr)
	if err != nil {
		fmt.Fprintf(os.Stderr, "exec failed: %v\n", err)
		os.Exit(1)
	}
	os.Exit(code)
}

func cmdCode(ctx context.Context, args []string) {
	fs := flag.NewFlagSet("code", flag.ExitOnError)
	driverName := fs.String("driver", "docker", "Sandbox driver (docker|local)")
	lang := fs.String("lang", "python", "Language (python|javascript|bash|sh)")
	image := fs.String("image", "", "Container image (default: cellbox-base:latest)")
	timeout := fs.Duration("timeout", 30*time.Second, "Execution timeout")
	_ = fs.Parse(args)

	code := strings.Join(fs.Args(), " ")
	if strings.TrimSpace(code) == "" {
		fmt.Fprintln(os.Stderr, "error: missing code snippet")
		os.Exit(1)
	}

	drv, closeDrv, err := newDriver(*driverName, *image)
	if err != nil {
		fmt.Fprintf(os.Stderr, "error: %v\n", err)
		os.Exit(1)
	}
	defer closeDrv()

	mgr := sandbox.NewManager(drv)
	runner := interpreter.NewRunner(mgr, nil)
	res, err := runner.Run(ctx, interpreter.CodeRequest{
		Language: *lang,
		Code:     code,
		Timeout:  *timeout,
	})
	if err != nil {
		fmt.Fprintf(os.Stderr, "error: %v\n", err)
		os.Exit(1)
	}
	fmt.Print(res.Stdout)
	if res.Stderr != "" {
		fmt.Fprint(os.Stderr, res.Stderr)
	}
	os.Exit(res.ExitCode)
}

func cmdDaemon(ctx context.Context, args []string) {
	fs := flag.NewFlagSet("daemon", flag.ExitOnError)
	driverName := fs.String("driver", "docker", "Sandbox driver (docker|local)")
	addr := fs.String("addr", "127.0.0.1:8080", "HTTP API & Web UI listen address")
	image := fs.String("image", "", "Container image (default: cellbox-base:latest)")
	poolSize := fs.Int("pool", 2, "Warm container pool size (0 to disable)")
	maxSandboxes := fs.Int("max-sandboxes", 32, "Maximum concurrent sandboxes (0 = unlimited)")
	apiKey := fs.String("api-key", "", "Optional Bearer API key for /v1/* endpoints")
	snapDir := fs.String("snapshot-dir", "", "Directory for workspace snapshots (empty = in-memory)")
	stateFile := fs.String("state-file", "", "Optional JSON file path to persist volumes, policy, and audit logs across restarts")
	rateLimitRPM := fs.Int("rate-limit-rpm", 0, "Optional per-tenant API requests/minute limit (0 = unlimited)")
	s3Endpoint := fs.String("s3-endpoint", os.Getenv("CELLBOX_S3_ENDPOINT"), "Optional S3/MinIO endpoint for remote snapshots")
	s3Bucket := fs.String("s3-bucket", os.Getenv("CELLBOX_S3_BUCKET"), "Optional S3/MinIO bucket for remote snapshots")
	s3Region := fs.String("s3-region", "us-east-1", "S3 region for remote snapshots")
	s3AccessKey := fs.String("s3-access-key", os.Getenv("CELLBOX_S3_ACCESS_KEY"), "S3 access key")
	s3SecretKey := fs.String("s3-secret-key", os.Getenv("CELLBOX_S3_SECRET_KEY"), "S3 secret key")
	allowDomains := fs.String("allow-domains", "", "Comma-separated egress allowlist domains (enables proxy)")
	runtime := fs.String("runtime", "", "OCI runtime for containers (e.g. runsc for gVisor)")
	clusterSchedule := fs.Bool("cluster-schedule", false, "Automatically schedule sandboxes onto registered cluster workers")
	idlePause := fs.Duration("idle-pause", 0, "Automatically pause idle sandboxes after this duration (e.g. 5m)")
	_ = fs.Parse(args)

	drv, closeDrv, err := newDriver(*driverName, *image)
	if err != nil {
		fmt.Fprintf(os.Stderr, "error: %v\n", err)
		os.Exit(1)
	}
	defer closeDrv()

	mgr := sandbox.NewManager(drv)
	mgr.SetMaxSandboxes(*maxSandboxes)
	mgr.StartReaper(ctx, 30*time.Second)
	if *idlePause > 0 {
		mgr.StartIdlePauser(ctx, *idlePause, 30*time.Second)
	}
	defer func() { _ = mgr.DestroyAll(context.Background()) }()

	auditLog := audit.NewLogger(500)
	if *stateFile != "" {
		st := store.New(*stateFile)
		if loaded, loadErr := st.Load(); loadErr == nil {
			for i := len(loaded.AuditEvents) - 1; i >= 0; i-- {
				auditLog.Record(loaded.AuditEvents[i])
			}
		}
		defer func() {
			_ = st.Save(store.State{AuditEvents: auditLog.Recent(500)})
		}()
	}
	var egressProxy *proxy.AllowlistProxy
	var baseCfg sandbox.SandboxConfig
	baseCfg.Runtime = *runtime

	if *allowDomains != "" {
		domains := strings.Split(*allowDomains, ",")
		egressProxy = proxy.New(proxy.Config{
			ListenAddr:     "0.0.0.0:0",
			AllowedDomains: domains,
			OnDecision: func(host string, allowed bool, reason string) {
				status := "allowed"
				if !allowed {
					status = "denied"
				}
				auditLog.Record(audit.Event{
					Action: "proxy.egress",
					Detail: host + " (" + reason + ")",
					Status: status,
				})
			},
		})
		if err := egressProxy.Start(); err != nil {
			fmt.Fprintf(os.Stderr, "start egress proxy failed: %v\n", err)
			os.Exit(1)
		}
		defer func() { _ = egressProxy.Shutdown(context.Background()) }()

		_, port, _ := strings.Cut(egressProxy.Addr(), ":")
		baseCfg.NetworkMode = sandbox.NetworkAllowlist
		baseCfg.AllowedDomains = domains
		baseCfg.ProxyURL = "http://host.docker.internal:" + port
		fmt.Fprintf(os.Stderr, "egress allowlist proxy listening on %s\n", egressProxy.Addr())
	}

	var p *pool.Pool
	if *poolSize > 0 {
		p = pool.New(mgr, pool.Config{
			SizePerProfile: *poolSize,
			Profiles:       []string{sandbox.ProfileCoding},
			BaseConfig:     baseCfg,
		})
		p.Start(ctx)
		defer func() { _ = p.Close(context.Background()) }()
	}

	runner := interpreter.NewRunner(mgr, p)
	if (*driverName == "local" || *driverName == "os" || *driverName == "osbox") && *poolSize > 0 {
		fp := interpreter.NewFastPool(4)
		fp.Start()
		defer fp.Close()
		runner.SetFastPool(fp)
		runner.SetCompileCache(interpreter.NewCompileCache())
	}
	snaps := snapshot.NewManager(mgr, *snapDir)
	if *s3Endpoint != "" && *s3Bucket != "" {
		snaps.SetRemoteStore(&snapshot.S3Store{
			Endpoint:  *s3Endpoint,
			Bucket:    *s3Bucket,
			Region:    *s3Region,
			AccessKey: *s3AccessKey,
			SecretKey: *s3SecretKey,
		})
	}
	srv := api.NewServer(mgr, p, runner, snaps)
	srv.SetMCPHandler(mcp.NewServer(mgr, p, runner, snaps))
	srv.SetClusterSchedule(*clusterSchedule)
	srv.SetAuditLogger(auditLog)
	if *rateLimitRPM > 0 {
		srv.SetRateLimit(*rateLimitRPM)
	}
	if *stateFile != "" {
		if err := srv.EnablePersistence(*stateFile); err != nil {
			fmt.Fprintf(os.Stderr, "warning: state persistence load failed: %v\n", err)
		} else {
			defer func() { _ = srv.SaveState() }()
		}
	}
	srv.StartScheduler(ctx)
	if egressProxy != nil {
		srv.SetProxy(egressProxy)
	}
	if *apiKey != "" {
		srv.SetAPIKey(*apiKey)
	}

	httpSrv := &http.Server{
		Addr:              *addr,
		Handler:           srv,
		ReadHeaderTimeout: 15 * time.Second,
	}

	go func() {
		<-ctx.Done()
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = httpSrv.Shutdown(shutdownCtx)
	}()

	fmt.Fprintf(os.Stderr, "cellbox studio & api listening on http://%s\n", *addr)
	if err := httpSrv.ListenAndServe(); err != nil && err != http.ErrServerClosed {
		fmt.Fprintf(os.Stderr, "http server error: %v\n", err)
		os.Exit(1)
	}
}

func cmdMCP(ctx context.Context, args []string) {
	fs := flag.NewFlagSet("mcp", flag.ExitOnError)
	driverName := fs.String("driver", "docker", "Sandbox driver (docker|local)")
	image := fs.String("image", "", "Container image (default: cellbox-base:latest)")
	poolSize := fs.Int("pool", 1, "Warm container pool size (0 to disable)")
	snapDir := fs.String("snapshot-dir", "", "Directory for workspace snapshots (empty = in-memory)")
	_ = fs.Parse(args)

	drv, closeDrv, err := newDriver(*driverName, *image)
	if err != nil {
		fmt.Fprintf(os.Stderr, "error: %v\n", err)
		os.Exit(1)
	}
	defer closeDrv()

	mgr := sandbox.NewManager(drv)
	mgr.StartReaper(ctx, 30*time.Second)
	defer func() { _ = mgr.DestroyAll(context.Background()) }()

	var p *pool.Pool
	if *poolSize > 0 {
		p = pool.New(mgr, pool.Config{
			SizePerProfile: *poolSize,
			Profiles:       []string{sandbox.ProfileCoding},
		})
		p.Start(ctx)
		defer func() { _ = p.Close(context.Background()) }()
	}

	runner := interpreter.NewRunner(mgr, p)
	if (*driverName == "local" || *driverName == "os" || *driverName == "osbox") && *poolSize > 0 {
		fp := interpreter.NewFastPool(4)
		fp.Start()
		defer fp.Close()
		runner.SetFastPool(fp)
		runner.SetCompileCache(interpreter.NewCompileCache())
	}
	snaps := snapshot.NewManager(mgr, *snapDir)
	mcpSrv := mcp.NewServer(mgr, p, runner, snaps)

	if err := mcpSrv.Serve(ctx, os.Stdin, os.Stdout); err != nil && ctx.Err() == nil {
		fmt.Fprintf(os.Stderr, "mcp server error: %v\n", err)
		os.Exit(1)
	}
}

func cmdEval(ctx context.Context, args []string) {
	fs := flag.NewFlagSet("eval", flag.ExitOnError)
	driverName := fs.String("driver", "docker", "Sandbox driver (docker|local)")
	file := fs.String("file", "", "Path to eval suite JSON file")
	_ = fs.Parse(args)

	if *file == "" {
		fmt.Fprintln(os.Stderr, "error: --file is required")
		os.Exit(1)
	}
	raw, err := os.ReadFile(*file)
	if err != nil {
		fmt.Fprintf(os.Stderr, "read suite: %v\n", err)
		os.Exit(1)
	}
	var suite eval.Suite
	if err := json.Unmarshal(raw, &suite); err != nil {
		fmt.Fprintf(os.Stderr, "parse suite: %v\n", err)
		os.Exit(1)
	}

	drv, closeDrv, err := newDriver(*driverName, "")
	if err != nil {
		fmt.Fprintf(os.Stderr, "error: %v\n", err)
		os.Exit(1)
	}
	defer closeDrv()

	mgr := sandbox.NewManager(drv)
	rep := eval.NewRunner(mgr).Run(ctx, suite)
	out, _ := json.MarshalIndent(rep, "", "  ")
	fmt.Println(string(out))
	if rep.Failed > 0 {
		os.Exit(1)
	}
}

func cmdSync(ctx context.Context, args []string) {
	fs := flag.NewFlagSet("sync", flag.ExitOnError)
	addr := fs.String("addr", "http://127.0.0.1:8080", "CellBox daemon URL")
	apiKey := fs.String("api-key", "", "Optional Bearer API key")
	interval := fs.Duration("interval", 1*time.Second, "Poll interval")
	_ = fs.Parse(args)

	rest := fs.Args()
	if len(rest) < 2 {
		fmt.Fprintln(os.Stderr, "usage: cellbox sync [--addr URL] <local-dir> <sandbox-id>")
		os.Exit(1)
	}
	localDir, sbID := rest[0], rest[1]
	seen := make(map[string]time.Time)
	client := &http.Client{Timeout: 15 * time.Second}

	syncOnce := func() {
		changed := make(map[string]string)
		_ = filepath.Walk(localDir, func(p string, info os.FileInfo, err error) error {
			if err != nil || info == nil || info.IsDir() {
				return nil
			}
			rel, err := filepath.Rel(localDir, p)
			if err != nil {
				return nil
			}
			rel = filepath.ToSlash(rel)
			if strings.HasPrefix(rel, ".git/") || strings.HasPrefix(rel, "node_modules/") {
				return nil
			}
			if prev, ok := seen[rel]; !ok || info.ModTime().After(prev) {
				if data, rErr := os.ReadFile(p); rErr == nil {
					changed[rel] = string(data)
					seen[rel] = info.ModTime()
				}
			}
			return nil
		})
		if len(changed) == 0 {
			return
		}
		body, _ := json.Marshal(map[string]any{"files": changed})
		req, _ := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimRight(*addr, "/")+"/v1/sandboxes/"+sbID+"/files/batch", bytes.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		if *apiKey != "" {
			req.Header.Set("Authorization", "Bearer "+*apiKey)
		}
		if resp, err := client.Do(req); err == nil {
			_ = resp.Body.Close()
			fmt.Printf("synced %d file(s) -> %s\n", len(changed), sbID)
		}
	}

	syncOnce()
	ticker := time.NewTicker(*interval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			syncOnce()
		}
	}
}

func cmdWorker(ctx context.Context, args []string) {
	fs := flag.NewFlagSet("worker", flag.ExitOnError)
	id := fs.String("id", fmt.Sprintf("worker-%d", time.Now().Unix()%10000), "Worker ID")
	master := fs.String("master", "http://127.0.0.1:8080", "Control plane daemon URL")
	masterKey := fs.String("master-key", "", "Optional Bearer API key for authenticating with master")
	addr := fs.String("addr", "127.0.0.1:8090", "Worker HTTP listen address")
	driverName := fs.String("driver", "docker", "Sandbox driver (docker|local)")
	region := fs.String("region", "", "Worker region/zone (e.g. us-east-1)")
	tags := fs.String("tags", "", "Comma-separated capability tags (e.g. docker,gpu)")
	maxSandboxes := fs.Int("max-sandboxes", 32, "Maximum sandboxes on this worker")
	_ = fs.Parse(args)

	var tagList []string
	if *tags != "" {
		for _, t := range strings.Split(*tags, ",") {
			if tt := strings.TrimSpace(t); tt != "" {
				tagList = append(tagList, tt)
			}
		}
	}

	httpCli := &http.Client{Timeout: 5 * time.Second}
	reg := func() {
		activeCount := 0
		if stResp, err := httpCli.Get("http://" + *addr + "/v1/stats"); err == nil {
			var st struct {
				ActiveSandboxes int `json:"active_sandboxes"`
			}
			_ = json.NewDecoder(stResp.Body).Decode(&st)
			_ = stResp.Body.Close()
			activeCount = st.ActiveSandboxes
		}
		payload, _ := json.Marshal(cluster.WorkerNode{
			ID:           *id,
			Addr:         "http://" + *addr,
			Driver:       *driverName,
			Region:       *region,
			Tags:         tagList,
			MaxSandboxes: *maxSandboxes,
			ActiveCount:  activeCount,
		})
		req, _ := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimRight(*master, "/")+"/v1/cluster/workers", bytes.NewReader(payload))
		req.Header.Set("Content-Type", "application/json")
		if *masterKey != "" {
			req.Header.Set("Authorization", "Bearer "+*masterKey)
		}
		if resp, err := httpCli.Do(req); err == nil {
			_ = resp.Body.Close()
		}
	}

	go func() {
		time.Sleep(500 * time.Millisecond)
		reg()
		t := time.NewTicker(15 * time.Second)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
				reg()
			}
		}
	}()

	cmdDaemon(ctx, []string{"--driver", *driverName, "--addr", *addr, "--max-sandboxes", fmt.Sprintf("%d", *maxSandboxes)})
}

func buildMCPConfigJSON(binPath, driver string) ([]byte, error) {
	if binPath == "" {
		binPath = "cellbox"
	}
	if driver == "" {
		driver = "local"
	}
	cfg := map[string]any{
		"mcpServers": map[string]any{
			"cellbox": map[string]any{
				"command": binPath,
				"args":    []string{"mcp", "--driver", driver},
			},
		},
	}
	return json.MarshalIndent(cfg, "", "  ")
}

func cmdMCPConfig(args []string) {
	fs := flag.NewFlagSet("mcp-config", flag.ExitOnError)
	driverName := fs.String("driver", "local", "Sandbox driver (docker|local|os|wasm)")
	_ = fs.Parse(args)
	exe, _ := os.Executable()
	out, err := buildMCPConfigJSON(exe, *driverName)
	if err != nil {
		fmt.Fprintf(os.Stderr, "mcp-config error: %v\n", err)
		os.Exit(1)
	}
	fmt.Println(string(out))
}

func cmdFleet(ctx context.Context, args []string) {
	fs := flag.NewFlagSet("fleet", flag.ExitOnError)
	addr := fs.String("addr", "http://127.0.0.1:8080", "CellBox daemon URL")
	apiKey := fs.String("api-key", os.Getenv("CELLBOX_API_KEY"), "API key")
	_ = fs.Parse(args)

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimRight(*addr, "/")+"/v1/sandboxes/summary", nil)
	if err != nil {
		fmt.Fprintf(os.Stderr, "fleet error: %v\n", err)
		os.Exit(1)
	}
	if *apiKey != "" {
		req.Header.Set("Authorization", "Bearer "+*apiKey)
	}
	resp, err := (&http.Client{Timeout: 10 * time.Second}).Do(req)
	if err != nil {
		fmt.Fprintf(os.Stderr, "fleet error: %v\n", err)
		os.Exit(1)
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 {
		b, _ := io.ReadAll(resp.Body)
		fmt.Fprintf(os.Stderr, "fleet error: API %d: %s\n", resp.StatusCode, strings.TrimSpace(string(b)))
		os.Exit(1)
	}
	var sum struct {
		Driver        string  `json:"driver"`
		Total         int     `json:"total"`
		Running       int     `json:"running"`
		Paused        int     `json:"paused"`
		TotalMemoryMB int64   `json:"total_memory_mb"`
		TotalCPUs     float64 `json:"total_cpus"`
		Sandboxes     []struct {
			ID              string  `json:"id"`
			Spec            string  `json:"spec"`
			Profile         string  `json:"profile"`
			Status          string  `json:"status"`
			MemoryMB        int64   `json:"memory_mb"`
			CPUs            float64 `json:"cpus"`
			TTLRemainingSec int64   `json:"ttl_remaining_sec"`
		} `json:"sandboxes"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&sum); err != nil {
		fmt.Fprintf(os.Stderr, "fleet decode error: %v\n", err)
		os.Exit(1)
	}
	fmt.Printf("CellBox Fleet | driver=%s total=%d running=%d paused=%d mem=%dMB cpus=%.1f\n",
		sum.Driver, sum.Total, sum.Running, sum.Paused, sum.TotalMemoryMB, sum.TotalCPUs)
	for _, sb := range sum.Sandboxes {
		fmt.Printf("  %-14s %-12s %-8s %4dMB %.1fCPU ttl=%ds\n",
			sb.ID, sb.Spec, sb.Status, sb.MemoryMB, sb.CPUs, sb.TTLRemainingSec)
	}
}
