package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"log"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"

	"taklan/pkg/db"
	"taklan/pkg/engine"
	"taklan/pkg/ipc"
	"taklan/pkg/sysinfo"
	"taklan/pkg/systray"
)

// Version is injected at build time via -ldflags "-X main.Version=..."
var Version = "1.3.0"

const (
	agentMutexName = `Local\TakLanAgent`
	autoStartName  = "TakLanAgent"
)

func computeFileSHA256(path string) string {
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

func readUIPath() string {
	data, err := os.ReadFile(sysinfo.GetUIPathFile())
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(data))
}

func setupLogging() *os.File {
	logDir := sysinfo.GetUserDataDir()
	if err := os.MkdirAll(logDir, 0700); err != nil {
		return nil
	}
	logPath := filepath.Join(logDir, "agent.log")
	if info, err := os.Stat(logPath); err == nil && info.Size() > 2*1024*1024 {
		_ = os.Remove(logPath)
	}
	f, err := os.OpenFile(logPath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0600)
	if err != nil {
		return nil
	}
	log.SetOutput(f)
	log.SetFlags(log.LstdFlags | log.Lshortfile)
	return f
}

func isLocalMissing(path string) bool {
	if path == "" || strings.HasPrefix(path, `\\`) {
		return false
	}
	_, err := os.Stat(path)
	return os.IsNotExist(err)
}

func main() {
	showVersion := flag.Bool("version", false, "Print agent version and exit")
	uiPathFlag := flag.String("ui-path", "", "Path to taklan.exe UI executable")
	flag.Parse()

	if *showVersion {
		fmt.Println(Version)
		return
	}

	logFile := setupLogging()
	if logFile != nil {
		defer logFile.Close()
	}

	// Single-instance guard per Windows user session
	mutex, acquired, err := sysinfo.AcquireMutex(agentMutexName)
	if err != nil {
		log.Printf("[Agent] Failed to acquire mutex: %v", err)
	}
	if !acquired {
		log.Printf("[Agent] Another taklan-agent instance is already running for this user. Exiting.")
		return
	}
	if mutex != nil {
		defer mutex.Close()
	}

	uiPath := strings.TrimSpace(*uiPathFlag)
	if uiPath == "" {
		uiPath = readUIPath()
	}

	// Self-cleanup if the user manually deleted taklan.exe from a local folder
	if isLocalMissing(uiPath) {
		log.Printf("[Agent] UI executable no longer exists at %s; cleaning autostart and exiting.", uiPath)
		_ = systray.RemoveAutoStart(autoStartName)
		_ = os.Remove(sysinfo.GetIPCLockPath())
		return
	}

	exePath, _ := os.Executable()
	selfHash := computeFileSHA256(exePath)

	ipcSrv, err := ipc.NewServer(Version, selfHash, os.Getpid())
	if err != nil {
		log.Fatalf("[Agent] Failed to start IPC server: %v", err)
	}

	database, err := db.InitUserDB()
	if err != nil {
		log.Printf("[Agent] Failed to initialize user database: %v", err)
	}

	var launchMu sync.Mutex
	var lastLaunch time.Time

	triggerUI := func(targetHostname string) {
		if ipcSrv.SubscriberCount() > 0 {
			ipcSrv.BroadcastEvent("show-window", ipc.ShowWindowEvent{TargetHostname: targetHostname})
			return
		}

		currentUI := readUIPath()
		if currentUI == "" {
			currentUI = uiPath
		}
		if currentUI == "" {
			log.Printf("[Agent] Cannot launch UI: taklan.exe path is unknown")
			return
		}
		if _, err := os.Stat(currentUI); err != nil {
			log.Printf("[Agent] UI binary not found at %s: %v", currentUI, err)
			return
		}

		launchMu.Lock()
		if time.Since(lastLaunch) < 3*time.Second {
			launchMu.Unlock()
			return
		}
		lastLaunch = time.Now()
		launchMu.Unlock()

		args := []string{"--from-agent"}
		if targetHostname != "" {
			args = append(args, "--focus-peer", targetHostname)
		}
		cmd := exec.Command(currentUI, args...)
		cmd.Dir = filepath.Dir(currentUI)
		if err := cmd.Start(); err != nil {
			log.Printf("[Agent] Failed to spawn UI (%s): %v", currentUI, err)
			return
		}
		go func() { _ = cmd.Wait() }()
	}

	eng := engine.New(database, func(eventName string, payload interface{}) {
		ipcSrv.BroadcastEvent(eventName, payload)
	}, func(eventType, senderHostname, senderNick string) {
		log.Printf("[Agent] Incoming %s from %s (%s)", eventType, senderNick, senderHostname)
		triggerUI(senderHostname)
	})

	quitCh := make(chan struct{})
	var quitOnce sync.Once
	requestQuit := func() {
		quitOnce.Do(func() {
			close(quitCh)
		})
	}

	registerIPCHandlers(ipcSrv, eng, triggerUI, requestQuit)
	ipcSrv.Start()

	if err := ipc.WriteEndpointFile(sysinfo.GetIPCLockPath(), ipcSrv.Info()); err != nil {
		log.Printf("[Agent] Failed to write IPC endpoint file: %v", err)
	}

	tray := systray.StartWithOptions("TakLan", autoStartName, uiPath, func() {
		triggerUI("")
	}, func() {
		requestQuit()
	})

	eng.Start()
	log.Printf("[Agent] TakLan agent v%s started (PID=%d, IPC=%s)", Version, os.Getpid(), ipcSrv.Info().Addr)

	sigCh := make(chan os.Signal, 1)
	signal.Notify(sigCh, os.Interrupt, syscall.SIGTERM)

	select {
	case <-quitCh:
	case <-sigCh:
	}

	log.Printf("[Agent] Shutting down TakLan agent...")
	_ = os.Remove(sysinfo.GetIPCLockPath())
	tray.Stop()
	ipcSrv.Stop()
	eng.Stop()
}

func registerIPCHandlers(srv *ipc.Server, eng *engine.Engine, triggerUI func(string), requestQuit func()) {
	srv.Handle("get_state", func(_ json.RawMessage) (interface{}, error) {
		return eng.GetState(), nil
	})

	srv.Handle("get_messages", func(params json.RawMessage) (interface{}, error) {
		var q ipc.HistoryQuery
		if err := json.Unmarshal(params, &q); err != nil {
			return nil, err
		}
		return eng.GetMessageHistory(q.TargetHostname, q.TargetID, q.BeforeTimestamp, q.Limit)
	})

	srv.Handle("get_file_offers", func(params json.RawMessage) (interface{}, error) {
		var q ipc.HistoryQuery
		if err := json.Unmarshal(params, &q); err != nil {
			return nil, err
		}
		return eng.GetFileOffersHistory(q.TargetHostname, q.TargetID, q.BeforeTimestamp, q.Limit)
	})

	srv.Handle("set_nickname", func(params json.RawMessage) (interface{}, error) {
		var p struct {
			Nickname string `json:"nickname"`
		}
		if err := json.Unmarshal(params, &p); err != nil {
			return nil, err
		}
		ok, err := eng.SetNickname(p.Nickname)
		return map[string]bool{"ok": ok}, err
	})

	srv.Handle("send_chat", func(params json.RawMessage) (interface{}, error) {
		var p ipc.SendChatParams
		if err := json.Unmarshal(params, &p); err != nil {
			return nil, err
		}
		return nil, eng.SendChatMessage(p.TargetID, p.TargetHostname, p.Content, p.ReplyToID, p.ReplyToNick, p.ReplyToContent)
	})

	srv.Handle("send_ping", func(params json.RawMessage) (interface{}, error) {
		var p struct {
			TargetID string `json:"targetId"`
		}
		if err := json.Unmarshal(params, &p); err != nil {
			return nil, err
		}
		return nil, eng.SendPing(p.TargetID)
	})

	srv.Handle("send_file", func(params json.RawMessage) (interface{}, error) {
		var p ipc.SendFileParams
		if err := json.Unmarshal(params, &p); err != nil {
			return nil, err
		}
		tid, err := eng.SendFileOffer(p.TargetID, p.FilePath)
		return map[string]string{"transferId": tid}, err
	})

	srv.Handle("get_file_offer_info", func(params json.RawMessage) (interface{}, error) {
		var p struct {
			TransferID string `json:"transferId"`
		}
		if err := json.Unmarshal(params, &p); err != nil {
			return nil, err
		}
		return eng.GetFileOfferSummary(p.TransferID)
	})

	srv.Handle("accept_file", func(params json.RawMessage) (interface{}, error) {
		var p ipc.AcceptFileParams
		if err := json.Unmarshal(params, &p); err != nil {
			return nil, err
		}
		return nil, eng.AcceptFileTransfer(p.TransferID, p.SavePath)
	})

	srv.Handle("reject_file", func(params json.RawMessage) (interface{}, error) {
		var p struct {
			TransferID string `json:"transferId"`
		}
		if err := json.Unmarshal(params, &p); err != nil {
			return nil, err
		}
		return nil, eng.RejectFileTransfer(p.TransferID)
	})

	srv.Handle("connect_host", func(params json.RawMessage) (interface{}, error) {
		var p struct {
			HostInput string `json:"hostInput"`
		}
		if err := json.Unmarshal(params, &p); err != nil {
			return nil, err
		}
		return eng.ConnectToHost(p.HostInput)
	})

	srv.Handle("rescan", func(_ json.RawMessage) (interface{}, error) {
		return eng.RescanNetwork()
	})

	srv.Handle("show_ui", func(params json.RawMessage) (interface{}, error) {
		var p ipc.ShowWindowEvent
		if len(params) > 0 {
			_ = json.Unmarshal(params, &p)
		}
		triggerUI(p.TargetHostname)
		return map[string]bool{"ok": true}, nil
	})

	srv.Handle("shutdown", func(_ json.RawMessage) (interface{}, error) {
		go func() {
			time.Sleep(50 * time.Millisecond)
			requestQuit()
		}()
		return map[string]bool{"ok": true}, nil
	})
}
