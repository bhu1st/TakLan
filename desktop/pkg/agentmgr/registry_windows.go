//go:build windows

package agentmgr

import (
	"fmt"
	"os/exec"
	"path/filepath"
	"syscall"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"
)

const (
	runRegistryPath = `Software\Microsoft\Windows\CurrentVersion\Run`
	agentRunValue   = "TakLanAgent"
	legacyRunValue  = "TalkLan"
)

// EnsureStartupRegistration idempotently registers taklan-agent.exe under HKCU Run
// and removes any legacy TalkLan UI Run entry.
func EnsureStartupRegistration(agentExePath string) error {
	absPath, err := filepath.Abs(agentExePath)
	if err != nil {
		absPath = agentExePath
	}
	expectedCmd := fmt.Sprintf(`"%s"`, absPath)

	k, _, err := registry.CreateKey(registry.CURRENT_USER, runRegistryPath, registry.QUERY_VALUE|registry.SET_VALUE)
	if err != nil {
		return err
	}
	defer k.Close()

	// Remove legacy monolithic UI autostart entry if present
	if legacyVal, _, legacyErr := k.GetStringValue(legacyRunValue); legacyErr == nil && legacyVal != "" {
		_ = k.DeleteValue(legacyRunValue)
	}

	currentVal, _, err := k.GetStringValue(agentRunValue)
	if err == nil && currentVal == expectedCmd {
		return nil
	}
	return k.SetStringValue(agentRunValue, expectedCmd)
}

// RemoveStartupRegistration removes TakLanAgent and legacy TalkLan HKCU Run entries.
func RemoveStartupRegistration() error {
	k, err := registry.OpenKey(registry.CURRENT_USER, runRegistryPath, registry.SET_VALUE)
	if err != nil {
		if err == registry.ErrNotExist {
			return nil
		}
		return err
	}
	defer k.Close()

	var firstErr error
	for _, name := range []string{agentRunValue, legacyRunValue} {
		if delErr := k.DeleteValue(name); delErr != nil && delErr != registry.ErrNotExist && firstErr == nil {
			firstErr = delErr
		}
	}
	return firstErr
}

func spawnDetachedProcess(exePath string, args ...string) error {
	cmd := exec.Command(exePath, args...)
	cmd.Dir = filepath.Dir(exePath)
	cmd.SysProcAttr = &syscall.SysProcAttr{
		CreationFlags: windows.CREATE_NO_WINDOW | windows.DETACHED_PROCESS,
	}
	if err := cmd.Start(); err != nil {
		return err
	}
	if cmd.Process != nil {
		_ = cmd.Process.Release()
	}
	return nil
}
