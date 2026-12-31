//go:build windows

package osbox

import (
	"context"
	"errors"
	"io"
	"os/exec"
	"strings"
	"unsafe"

	"cellbox/internal/sandbox"
	"golang.org/x/sys/windows"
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
		cmd = exec.Command("cmd", "/C", req.Shell)
	}

	cmd.Dir = root
	cmd.Env = sanitizedEnv(root, req.Env)
	if req.Stdin != "" {
		cmd.Stdin = strings.NewReader(req.Stdin)
	}
	if stdout != nil {
		cmd.Stdout = stdout
	}
	if stderr != nil {
		cmd.Stderr = stderr
	}

	// Create a Windows Job Object to enforce memory, process-count, UI isolation, and kill-on-close limits.
	job, jobErr := windows.CreateJobObject(nil, nil)
	if jobErr == nil {
		defer windows.CloseHandle(job)

		info := buildJobLimits(sb.Config.Limits)
		_, _ = windows.SetInformationJobObject(
			job,
			windows.JobObjectExtendedLimitInformation,
			uintptr(unsafe.Pointer(&info)),
			uint32(unsafe.Sizeof(info)),
		)
		var ui struct {
			UIRestrictionsClass uint32
		}
		// Prevent sandboxed processes from accessing host clipboard, display settings, or desktop.
		ui.UIRestrictionsClass = 0x00000004 | 0x00000008 | 0x00000010 | 0x00000020
		_, _ = windows.SetInformationJobObject(
			job,
			windows.JobObjectBasicUIRestrictions,
			uintptr(unsafe.Pointer(&ui)),
			uint32(unsafe.Sizeof(ui)),
		)
	}

	if err := cmd.Start(); err != nil {
		return -1, err
	}

	if jobErr == nil && cmd.Process != nil {
		if hProc, oErr := windows.OpenProcess(windows.PROCESS_SET_QUOTA|windows.PROCESS_TERMINATE, false, uint32(cmd.Process.Pid)); oErr == nil {
			_ = windows.AssignProcessToJobObject(job, hProc)
			_ = windows.CloseHandle(hProc)
		}
	}

	done := make(chan error, 1)
	go func() {
		done <- cmd.Wait()
	}()

	select {
	case <-ctx.Done():
		if jobErr == nil {
			_ = windows.TerminateJobObject(job, 1)
		} else if cmd.Process != nil {
			_ = cmd.Process.Kill()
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

func buildJobLimits(limits sandbox.ResourceLimits) windows.JOBOBJECT_EXTENDED_LIMIT_INFORMATION {
	var info windows.JOBOBJECT_EXTENDED_LIMIT_INFORMATION
	info.BasicLimitInformation.LimitFlags = windows.JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE
	if limits.MemoryMB > 0 {
		info.BasicLimitInformation.LimitFlags |= windows.JOB_OBJECT_LIMIT_JOB_MEMORY
		info.JobMemoryLimit = uintptr(limits.MemoryMB) * 1024 * 1024
	}
	if limits.PIDsLimit > 0 {
		info.BasicLimitInformation.LimitFlags |= windows.JOB_OBJECT_LIMIT_ACTIVE_PROCESS
		info.BasicLimitInformation.ActiveProcessLimit = uint32(limits.PIDsLimit)
	}
	return info
}
