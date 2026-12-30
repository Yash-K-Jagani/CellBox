package interpreter

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sync"
	"time"
)

// CompileCache caches compiled native binaries keyed by SHA-256(language + code)
// so repeated runs of compiled languages execute in milliseconds.
type CompileCache struct {
	dir       string
	knownBins sync.Map // key -> binPath (avoids os.Stat on cache hits)
	keyLocks  sync.Map // key -> *sync.Mutex (parallelizes distinct compiles)
}

// NewCompileCache creates a CompileCache in os.TempDir()/cellbox-ccache.
func NewCompileCache() *CompileCache {
	dir := filepath.Join(os.TempDir(), "cellbox-ccache")
	_ = os.MkdirAll(dir, 0o755)
	return &CompileCache{dir: dir}
}

func (cc *CompileCache) cacheKey(lang, code string) string {
	h := sha256.Sum256([]byte(lang + "\x00" + code))
	return hex.EncodeToString(h[:])
}

// Run executes a compiled language (c, cpp, rust, go, csharp) using cached binaries when available.
func (cc *CompileCache) Run(ctx context.Context, lang, code string, timeout time.Duration) (*CodeResult, bool, error) {
	switch lang {
	case "c", "cpp", "rust", "go", "csharp":
	default:
		return nil, false, nil
	}

	start := time.Now()
	if timeout <= 0 {
		timeout = 60 * time.Second
	}
	runCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	key := cc.cacheKey(lang, code)
	ext := ""
	if runtime.GOOS == "windows" {
		ext = ".exe"
	}
	binPath := filepath.Join(cc.dir, key+ext)

	if _, ok := cc.knownBins.Load(key); !ok {
		if _, err := os.Stat(binPath); err != nil {
			// Compile once under per-key lock so distinct programs compile in parallel.
			lkAny, _ := cc.keyLocks.LoadOrStore(key, &sync.Mutex{})
			lk := lkAny.(*sync.Mutex)
			lk.Lock()
			_, statErr := os.Stat(binPath)
			if statErr != nil {
				compileRes, cErr := cc.compile(runCtx, lang, code, binPath)
				lk.Unlock()
				if cErr != nil {
					return nil, true, cErr
				}
				if compileRes != nil {
					// Compilation failed; return compiler stderr directly.
					compileRes.Duration = time.Since(start)
					return compileRes, true, nil
				}
			} else {
				lk.Unlock()
			}
		}
		cc.knownBins.Store(key, binPath)
	}

	cmd := exec.CommandContext(runCtx, binPath)
	var outBuf, errBuf bytes.Buffer
	cmd.Stdout = &outBuf
	cmd.Stderr = &errBuf
	err := cmd.Run()
	exitCode := 0
	if err != nil {
		if ee, ok := err.(*exec.ExitError); ok {
			exitCode = ee.ExitCode()
		} else {
			exitCode = -1
		}
	}
	return &CodeResult{
		SandboxID: "ccache-" + lang,
		Language:  lang,
		ExitCode:  exitCode,
		Stdout:    outBuf.String(),
		Stderr:    errBuf.String(),
		Duration:  time.Since(start),
		TimedOut:  runCtx.Err() == context.DeadlineExceeded,
	}, true, nil
}

func (cc *CompileCache) compile(ctx context.Context, lang, code, binPath string) (*CodeResult, error) {
	tmpDir, err := os.MkdirTemp("", "cellbox-build-"+lang+"-")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(tmpDir)

	var srcName string
	var cmd *exec.Cmd
	switch lang {
	case "c":
		srcName = "main.c"
		cmd = exec.CommandContext(ctx, "gcc", srcName, "-o", binPath)
	case "cpp":
		srcName = "main.cpp"
		cmd = exec.CommandContext(ctx, "g++", "-std=c++17", srcName, "-o", binPath)
	case "rust":
		srcName = "main.rs"
		cmd = exec.CommandContext(ctx, "rustc", srcName, "-o", binPath)
	case "go":
		srcName = "main.go"
		cmd = exec.CommandContext(ctx, "go", "build", "-o", binPath, srcName)
	case "csharp":
		srcName = "Program.cs"
		csproj := `<Project Sdk="Microsoft.NET.Sdk"><PropertyGroup><OutputType>Exe</OutputType><TargetFramework>net8.0</TargetFramework><ImplicitUsings>enable</ImplicitUsings></PropertyGroup></Project>`
		_ = os.WriteFile(filepath.Join(tmpDir, "App.csproj"), []byte(csproj), 0o600)
		outDir := filepath.Join(tmpDir, "out")
		cmd = exec.CommandContext(ctx, "dotnet", "build", "-c", "Release", "-o", outDir, "--nologo", "-v", "q")
		if err := os.WriteFile(filepath.Join(tmpDir, srcName), []byte(code), 0o600); err != nil {
			return nil, err
		}
		cmd.Dir = tmpDir
		var ob, eb bytes.Buffer
		cmd.Stdout, cmd.Stderr = &ob, &eb
		if err := cmd.Run(); err != nil {
			return &CodeResult{SandboxID: "ccache-csharp", Language: lang, ExitCode: 1, Stdout: ob.String(), Stderr: eb.String()}, nil
		}
		exeSrc := filepath.Join(outDir, "App")
		if runtime.GOOS == "windows" {
			exeSrc += ".exe"
		}
		// Copy App.exe + App.dll + App.runtimeconfig.json into binPath's dir or copy exe
		if b, rErr := os.ReadFile(exeSrc); rErr == nil {
			_ = os.WriteFile(binPath, b, 0o755)
		}
		for _, extra := range []string{"App.dll", "App.runtimeconfig.json", "App.deps.json"} {
			if b, rErr := os.ReadFile(filepath.Join(outDir, extra)); rErr == nil {
				_ = os.WriteFile(filepath.Join(filepath.Dir(binPath), extra), b, 0o644)
			}
		}
		return nil, nil
	}
	if err := os.WriteFile(filepath.Join(tmpDir, srcName), []byte(code), 0o600); err != nil {
		return nil, err
	}
	cmd.Dir = tmpDir
	if lang == "go" {
		// Use a persistent GOCACHE in temp so Go stdlib packages stay cached.
		goCache := filepath.Join(cc.dir, "gocache")
		_ = os.MkdirAll(goCache, 0o755)
		cmd.Env = append(os.Environ(), "GOCACHE="+goCache)
	}

	var outBuf, errBuf bytes.Buffer
	cmd.Stdout = &outBuf
	cmd.Stderr = &errBuf
	if err := cmd.Run(); err != nil {
		exitCode := 1
		if ee, ok := err.(*exec.ExitError); ok {
			exitCode = ee.ExitCode()
		}
		return &CodeResult{
			SandboxID: "ccache-" + lang,
			Language:  lang,
			ExitCode:  exitCode,
			Stdout:    outBuf.String(),
			Stderr:    errBuf.String(),
			TimedOut:  ctx.Err() == context.DeadlineExceeded,
		}, nil
	}
	_ = fmt.Sprintf("")
	return nil, nil
}
