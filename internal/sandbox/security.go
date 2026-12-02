package sandbox

import (
	"errors"
	"path"
	"strings"
)

var ErrUnsafePath = errors.New("unsafe or invalid container path")

// CleanContainerPath validates and normalizes an absolute POSIX path inside the container.
func CleanContainerPath(p string) (string, error) {
	if strings.ContainsRune(p, 0) {
		return "", fmtUnsafe("null byte in path")
	}
	trimmed := strings.TrimSpace(p)
	if trimmed == "" {
		return "", fmtUnsafe("empty path")
	}
	if !strings.HasPrefix(trimmed, "/") {
		trimmed = path.Join(DefaultWorkspaceDir, trimmed)
	}
	cleaned := path.Clean(trimmed)
	if cleaned == "." || !strings.HasPrefix(cleaned, "/") {
		return "", fmtUnsafe("path must be absolute")
	}
	return cleaned, nil
}

// CleanWorkspacePath ensures a path resolves inside /workspace, blocking traversal outside it.
func CleanWorkspacePath(p string) (string, error) {
	cleaned, err := CleanContainerPath(p)
	if err != nil {
		return "", err
	}
	if cleaned != DefaultWorkspaceDir && !strings.HasPrefix(cleaned, DefaultWorkspaceDir+"/") {
		return "", fmtUnsafe("path escapes /workspace: " + cleaned)
	}
	return cleaned, nil
}

func fmtUnsafe(reason string) error {
	return errors.Join(ErrUnsafePath, errors.New(reason))
}
