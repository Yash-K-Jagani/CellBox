package wasm

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"cellbox/internal/driver/local"
	"cellbox/internal/sandbox"
)

var wasmMagic = []byte{0x00, 0x61, 0x73, 0x6d}

// Driver implements sandbox.Driver for WASI / WebAssembly modules.
// Workspace file operations are isolated to a per-sandbox directory mounted at /workspace,
// and execution delegates to the host WASI runtime (wasmtime / wasmer).
type Driver struct {
	ws      *local.Driver
	runtime string
}

// NewDriver creates a WASI/WebAssembly sandbox driver.
func NewDriver() *Driver {
	rt := "wasmtime"
	if p, err := exec.LookPath("wasmtime"); err == nil && p != "" {
		rt = p
	} else if p, err := exec.LookPath("wasmer"); err == nil && p != "" {
		rt = p
	}
	return &Driver{
		ws:      local.NewDriver(),
		runtime: rt,
	}
}

func (d *Driver) Name() string { return "wasm" }

func (d *Driver) Ping(ctx context.Context) error {
	return d.ws.Ping(ctx)
}

func (d *Driver) Create(ctx context.Context, cfg sandbox.SandboxConfig) (*sandbox.Sandbox, error) {
	sb, err := d.ws.Create(ctx, cfg)
	if err != nil {
		return nil, err
	}
	sb.Image = "wasi-wasm32"
	return sb, nil
}

// ValidateModule checks that data is a valid WebAssembly binary (magic + version 1).
func ValidateModule(data []byte) (uint32, error) {
	if len(data) < 8 {
		return 0, errors.New("wasm binary too short (< 8 bytes)")
	}
	if !bytes.Equal(data[:4], wasmMagic) {
		return 0, fmt.Errorf("invalid wasm magic header: %x", data[:4])
	}
	ver := binary.LittleEndian.Uint32(data[4:8])
	if ver != 1 {
		return ver, fmt.Errorf("unsupported wasm version: %d", ver)
	}
	return ver, nil
}

// ModuleInfo summarizes parsed WebAssembly binary sections and exports.
type ModuleInfo struct {
	Version  uint32   `json:"version"`
	Bytes    int      `json:"bytes"`
	Sections []string `json:"sections"`
	Exports  []string `json:"exports,omitempty"`
}

// InspectModule parses all top-level WebAssembly binary sections and exported symbols in-process.
func InspectModule(data []byte) (ModuleInfo, error) {
	ver, err := ValidateModule(data)
	if err != nil {
		return ModuleInfo{}, err
	}
	sectionNames := map[byte]string{
		0: "custom", 1: "type", 2: "import", 3: "function", 4: "table",
		5: "memory", 6: "global", 7: "export", 8: "start", 9: "element",
		10: "code", 11: "data", 12: "datacount",
	}
	info := ModuleInfo{Version: ver, Bytes: len(data)}
	pos := 8
	for pos < len(data) {
		secID := data[pos]
		pos++
		secLen, n := binary.Uvarint(data[pos:])
		if n <= 0 || pos+n+int(secLen) > len(data) {
			return info, fmt.Errorf("malformed wasm section %d at offset %d", secID, pos)
		}
		secStart := pos + n
		secEnd := secStart + int(secLen)
		name := sectionNames[secID]
		if name == "" {
			name = fmt.Sprintf("unknown(%d)", secID)
		}
		info.Sections = append(info.Sections, name)
		if secID == 7 {
			info.Exports = parseExportNames(data[secStart:secEnd])
		}
		pos = secEnd
	}
	return info, nil
}

func parseExportNames(sec []byte) []string {
	count, pos := binary.Uvarint(sec)
	if pos <= 0 {
		return nil
	}
	var names []string
	for i := uint64(0); i < count && pos < len(sec); i++ {
		nameLen, n := binary.Uvarint(sec[pos:])
		if n <= 0 || pos+n+int(nameLen) > len(sec) {
			break
		}
		sym := string(sec[pos+n : pos+n+int(nameLen)])
		pos += n + int(nameLen)
		if pos >= len(sec) {
			break
		}
		pos++ // export kind byte
		_, idxN := binary.Uvarint(sec[pos:])
		if idxN <= 0 {
			break
		}
		pos += idxN
		names = append(names, sym)
	}
	return names
}

func (d *Driver) buildWasmArgs(sb *sandbox.Sandbox, moduleHostPath string, moduleArgs []string, env map[string]string) []string {
	args := []string{"run", "--dir=" + sb.DriverID + "::" + sandbox.DefaultWorkspaceDir}
	for k, v := range env {
		args = append(args, "--env", k+"="+v)
	}
	args = append(args, moduleHostPath)
	args = append(args, moduleArgs...)
	return args
}

func (d *Driver) Exec(ctx context.Context, sb *sandbox.Sandbox, req sandbox.ExecRequest) (*sandbox.ExecResult, error) {
	var stdout, stderr bytes.Buffer
	start := time.Now()
	code, err := d.ExecStream(ctx, sb, req, &stdout, &stderr)
	if err != nil {
		return nil, err
	}
	return &sandbox.ExecResult{
		ExitCode: code,
		Stdout:   stdout.String(),
		Stderr:   stderr.String(),
		Duration: time.Since(start),
	}, nil
}

func (d *Driver) ExecStream(ctx context.Context, sb *sandbox.Sandbox, req sandbox.ExecRequest, stdout, stderr io.Writer) (int, error) {
	if req.Timeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, req.Timeout)
		defer cancel()
	}

	parts := req.Cmd
	if len(parts) == 0 && strings.TrimSpace(req.Shell) != "" {
		parts = strings.Fields(req.Shell)
	}
	if len(parts) == 0 {
		return 1, fmt.Errorf("%w: empty wasm command", sandbox.ErrInvalidRequest)
	}

	// Built-in zero-dependency Wasm binary validator: `wasm-validate <path>`
	if parts[0] == "wasm-validate" && len(parts) >= 2 {
		raw, err := d.ws.ReadFile(ctx, sb, parts[1])
		if err != nil {
			return 1, err
		}
		ver, err := ValidateModule(raw)
		if err != nil {
			_, _ = fmt.Fprintln(stderr, err.Error())
			return 1, nil
		}
		_, _ = fmt.Fprintf(stdout, "valid wasm binary (version %d, %d bytes)\n", ver, len(raw))
		return 0, nil
	}

	// Built-in zero-dependency Wasm section inspector: `wasm-inspect <path>`
	if parts[0] == "wasm-inspect" && len(parts) >= 2 {
		raw, err := d.ws.ReadFile(ctx, sb, parts[1])
		if err != nil {
			return 1, err
		}
		info, err := InspectModule(raw)
		if err != nil {
			_, _ = fmt.Fprintln(stderr, err.Error())
			return 1, nil
		}
		b, _ := json.Marshal(info)
		_, _ = fmt.Fprintln(stdout, string(b))
		return 0, nil
	}

	modPath := parts[0]
	if strings.HasPrefix(modPath, sandbox.DefaultWorkspaceDir) {
		rel := strings.TrimPrefix(modPath, sandbox.DefaultWorkspaceDir)
		rel = strings.TrimPrefix(rel, "/")
		modPath = filepath.Join(sb.DriverID, filepath.FromSlash(rel))
	} else if !filepath.IsAbs(modPath) {
		modPath = filepath.Join(sb.DriverID, modPath)
	}

	rtPath, err := exec.LookPath(d.runtime)
	if err != nil {
		return 1, fmt.Errorf("WASI runtime %q not found in PATH (install wasmtime to execute .wasm modules)", d.runtime)
	}

	args := d.buildWasmArgs(sb, modPath, parts[1:], req.Env)
	cmd := exec.CommandContext(ctx, rtPath, args...)
	if req.Stdin != "" {
		cmd.Stdin = strings.NewReader(req.Stdin)
	}
	cmd.Stdout = stdout
	cmd.Stderr = stderr

	if err := cmd.Run(); err != nil {
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) {
			return exitErr.ExitCode(), nil
		}
		return 1, err
	}
	return 0, nil
}

func (d *Driver) ReadFile(ctx context.Context, sb *sandbox.Sandbox, path string) ([]byte, error) {
	return d.ws.ReadFile(ctx, sb, path)
}

func (d *Driver) WriteFile(ctx context.Context, sb *sandbox.Sandbox, path string, data []byte, mode uint32) error {
	return d.ws.WriteFile(ctx, sb, path, data, mode)
}

func (d *Driver) ListDir(ctx context.Context, sb *sandbox.Sandbox, path string) ([]sandbox.FileEntry, error) {
	return d.ws.ListDir(ctx, sb, path)
}

func (d *Driver) ExportTar(ctx context.Context, sb *sandbox.Sandbox, path string) (io.ReadCloser, error) {
	return d.ws.ExportTar(ctx, sb, path)
}

func (d *Driver) ImportTar(ctx context.Context, sb *sandbox.Sandbox, path string, r io.Reader) error {
	return d.ws.ImportTar(ctx, sb, path, r)
}

func (d *Driver) Destroy(ctx context.Context, sb *sandbox.Sandbox) error {
	return d.ws.Destroy(ctx, sb)
}
