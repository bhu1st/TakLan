//go:build !windows

package agentmgr

import (
	"os/exec"
	"path/filepath"
)

func EnsureStartupRegistration(agentExePath string) error {
	return nil
}

func RemoveStartupRegistration() error {
	return nil
}

func spawnDetachedProcess(exePath string, args ...string) error {
	cmd := exec.Command(exePath, args...)
	cmd.Dir = filepath.Dir(exePath)
	if err := cmd.Start(); err != nil {
		return err
	}
	if cmd.Process != nil {
		_ = cmd.Process.Release()
	}
	return nil
}
