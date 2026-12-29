package main

import (
	"context"
	"flag"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"

	pwruntime "github.com/meimingqi222/polywire/kernel/runtime"
	"github.com/wailsapp/wails/v3/pkg/application"
	"github.com/wailsapp/wails/v3/pkg/events"
)

const (
	desktopVersion    = "0.2.0-dev"
	consoleWindowName = "polywire-console"
)

func main() {
	host := flag.String("host", "", "gateway bind host (default 127.0.0.1 or saved setting)")
	port := flag.Int("port", 4141, "gateway bind port")
	dataDir := flag.String("data-dir", pwruntime.DefaultDataDir(), "data directory")
	startHidden := flag.Bool("tray", false, "start minimized to system tray without opening WebView")
	flag.Parse()

	gw, err := pwruntime.Start(context.Background(), pwruntime.Config{
		Host:    *host,
		Port:    *port,
		DataDir: *dataDir,
		Mode:    "desktop",
		Version: desktopVersion,
	})
	if err != nil {
		log.Fatalf("start polywire desktop kernel: %v", err)
	}

	var winMu sync.Mutex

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
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			_ = gw.Shutdown(ctx)
		},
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
