//go:build linux

package osbox

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"

	"cellbox/internal/sandbox"
)

func buildLinuxSysProcAttr(enableNamespaces bool) *syscall.SysProcAttr {
	attr := &syscall.SysProcAttr{
		Setpgid:   true,
		Pdeathsig: syscall.SIGKILL,
	}
	if enableNamespaces {
		attr.Cloneflags = syscall.CLONE_NEWUSER | syscall.CLONE_NEWUTS | syscall.CLONE_NEWIPC
		attr.UidMappings = []syscall.SysProcIDMap{{ContainerID: 0, HostID: os.Getuid(), Size: 1}}
		attr.GidMappings = []syscall.SysProcIDMap{{ContainerID: 0, HostID: os.Getgid(), Size: 1}}
	}
	return attr
}

func applyCgroupV2Limits(sbID string, pid int, limits sandbox.ResourceLimits) func() {
	cgDir := filepath.Join("/sys/fs/cgroup/cellbox", sbID)
	if err := os.MkdirAll(cgDir, 0o755); err != nil {
		return func() {}
	}
	if limits.MemoryMB > 0 {
		_ = os.WriteFile(filepath.Join(cgDir, "memory.max"), []byte(strconv.FormatInt(limits.MemoryMB*1024*1024, 10)), 0o644)
	}
	if limits.PIDsLimit > 0 {
		_ = os.WriteFile(filepath.Join(cgDir, "pids.max"), []byte(strconv.FormatInt(limits.PIDsLimit, 10)), 0o644)
	}
	if limits.CPUs > 0 {
		quota := int64(limits.CPUs * 100000)
		_ = os.WriteFile(filepath.Join(cgDir, "cpu.max"), []byte(fmt.Sprintf("%d 100000", quota)), 0o644)
	}
	_ = os.WriteFile(filepath.Join(cgDir, "cgroup.procs"), []byte(strconv.Itoa(pid)), 0o644)
	return func() { _ = os.Remove(cgDir) }
}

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
	useNS := os.Getenv("CELLBOX_LINUX_NS") == "1"
	cmd.SysProcAttr = buildLinuxSysProcAttr(useNS)
	if req.Stdin != "" {
		cmd.Stdin = strings.NewReader(req.Stdin)
	}
	if stdout != nil {
		cmd.Stdout = stdout
	}
	if stderr != nil {
		cmd.Stderr = stderr
	}

	if err := cmd.Start(); err != nil && useNS {
		// Fallback gracefully if unprivileged user namespaces are disabled by sysctl
		cmd.SysProcAttr = buildLinuxSysProcAttr(false)
		err = cmd.Start()
		if err != nil {
			return -1, err
		}
	} else if err != nil {
		return -1, err
	}

	if cmd.Process != nil {
		cleanupCG := applyCgroupV2Limits(sb.ID, cmd.Process.Pid, sb.Config.Limits)
		defer cleanupCG()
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
