//go:build linux

package osbox

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"strings"
	"syscall"

	"cellbox/internal/sandbox"
)

func runIsolatedProcess(ctx context.Context, d *Driver, sb *sandbox.Sandbox, root string, req sandbox.ExecRequest, stdout, stderr io.Writer) (int, error) {
	var cmd *exec.Cmd
	if len(req.Cmd) > 0 {
		args := make([]string, len(req.Cmd)-1)
		for i, a := range req.Cmd[1:] {
			if strings.HasPrefix(a, "/workspace/") || strings.HasPrefix(a, "/tmp/") {
				if resolved, rErr := d.resolvePath(sb, a); rErr == nil {
					a = resolved
				}
			}
			args[i] = a
		}
		cmd = exec.Command(req.Cmd[0], args...)
	} else {
		prefix := ""
		if sb.Config.Limits.MemoryMB > 0 {
			prefix += fmt.Sprintf("ulimit -v %d 2>/dev/null || true; ", sb.Config.Limits.MemoryMB*1024)
		}
		if sb.Config.Limits.PIDsLimit > 0 {
			prefix += fmt.Sprintf("ulimit -u %d 2>/dev/null || true; ", sb.Config.Limits.PIDsLimit)
		}
		cmd = exec.Command("/bin/sh", "-c", prefix+req.Shell)
	}

	cmd.Dir = root
	cmd.Env = sanitizedEnv(root, req.Env)
	cmd.SysProcAttr = &syscall.SysProcAttr{
		Setpgid:   true,
		Pdeathsig: syscall.SIGKILL,
	}
	if req.Stdin != "" {
		cmd.Stdin = strings.NewReader(req.Stdin)
	}
	if stdout != nil {
		cmd.Stdout = stdout
	}
	if stderr != nil {
		cmd.Stderr = stderr
	}

	if err := cmd.Start(); err != nil {
		return -1, err
	}

	done := make(chan error, 1)
	go func() {
		done <- cmd.Wait()
	}()

	select {
	case <-ctx.Done():
		if cmd.Process != nil {
			_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		}
		<-done
		return -1, ctx.Err()
	case err := <-done:
		if err == nil {
			return 0, nil
		}
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) {
			return exitErr.ExitCode(), nil
		}
		return -1, err
	}
}
