package main

import (
	"context"
	"flag"
	"fmt"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"cellbox/internal/api"
	"cellbox/internal/driver/docker"
	"cellbox/internal/interpreter"
	"cellbox/internal/mcp"
	"cellbox/internal/pool"
	"cellbox/internal/proxy"
	"cellbox/internal/sandbox"
	"cellbox/internal/snapshot"
)

const version = "0.1.0-dev"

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
	case "run":
		cmdRun(ctx, os.Args[2:])
	case "code":
		cmdCode(ctx, os.Args[2:])
	case "daemon":
		cmdDaemon(ctx, os.Args[2:])
	case "mcp":
		cmdMCP(ctx, os.Args[2:])
	default:
		printUsage()
		os.Exit(1)
	}
}

func printUsage() {
	fmt.Fprintf(os.Stderr, `CellBox - AI Agent Sandbox

Usage:
  cellbox <command> [flags]

Commands:
  ping       Check connectivity to the Docker daemon
  run        Create an ephemeral sandbox, run a command, and destroy it
  code       Run a Python, JavaScript, or Bash snippet in a sandbox
  daemon     Start the CellBox HTTP API server, warm pool, and optional egress proxy
  mcp        Start the CellBox MCP server over stdio
  version    Print CellBox version
`)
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

func cmdRun(ctx context.Context, args []string) {
	fs := flag.NewFlagSet("run", flag.ExitOnError)
	image := fs.String("image", "", "Container image (default: cellbox-base:latest)")
	profile := fs.String("profile", sandbox.ProfileCoding, "Sandbox profile (coding|python|node)")
	workspace := fs.String("workspace", "", "Optional host directory to mount at /workspace")
	network := fs.String("network", sandbox.NetworkNone, "Network mode (none|bridge)")
	memMB := fs.Int64("memory", 512, "Memory limit in MB")
	cpus := fs.Float64("cpus", 1.0, "CPU limit")
	timeout := fs.Duration("timeout", 30*time.Second, "Command execution timeout")
	_ = fs.Parse(args)

	cmdArgs := fs.Args()
	if len(cmdArgs) == 0 {
		fmt.Fprintln(os.Stderr, "error: missing command to run (e.g. cellbox run -- python3 -c 'print(1+1)')")
		os.Exit(1)
	}

	drv, err := docker.NewDriver(*image)
	if err != nil {
		fmt.Fprintf(os.Stderr, "error: %v\n", err)
		os.Exit(1)
	}
	defer drv.Close()

	mgr := sandbox.NewManager(drv)
	sb, err := mgr.Create(ctx, sandbox.SandboxConfig{
		Profile:           *profile,
		Image:             *image,
		WorkspaceHostPath: *workspace,
		NetworkMode:       *network,
		Limits: sandbox.ResourceLimits{
			MemoryMB:  *memMB,
			CPUs:      *cpus,
			PIDsLimit: 128,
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
	lang := fs.String("lang", "python", "Language (python|javascript|bash|sh)")
	image := fs.String("image", "", "Container image (default: cellbox-base:latest)")
	timeout := fs.Duration("timeout", 30*time.Second, "Execution timeout")
	_ = fs.Parse(args)

	code := strings.Join(fs.Args(), " ")
	if strings.TrimSpace(code) == "" {
		fmt.Fprintln(os.Stderr, "error: missing code snippet")
		os.Exit(1)
	}

	drv, err := docker.NewDriver(*image)
	if err != nil {
		fmt.Fprintf(os.Stderr, "error: %v\n", err)
		os.Exit(1)
	}
	defer drv.Close()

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
	addr := fs.String("addr", "127.0.0.1:8080", "HTTP API listen address")
	image := fs.String("image", "", "Container image (default: cellbox-base:latest)")
	poolSize := fs.Int("pool", 2, "Warm container pool size (0 to disable)")
	snapDir := fs.String("snapshot-dir", "", "Directory for workspace snapshots (empty = in-memory)")
	allowDomains := fs.String("allow-domains", "", "Comma-separated egress allowlist domains (enables proxy)")
	_ = fs.Parse(args)

	drv, err := docker.NewDriver(*image)
	if err != nil {
		fmt.Fprintf(os.Stderr, "error: %v\n", err)
		os.Exit(1)
	}
	defer drv.Close()

	mgr := sandbox.NewManager(drv)
	mgr.StartReaper(ctx, 30*time.Second)
	defer func() { _ = mgr.DestroyAll(context.Background()) }()

	var baseCfg sandbox.SandboxConfig
	if *allowDomains != "" {
		domains := strings.Split(*allowDomains, ",")
		egressProxy := proxy.New(proxy.Config{
			ListenAddr:     "0.0.0.0:0",
			AllowedDomains: domains,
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
	snaps := snapshot.NewManager(mgr, *snapDir)
	srv := api.NewServer(mgr, p, runner, snaps)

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

	fmt.Fprintf(os.Stderr, "cellbox daemon listening on http://%s\n", *addr)
	if err := httpSrv.ListenAndServe(); err != nil && err != http.ErrServerClosed {
		fmt.Fprintf(os.Stderr, "http server error: %v\n", err)
		os.Exit(1)
	}
}

func cmdMCP(ctx context.Context, args []string) {
	fs := flag.NewFlagSet("mcp", flag.ExitOnError)
	image := fs.String("image", "", "Container image (default: cellbox-base:latest)")
	poolSize := fs.Int("pool", 1, "Warm container pool size (0 to disable)")
	snapDir := fs.String("snapshot-dir", "", "Directory for workspace snapshots (empty = in-memory)")
	_ = fs.Parse(args)

	drv, err := docker.NewDriver(*image)
	if err != nil {
		fmt.Fprintf(os.Stderr, "error: %v\n", err)
		os.Exit(1)
	}
	defer drv.Close()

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
	snaps := snapshot.NewManager(mgr, *snapDir)
	mcpSrv := mcp.NewServer(mgr, p, runner, snaps)

	if err := mcpSrv.Serve(ctx, os.Stdin, os.Stdout); err != nil && ctx.Err() == nil {
		fmt.Fprintf(os.Stderr, "mcp server error: %v\n", err)
		os.Exit(1)
	}
}
