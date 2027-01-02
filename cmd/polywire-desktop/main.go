package main

import (
	"context"
	_ "embed"
	"flag"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	pwruntime "github.com/meimingqi222/polywire/kernel/runtime"
	"github.com/wailsapp/wails/v3/pkg/application"
	"github.com/wailsapp/wails/v3/pkg/events"
	"github.com/wailsapp/wails/v3/pkg/updater"
)

const consoleWindowName = "polywire-console"

// desktopVersion is overridden at build time via -X main.desktopVersion=...
// It must stay a var (not a const) for the linker -X flag to take effect.
var desktopVersion = "0.2.0-dev"

//go:embed updater_window.html
var updaterWindowHTML string

func main() {
	// The updater relaunches this binary in helper mode to swap the app while
	// it is not running. Handle that before starting the gateway or parsing
	// flags, otherwise the helper fails to bind the port and never signals
	// readiness, leaving "Restart & Apply" stuck.
	updater.HandleHelperMode()

	host := flag.String("host", "", "gateway bind host (default 127.0.0.1 or saved setting)")
	port := flag.Int("port", 4141, "gateway bind port")
	dataDir := flag.String("data-dir", pwruntime.DefaultDataDir(), "data directory")
	startHidden := flag.Bool("tray", false, "start minimized to system tray without opening WebView")
	showVersion := flag.Bool("version", false, "print version and exit")
	flag.Parse()
	if *showVersion {
		fmt.Println(desktopVersion)
		return
	}

	updateAvailableTrigger := make(chan struct{}, 1)
	gw, err := pwruntime.Start(context.Background(), pwruntime.Config{
		Host:                   *host,
		Port:                   *port,
		DataDir:                *dataDir,
		Mode:                   "desktop",
		Version:                desktopVersion,
		UpdateAvailableTrigger: updateAvailableTrigger,
	})
	if err != nil {
		log.Fatalf("start polywire desktop kernel: %v", err)
	}

	var winMu sync.Mutex
	var quitting atomic.Bool
	updateCtx, cancelUpdates := context.WithCancel(context.Background())

	app := application.New(application.Options{
		Name:        "Polywire",
		Description: "Multi-protocol AI API Gateway",
		Icon:        appIcon,
		Mac: application.MacOptions{
			// Keep the lightweight Go kernel & tray running when the WebView window is closed.
			// Closing the window destroys the WebView process, reclaiming ~80-150MB immediately.
			ApplicationShouldTerminateAfterLastWindowClosed: false,
		},
		Assets: application.AssetOptions{
			Handler: gw.HTTPHandler,
		},
		OnShutdown: func() {
			cancelUpdates()
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			_ = gw.Shutdown(ctx)
		},
	})

	// Desktop self-update: silent startup check, then every 24 hours. When a
	// newer release is found, the controller opens a consent prompt first;
	// download/install starts only after the user clicks “安装更新”.
	var updateCtl *desktopUpdateController
	if err := app.Updater.Init(updater.Config{
		CurrentVersion: desktopVersion,
		Providers:      []updater.Provider{&polywireUpdateProvider{}},
		// The window is driven by desktopUpdateController so the user can
		// confirm “安装更新” before any download starts.
		Window: updater.WindowNone,
	}); err != nil {
		log.Printf("init updater: %v", err)
	} else {
		updateCtl = newDesktopUpdateController(app, updateCtx)
		go autoCheckUpdates(updateCtx, updateCtl)
		go watchUpdateAvailableTriggers(updateCtx, updateCtl, updateAvailableTrigger)
	}
	// Handle the updater window's Restart button ourselves so a helper/swap
	// failure is shown in the window instead of being silently swallowed by
	// the framework's fire-and-forget listener.
	app.Event.On("polywire:updater:restart", func(_ *application.CustomEvent) {
		go func() {
			if err := app.Updater.Restart(updateCtx); err != nil {
				log.Printf("update restart failed: %v", err)
				app.Event.Emit("wails:updater:error", updater.ErrorInfo{
					Stage:   updater.StageInstall,
					Message: "重启更新失败：" + err.Error(),
				})
			}
		}()
	})

	activeLocalURL := func() string {
		st := gw.AuthStatus()
		if st.Port > 0 {
			return fmt.Sprintf("http://127.0.0.1:%d", st.Port)
		}
		return gw.URL
	}
	activeAgentKey := func() string {
		st := gw.AuthStatus()
		if k := strings.TrimSpace(st.APIKey); k != "" {
			return k
		}
		if raw, err := os.ReadFile(filepath.Join(*dataDir, "local-api-key")); err == nil {
			if k := strings.TrimSpace(string(raw)); k != "" {
				return k
			}
		}
		if runtime.GOOS == "windows" {
			if base := strings.TrimSpace(os.Getenv("USERPROFILE")); base != "" {
				if raw, err := os.ReadFile(filepath.Join(base, ".polywire-local-api-key")); err == nil {
					if k := strings.TrimSpace(string(raw)); k != "" {
						return k
					}
				}
			}
		}
		return "polywire-local"
	}

	openConsole := func() {
		winMu.Lock()
		defer winMu.Unlock()
		if existing, ok := app.Window.GetByName(consoleWindowName); ok && existing != nil {
			existing.Show()
			existing.Focus()
			return
		}
		win := app.Window.NewWithOptions(application.WebviewWindowOptions{
			Name:             consoleWindowName,
			Title:            "Polywire",
			Width:            1180,
			Height:           780,
			MinWidth:         900,
			MinHeight:        600,
			URL:              activeLocalURL(),
			BackgroundColour: application.NewRGB(255, 255, 255),
			Mac: application.MacWindow{
				TitleBar:                application.MacTitleBarHiddenInsetUnified,
				InvisibleTitleBarHeight: 50,
			},
		})
		// Keep the gateway and tray alive when the user closes the window on
		// Windows/Linux, matching macOS's tray-first behaviour. The app only
		// exits through the tray menu's Quit action.
		if runtime.GOOS != "darwin" {
			win.RegisterHook(events.Common.WindowClosing, func(event *application.WindowEvent) {
				if quitting.Load() {
					return
				}
				event.Cancel()
				win.Hide()
			})
		}
		win.Show()
		win.Focus()
	}

	// Native System Tray
	tray := app.SystemTray.New()
	setTrayIcon(tray)
	tray.SetTooltip(fmt.Sprintf("Polywire %s (%s) — 点击打开窗口，菜单可退出", desktopVersion, activeLocalURL()))

	menu := app.Menu.New()
	menu.Add("打开 Polywire").OnClick(func(_ *application.Context) {
		openConsole()
	})
	menu.Add("检查更新").OnClick(func(_ *application.Context) {
		if updateCtl != nil {
			updateCtl.check(updateCtx, true)
		}
	})
	menu.Add(fmt.Sprintf("复制网关地址 (%s)", activeLocalURL())).OnClick(func(_ *application.Context) {
		app.Clipboard.SetText(activeLocalURL())
	})
	menu.Add("复制 Claude Code 环境变量").OnClick(func(_ *application.Context) {
		snippet := fmt.Sprintf("export ANTHROPIC_BASE_URL=%q\nexport ANTHROPIC_AUTH_TOKEN=%q\n", activeLocalURL(), activeAgentKey())
		app.Clipboard.SetText(snippet)
	})
	menu.Add("在默认浏览器中打开").OnClick(func(_ *application.Context) {
		_ = app.Browser.OpenURL(activeLocalURL())
	})
	menu.AddSeparator()
	menu.Add("退出 Polywire").OnClick(func(_ *application.Context) {
		quitting.Store(true)
		app.Quit()
	})
	tray.SetMenu(menu)
	tray.OnDoubleClick(func() {
		openConsole()
	})

	// Clicking the Dock icon after closing the window should reopen it.
	app.Event.OnApplicationEvent(events.Mac.ApplicationShouldHandleReopen, func(_ *application.ApplicationEvent) {
		openConsole()
	})

	if !*startHidden {
		openConsole()
	}

	if err := app.Run(); err != nil {
		fmt.Fprintf(os.Stderr, "polywire-desktop error: %v\n", err)
		os.Exit(1)
	}
}

func autoCheckUpdates(ctx context.Context, updateCtl *desktopUpdateController) {
	timer := time.NewTimer(5 * time.Second)
	defer timer.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-timer.C:
			updateCtl.check(ctx, false)
			timer.Reset(24 * time.Hour)
		}
	}
}

func watchUpdateAvailableTriggers(ctx context.Context, updateCtl *desktopUpdateController, trigger <-chan struct{}) {
	for {
		select {
		case <-ctx.Done():
			return
		case <-trigger:
			updateCtl.check(ctx, true)
		}
	}
}
