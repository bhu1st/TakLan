package agentmgr

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"log"
	"os"
	"path/filepath"
	"strings"
	"time"

	"taklan/pkg/ipc"
	"taklan/pkg/sysinfo"
)

const agentMutexName = `Local\TakLanAgent`

func sha256Bytes(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

func sha256File(path string) string {
	f, err := os.Open(path)
	if err != nil {
		return ""
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return ""
	}
	return hex.EncodeToString(h.Sum(nil))
}

func isAgentUpToDate(expectedVersion, expectedHash, diskHash string, running *ipc.EndpointInfo) bool {
	if expectedHash == "" || diskHash != expectedHash {
		return false
	}
	if running == nil {
		return false
	}
	if expectedVersion != "" && running.Version != expectedVersion {
		return false
	}
	if running.BinaryHash != "" && running.BinaryHash != expectedHash {
		return false
	}
	return true
}

func ensureBinaryOnDisk(targetPath string, payload []byte) (bool, error) {
	if len(payload) == 0 {
		return false, fmt.Errorf("embedded agent binary is empty")
	}

	expectedHash := sha256Bytes(payload)
	if sha256File(targetPath) == expectedHash {
		return false, nil
	}

	dir := filepath.Dir(targetPath)
	if err := os.MkdirAll(dir, 0700); err != nil {
		return false, err
	}

	tmpPath := targetPath + ".tmp"
	if err := os.WriteFile(tmpPath, payload, 0755); err != nil {
		return false, err
	}

	if err := os.Rename(tmpPath, targetPath); err != nil {
		// On Windows, a running .exe cannot be overwritten directly, but CAN be renamed aside.
		oldPath := targetPath + ".old"
		_ = os.Remove(oldPath)
		if renameErr := os.Rename(targetPath, oldPath); renameErr == nil {
			if retryErr := os.Rename(tmpPath, targetPath); retryErr == nil {
				return true, nil
			}
		}
		_ = os.Remove(tmpPath)
		return false, err
	}

	return true, nil
}

func writeUIPathIfChanged(uiPathFile, uiExePath string) {
	if uiExePath == "" {
		return
	}
	absUI, err := filepath.Abs(uiExePath)
	if err != nil {
		absUI = uiExePath
	}
	existing, err := os.ReadFile(uiPathFile)
	if err == nil && strings.TrimSpace(string(existing)) == absUI {
		return
	}
	_ = os.MkdirAll(filepath.Dir(uiPathFile), 0700)
	_ = os.WriteFile(uiPathFile, []byte(absUI), 0600)
}

func tryConnectAgent() (*ipc.Client, ipc.EndpointInfo, error) {
	info, err := ipc.ReadEndpointFile(sysinfo.GetIPCLockPath())
	if err != nil {
		return nil, ipc.EndpointInfo{}, err
	}
	return ipc.Dial(info, false, nil)
}

func waitForMutexFree(timeout time.Duration) {
	deadline := time.Now().Add(timeout)
	for time.Now().Before(deadline) {
		m, acquired, err := sysinfo.AcquireMutex(agentMutexName)
		if err == nil && acquired {
			if m != nil {
				_ = m.Close()
			}
			return
		}
		time.Sleep(100 * time.Millisecond)
	}
}

func stopRunningAgent(pidHint int) {
	if cli, info, err := tryConnectAgent(); err == nil {
		if info.PID > 0 {
			pidHint = info.PID
		}
		_ = cli.Call("shutdown", nil, nil)
		cli.Close()
		waitForMutexFree(4 * time.Second)
	}

	// If mutex is still held after graceful shutdown, terminate stale process by PID.
	if m, acquired, err := sysinfo.AcquireMutex(agentMutexName); err == nil && acquired {
		if m != nil {
			_ = m.Close()
		}
		return
	}
	if pidHint > 0 && pidHint != os.Getpid() {
		if proc, findErr := os.FindProcess(pidHint); findErr == nil {
			_ = proc.Kill()
			waitForMutexFree(2 * time.Second)
		}
	}
}

// EnsureInstalledAndRunning idempotently verifies that the embedded taklan-agent.exe version
// matches the per-user installed binary and running agent process, ensures HKCU Run startup
// registration, starts the agent if not running, and returns its IPC endpoint metadata.
func EnsureInstalledAndRunning(expectedVersion, uiExePath string) (ipc.EndpointInfo, error) {
	agentExePath := sysinfo.GetAgentExePath()
	writeUIPathIfChanged(sysinfo.GetUIPathFile(), uiExePath)

	// Best-effort cleanup of any previous upgrade's .old binary
	_ = os.Remove(agentExePath + ".old")

	expectedHash := sha256Bytes(embeddedAgentBinary)
	diskHash := sha256File(agentExePath)

	var runningInfo *ipc.EndpointInfo
	if cli, info, err := tryConnectAgent(); err == nil {
		runningInfo = &info
		cli.Close()
	}

	if isAgentUpToDate(expectedVersion, expectedHash, diskHash, runningInfo) {
		if err := EnsureStartupRegistration(agentExePath); err != nil {
			log.Printf("[AgentMgr] Startup registration warning: %v", err)
		}
		return *runningInfo, nil
	}

	// Running agent exists with an older/mismatched version or hash -> shut it down first
	if runningInfo != nil {
		log.Printf("[AgentMgr] Upgrading running agent (running v%s -> expected v%s)...", runningInfo.Version, expectedVersion)
		stopRunningAgent(runningInfo.PID)
	} else {
		// In case an agent is running without a readable ipc.json, wait briefly if mutex is held
		if m, acquired, err := sysinfo.AcquireMutex(agentMutexName); err == nil && acquired {
			if m != nil {
				_ = m.Close()
			}
		} else {
			stopRunningAgent(0)
		}
	}

	if _, err := ensureBinaryOnDisk(agentExePath, embeddedAgentBinary); err != nil {
		return ipc.EndpointInfo{}, fmt.Errorf("failed to install taklan-agent: %w", err)
	}

	if err := EnsureStartupRegistration(agentExePath); err != nil {
		log.Printf("[AgentMgr] Startup registration warning: %v", err)
	}

	// Check once more if another launcher started the up-to-date agent concurrently
	if cli, info, err := tryConnectAgent(); err == nil {
		cli.Close()
		if info.Version == expectedVersion && info.BinaryHash == expectedHash {
			return info, nil
		}
	}

	var args []string
	if uiExePath != "" {
		args = append(args, "--ui-path", uiExePath)
	}
	if err := spawnDetachedProcess(agentExePath, args...); err != nil {
		return ipc.EndpointInfo{}, fmt.Errorf("failed to start taklan-agent: %w", err)
	}

	deadline := time.Now().Add(6 * time.Second)
	for time.Now().Before(deadline) {
		if cli, info, err := tryConnectAgent(); err == nil {
			cli.Close()
			return info, nil
		}
		time.Sleep(100 * time.Millisecond)
	}

	return ipc.EndpointInfo{}, fmt.Errorf("taklan-agent started but IPC did not become ready in time")
}

// UninstallAgent stops the per-user agent, removes startup registration, and deletes agent binaries.
// When purgeData is true, per-user chat history and local data directories are also removed.
func UninstallAgent(purgeData bool) error {
	stopRunningAgent(0)

	if err := RemoveStartupRegistration(); err != nil {
		return err
	}

	_ = os.Remove(sysinfo.GetIPCLockPath())
	_ = os.Remove(sysinfo.GetUIPathFile())
	_ = os.Remove(filepath.Join(sysinfo.GetUserDataDir(), "agent.log"))
	_ = os.RemoveAll(sysinfo.GetAgentDir())

	if purgeData {
		_ = os.RemoveAll(sysinfo.GetUserDataDir())
		_ = os.RemoveAll(sysinfo.GetUserConfigDataDir())
	}

	return nil
}
