package main

import (
	"embed"
	"encoding/json"
	"flag"
	"fmt"
	"log"
	"os"

	"taklan/pkg/agentmgr"
	"taklan/pkg/ipc"
	"taklan/pkg/sysinfo"

	"github.com/wailsapp/wails/v2"
	"github.com/wailsapp/wails/v2/pkg/options"
	"github.com/wailsapp/wails/v2/pkg/options/assetserver"
)

//go:embed all:frontend/dist
var assets embed.FS

//go:embed wails.json
var wailsJSON []byte

type WailsConfig struct {
	Name    string `json:"name"`
	Version string `json:"version"`
}

const uiMutexName = `Local\TakLanUI`

func main() {
	uninstallAgent := flag.Bool("uninstall-agent", false, "Stop and uninstall the per-user background agent")
	purgeData := flag.Bool("purge-data", false, "Delete per-user chat history and local data during --uninstall-agent")
	installAgentOnly := flag.Bool("install-agent-only", false, "Install/verify per-user background agent and exit")
	focusPeer := flag.String("focus-peer", "", "Focus a specific peer hostname on launch")
	_ = flag.Bool("from-agent", false, "Launched by taklan-agent")
	flag.Parse()

	var config WailsConfig
	_ = json.Unmarshal(wailsJSON, &config)

	appVersion := config.Version
	if appVersion == "" {
		appVersion = "1.3.0"
	}

	if *uninstallAgent {
		if err := agentmgr.UninstallAgent(*purgeData); err != nil {
			log.Printf("[Main] Agent uninstall failed: %v", err)
			os.Exit(1)
		}
		return
	}

	exePath, _ := os.Executable()

	if *installAgentOnly {
		if _, err := agentmgr.EnsureInstalledAndRunning(appVersion, exePath); err != nil {
			log.Printf("[Main] Agent install failed: %v", err)
			os.Exit(1)
		}
		return
	}

	// Single-instance guard for the UI window per Windows user session
	uiMutex, acquired, err := sysinfo.AcquireMutex(uiMutexName)
	if err != nil {
		log.Printf("[Main] UI mutex warning: %v", err)
	}
	if !acquired {
		// Another taklan.exe UI window is already open: ensure agent is current & ask it to show UI
		if info, ensureErr := agentmgr.EnsureInstalledAndRunning(appVersion, exePath); ensureErr == nil {
			if cli, _, dialErr := ipc.Dial(info, false, nil); dialErr == nil {
				_ = cli.Call("show_ui", ipc.ShowWindowEvent{TargetHostname: *focusPeer}, nil)
				cli.Close()
			}
		}
		return
	}
	if uiMutex != nil {
		defer uiMutex.Close()
	}

	windowTitle := fmt.Sprintf("TakLan v%s", appVersion)
	app := NewApp(appVersion, *focusPeer)

	err = wails.Run(&options.App{
		Title:     windowTitle,
		Width:     1120,
		Height:    760,
		MinWidth:  900,
		MinHeight: 600,
		AssetServer: &assetserver.Options{
			Assets: assets,
		},
		BackgroundColour: &options.RGBA{R: 15, G: 23, B: 42, A: 1},
		OnStartup:        app.startup,
		OnShutdown:       app.shutdown,
		Bind: []interface{}{
			app,
		},
	})

	if err != nil {
		println("Error:", err.Error())
	}
}
