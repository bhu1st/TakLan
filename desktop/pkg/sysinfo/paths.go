package sysinfo

import (
	"os"
	"path/filepath"
	"runtime"
)

// GetUserDataDir returns the per-user local data directory for TakLan runtime state and agent binaries.
func GetUserDataDir() string {
	if runtime.GOOS == "windows" {
		if localAppData := os.Getenv("LOCALAPPDATA"); localAppData != "" {
			return filepath.Join(localAppData, "TakLan")
		}
	}
	if cacheDir, err := os.UserCacheDir(); err == nil && cacheDir != "" {
		return filepath.Join(cacheDir, "TakLan")
	}
	if configDir, err := os.UserConfigDir(); err == nil && configDir != "" {
		return filepath.Join(configDir, "TakLan")
	}
	return filepath.Join(".", "TakLan")
}

// GetUserConfigDataDir returns the per-user roaming/config directory used for persistent chat history.
func GetUserConfigDataDir() string {
	if configDir, err := os.UserConfigDir(); err == nil && configDir != "" {
		return filepath.Join(configDir, "taklan")
	}
	return GetUserDataDir()
}

// GetAgentDir returns the per-user directory where taklan-agent.exe is installed.
func GetAgentDir() string {
	return filepath.Join(GetUserDataDir(), "agent")
}

// GetAgentExePath returns the full path to the per-user taklan-agent binary.
func GetAgentExePath() string {
	name := "taklan-agent"
	if runtime.GOOS == "windows" {
		name += ".exe"
	}
	return filepath.Join(GetAgentDir(), name)
}

// GetUIPathFile returns the file storing the path to the launching taklan UI executable.
func GetUIPathFile() string {
	return filepath.Join(GetUserDataDir(), "ui_path.txt")
}

// GetIPCLockPath returns the path to the per-user IPC endpoint metadata file.
func GetIPCLockPath() string {
	return filepath.Join(GetUserDataDir(), "ipc.json")
}
