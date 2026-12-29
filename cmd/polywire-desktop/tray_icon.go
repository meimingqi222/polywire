package main

import (
	_ "embed"
	"runtime"

	"github.com/wailsapp/wails/v3/pkg/application"
)

//go:embed icons/polywire.png
var appIcon []byte

//go:embed icons/tray.png
var trayTemplate []byte

func setTrayIcon(tray *application.SystemTray) {
	if runtime.GOOS == "darwin" {
		tray.SetTemplateIcon(trayTemplate)
	} else {
		tray.SetIcon(appIcon)
	}
}
