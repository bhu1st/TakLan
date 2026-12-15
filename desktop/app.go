package main

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sync"
	"time"

	"taklan/pkg/agentmgr"
	"taklan/pkg/db"
	"taklan/pkg/ipc"
	"taklan/pkg/network"
	"taklan/pkg/sysinfo"

	wailsRuntime "github.com/wailsapp/wails/v2/pkg/runtime"
)

type CombinedPeer = ipc.CombinedPeer
type InitialState = ipc.StateSnapshot

// App struct is a thin Wails UI bridge communicating with the per-user taklan-agent process.
type App struct {
	ctx              context.Context
	appVersion       string
	initialFocusPeer string
	ipcClient        *ipc.Client
	ipcMu            sync.RWMutex
	lastState        InitialState
	stateMu          sync.RWMutex
	stopCh           chan struct{}
	stopOnce         sync.Once
}

// NewApp creates a new App application struct.
func NewApp(appVersion, initialFocusPeer string) *App {
	hostname := sysinfo.GetHostname()
	return &App{
		appVersion:       appVersion,
		initialFocusPeer: initialFocusPeer,
		stopCh:           make(chan struct{}),
		lastState: InitialState{
			MyPeer: network.Peer{
				ID:       "connecting",
				Nickname: hostname,
				IP:       sysinfo.GetLocalIP(),
				Hostname: hostname,
			},
			IsDiscovering: true,
			ServerAddr:    "Connecting to agent...",
			Peers:         make([]CombinedPeer, 0),
		},
	}
}

// startup is called when the Wails UI starts.
func (a *App) startup(ctx context.Context) {
	a.ctx = ctx
	go a.ensureAndConnectLoop()
}

func (a *App) ensureAndConnectLoop() {
	exePath, _ := os.Executable()

	for {
		select {
		case <-a.stopCh:
			return
		default:
		}

		info, err := agentmgr.EnsureInstalledAndRunning(a.appVersion, exePath)
		if err != nil {
			log.Printf("[UI] Failed to ensure/start taklan-agent: %v", err)
			a.stateMu.Lock()
			a.lastState.IsConnected = false
			a.lastState.IsDiscovering = false
			a.lastState.ConnectionError = fmt.Sprintf("Background agent error: %v", err)
			state := a.lastState
			a.stateMu.Unlock()
			wailsRuntime.EventsEmit(a.ctx, "initial-state-updated", state)

			select {
			case <-a.stopCh:
				return
			case <-time.After(3 * time.Second):
				continue
			}
		}

		var cli *ipc.Client
		cli, _, err = ipc.Dial(info, true, a.onAgentEvent, func(discErr error) {
			a.onAgentDisconnected(cli, discErr)
		})
		if err != nil {
			log.Printf("[UI] Failed to dial taklan-agent IPC: %v", err)
			select {
			case <-a.stopCh:
				return
			case <-time.After(1 * time.Second):
				continue
			}
		}

		a.ipcMu.Lock()
		old := a.ipcClient
		a.ipcClient = cli
		a.ipcMu.Unlock()
		if old != nil {
			old.Close()
		}

		var snapshot InitialState
		if err := cli.Call("get_state", nil, &snapshot); err == nil {
			a.stateMu.Lock()
			a.lastState = snapshot
			a.stateMu.Unlock()
			wailsRuntime.EventsEmit(a.ctx, "initial-state-updated", snapshot)
			wailsRuntime.EventsEmit(a.ctx, "peers-updated", snapshot.Peers)
		}

		a.stateMu.RLock()
		focusPeer := a.initialFocusPeer
		a.stateMu.RUnlock()
		if focusPeer != "" {
			wailsRuntime.EventsEmit(a.ctx, "focus-peer", focusPeer)
		}
		return
	}
}

func (a *App) onAgentDisconnected(cli *ipc.Client, err error) {
	a.ipcMu.Lock()
	if a.ipcClient != cli {
		a.ipcMu.Unlock()
		return
	}
	a.ipcClient = nil
	a.ipcMu.Unlock()

	select {
	case <-a.stopCh:
		return
	default:
	}

	log.Printf("[UI] Disconnected from taklan-agent (%v); reconnecting...", err)
	a.stateMu.Lock()
	a.lastState.IsConnected = false
	a.lastState.ConnectionError = "Reconnecting to background agent..."
	state := a.lastState
	a.stateMu.Unlock()
	wailsRuntime.EventsEmit(a.ctx, "initial-state-updated", state)

	go a.ensureAndConnectLoop()
}

func (a *App) onAgentEvent(event string, raw json.RawMessage) {
	if a.ctx == nil {
		return
	}

	if event == "show-window" {
		var payload ipc.ShowWindowEvent
		_ = json.Unmarshal(raw, &payload)
		wailsRuntime.WindowUnminimise(a.ctx)
		wailsRuntime.WindowShow(a.ctx)
		if payload.TargetHostname != "" {
			wailsRuntime.EventsEmit(a.ctx, "focus-peer", payload.TargetHostname)
		}
		return
	}

	if event == "initial-state-updated" {
		var state InitialState
		if err := json.Unmarshal(raw, &state); err == nil {
			a.stateMu.Lock()
			a.lastState = state
			a.stateMu.Unlock()
			wailsRuntime.EventsEmit(a.ctx, event, state)
			return
		}
	}

	var decoded interface{}
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, &decoded); err != nil {
			return
		}
	}
	wailsRuntime.EventsEmit(a.ctx, event, decoded)
}

func (a *App) getIPC() (*ipc.Client, error) {
	a.ipcMu.RLock()
	cli := a.ipcClient
	a.ipcMu.RUnlock()
	if cli == nil {
		return nil, fmt.Errorf("background agent is not connected yet")
	}
	return cli, nil
}

// shutdown closes only the UI connection; taklan-agent keeps running in the background.
func (a *App) shutdown(ctx context.Context) {
	a.stopOnce.Do(func() {
		close(a.stopCh)
	})
	a.ipcMu.Lock()
	cli := a.ipcClient
	a.ipcClient = nil
	a.ipcMu.Unlock()
	if cli != nil {
		cli.Close()
	}
}

// MinimizeToTray hides the application window.
func (a *App) MinimizeToTray() {
	wailsRuntime.WindowHide(a.ctx)
}

// GetPendingFocusPeer returns and clears any --focus-peer target passed on launch.
func (a *App) GetPendingFocusPeer() string {
	a.stateMu.Lock()
	defer a.stateMu.Unlock()
	target := a.initialFocusPeer
	a.initialFocusPeer = ""
	return target
}

// GetInitialState returns the node connection details & initial peer list.
func (a *App) GetInitialState() InitialState {
	if cli, err := a.getIPC(); err == nil {
		var snapshot InitialState
		if callErr := cli.Call("get_state", nil, &snapshot); callErr == nil {
			a.stateMu.Lock()
			a.lastState = snapshot
			a.stateMu.Unlock()
			return snapshot
		}
	}
	a.stateMu.RLock()
	defer a.stateMu.RUnlock()
	return a.lastState
}

// ConnectToHost manually connects the node as a Client to a specific host IP[:port].
func (a *App) ConnectToHost(hostInput string) (InitialState, error) {
	cli, err := a.getIPC()
	if err != nil {
		return a.GetInitialState(), err
	}
	var snapshot InitialState
	if err := cli.Call("connect_host", map[string]string{"hostInput": hostInput}, &snapshot); err != nil {
		return a.GetInitialState(), err
	}
	a.stateMu.Lock()
	a.lastState = snapshot
	a.stateMu.Unlock()
	return snapshot, nil
}

// RescanNetwork scans the LAN for an active host server and connects if found.
func (a *App) RescanNetwork() (InitialState, error) {
	cli, err := a.getIPC()
	if err != nil {
		return a.GetInitialState(), err
	}
	var snapshot InitialState
	if err := cli.Call("rescan", nil, &snapshot); err != nil {
		return a.GetInitialState(), err
	}
	a.stateMu.Lock()
	a.lastState = snapshot
	a.stateMu.Unlock()
	return snapshot, nil
}

// GetMessageHistory returns messages for target hostname/ID with cursor pagination.
func (a *App) GetMessageHistory(targetHostname, targetID string, beforeTimestamp int64, limit int) ([]db.MessageRecord, error) {
	cli, err := a.getIPC()
	if err != nil {
		return []db.MessageRecord{}, nil
	}
	var res []db.MessageRecord
	if err := cli.Call("get_messages", ipc.HistoryQuery{
		TargetHostname:  targetHostname,
		TargetID:        targetID,
		BeforeTimestamp: beforeTimestamp,
		Limit:           limit,
	}, &res); err != nil {
		return nil, err
	}
	return res, nil
}

// GetFileOffersHistory returns historical file offers with cursor pagination.
func (a *App) GetFileOffersHistory(targetHostname, targetID string, beforeTimestamp int64, limit int) ([]db.FileOfferRecord, error) {
	cli, err := a.getIPC()
	if err != nil {
		return []db.FileOfferRecord{}, nil
	}
	var res []db.FileOfferRecord
	if err := cli.Call("get_file_offers", ipc.HistoryQuery{
		TargetHostname:  targetHostname,
		TargetID:        targetID,
		BeforeTimestamp: beforeTimestamp,
		Limit:           limit,
	}, &res); err != nil {
		return nil, err
	}
	return res, nil
}

// OpenFile opens a local file or folder with the system default application.
func (a *App) OpenFile(filePath string) error {
	if filePath == "" {
		return fmt.Errorf("file path is empty")
	}
	cleanPath := filepath.Clean(filePath)
	if runtime.GOOS == "windows" {
		return exec.Command("cmd", "/c", "start", "", cleanPath).Run()
	} else if runtime.GOOS == "darwin" {
		return exec.Command("open", cleanPath).Run()
	}
	return exec.Command("xdg-open", cleanPath).Run()
}

// SetNickname updates nickname network-wide.
func (a *App) SetNickname(newNick string) (bool, error) {
	cli, err := a.getIPC()
	if err != nil {
		return false, err
	}
	var res struct {
		OK bool `json:"ok"`
	}
	if err := cli.Call("set_nickname", map[string]string{"nickname": newNick}, &res); err != nil {
		return false, err
	}
	return res.OK, nil
}

// SendChatMessage sends a message to the public channel or direct target.
func (a *App) SendChatMessage(targetID, targetHostname, content, replyToID, replyToNick, replyToContent string) error {
	cli, err := a.getIPC()
	if err != nil {
		return err
	}
	return cli.Call("send_chat", ipc.SendChatParams{
		TargetID:       targetID,
		TargetHostname: targetHostname,
		Content:        content,
		ReplyToID:      replyToID,
		ReplyToNick:    replyToNick,
		ReplyToContent: replyToContent,
	}, nil)
}

// SendPing sends a buzz alert to a peer or all peers.
func (a *App) SendPing(targetID string) error {
	cli, err := a.getIPC()
	if err != nil {
		return err
	}
	return cli.Call("send_ping", map[string]string{"targetId": targetID}, nil)
}

// SelectAndSendFile opens OS file picker and offers the selected file via the background agent.
func (a *App) SelectAndSendFile(targetID string) (string, error) {
	cli, err := a.getIPC()
	if err != nil {
		return "", err
	}

	filePath, err := wailsRuntime.OpenFileDialog(a.ctx, wailsRuntime.OpenDialogOptions{
		Title: "Select File to Send over LAN",
	})
	if err != nil || filePath == "" {
		return "", err
	}

	var res struct {
		TransferID string `json:"transferId"`
	}
	if err := cli.Call("send_file", ipc.SendFileParams{
		TargetID: targetID,
		FilePath: filePath,
	}, &res); err != nil {
		return "", err
	}
	return res.TransferID, nil
}

// AcceptFileTransfer prompts recipient for save location and instructs agent to accept stream.
func (a *App) AcceptFileTransfer(transferID string) error {
	cli, err := a.getIPC()
	if err != nil {
		return err
	}

	var summary ipc.FileOfferSummary
	if err := cli.Call("get_file_offer_info", map[string]string{"transferId": transferID}, &summary); err != nil {
		return err
	}

	savePath, err := wailsRuntime.SaveFileDialog(a.ctx, wailsRuntime.SaveDialogOptions{
		Title:           fmt.Sprintf("Save %s from %s", summary.FileName, summary.SenderNick),
		DefaultFilename: summary.FileName,
	})
	if err != nil || savePath == "" {
		return a.RejectFileTransfer(transferID)
	}

	return cli.Call("accept_file", ipc.AcceptFileParams{
		TransferID: transferID,
		SavePath:   savePath,
	}, nil)
}

// RejectFileTransfer declines an incoming file transfer.
func (a *App) RejectFileTransfer(transferID string) error {
	cli, err := a.getIPC()
	if err != nil {
		return err
	}
	return cli.Call("reject_file", map[string]string{"transferId": transferID}, nil)
}
