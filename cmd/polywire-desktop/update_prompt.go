package main

import (
	"context"
	"log"
	"sync"

	"github.com/wailsapp/wails/v3/pkg/application"
	"github.com/wailsapp/wails/v3/pkg/events"
	"github.com/wailsapp/wails/v3/pkg/updater"
)

const (
	updateWindowName = "polywire-updater"
	updateCompactW   = 348
	updateCompactH   = 161
	updateFullW      = 520
	updateFullH      = 540
	updateErrorW     = 520
	updateErrorH     = 220
)

// desktopUpdateController owns the user-consent part of the desktop update
// flow. app.Updater.CheckAndInstall intentionally starts downloading as soon
// as a release is found, but Polywire's window exposes an explicit “安装更新”
// decision. This controller therefore uses Check + DownloadAndInstall: Check
// only opens the prompt, and the download starts after the user clicks install.
type desktopUpdateController struct {
	app *application.App

	mu            sync.Mutex
	win           *application.WebviewWindow
	state         updater.State
	release       *updater.Release
	errInfo       updater.ErrorInfo
	checking      bool
	installing    bool
	promptPending bool
}

func newDesktopUpdateController(app *application.App, ctx context.Context) *desktopUpdateController {
	c := &desktopUpdateController{app: app, state: updater.StateIdle}
	c.forwardUpdaterEvents()
	c.bindWindowEvents(ctx)
	return c
}

func updateStateRank(state updater.State) int {
	switch state {
	case updater.StateChecking:
		return 1
	case updater.StateAvailable:
		return 2
	case updater.StateDownloading:
		return 3
	case updater.StateVerifying:
		return 4
	case updater.StateInstalling:
		return 5
	case updater.StateReady, updater.StateUpToDate:
		return 6
	case updater.StateError:
		return 99
	default:
		return 0
	}
}

func updateFlowInProgress(state updater.State) bool {
	switch state {
	case updater.StateChecking, updater.StateDownloading, updater.StateVerifying, updater.StateInstalling, updater.StateReady:
		return true
	default:
		return false
	}
}

func updateWindowWantsFullSize(state updater.State) bool {
	switch state {
	case updater.StateAvailable, updater.StateDownloading, updater.StateVerifying, updater.StateInstalling, updater.StateReady:
		return true
	default:
		return false
	}
}

func resizeUpdateWindow(win *application.WebviewWindow, state updater.State) {
	if win == nil {
		return
	}
	if state == updater.StateError {
		win.SetSize(updateErrorW, updateErrorH)
	} else if updateWindowWantsFullSize(state) {
		win.SetSize(updateFullW, updateFullH)
	} else {
		win.SetSize(updateCompactW, updateCompactH)
	}
}

func (c *desktopUpdateController) forwardUpdaterEvents() {
	names := []string{
		updater.EventCheckStarted,
		updater.EventUpdateAvailable,
		updater.EventNoUpdate,
		updater.EventDownloadStarted,
		updater.EventDownloadProgress,
		updater.EventVerifying,
		updater.EventInstalling,
		updater.EventUpdateReady,
		updater.EventError,
	}
	for _, name := range names {
		eventName := name
		c.app.Event.On(eventName, func(e *application.CustomEvent) {
			var payload any
			if e != nil {
				payload = e.Data
			}
			c.onUpdaterEvent(eventName, payload)
		})
	}
}

func (c *desktopUpdateController) onUpdaterEvent(name string, payload any) {
	c.mu.Lock()
	var next updater.State
	switch name {
	case updater.EventCheckStarted:
		next = updater.StateChecking
	case updater.EventUpdateAvailable:
		next = updater.StateAvailable
		c.promptPending = true
		if rel, ok := payload.(*updater.Release); ok {
			c.release = rel
		}
	case updater.EventNoUpdate:
		next = updater.StateUpToDate
		c.promptPending = false
	case updater.EventDownloadStarted:
		next = updater.StateDownloading
	case updater.EventVerifying:
		next = updater.StateVerifying
	case updater.EventInstalling:
		next = updater.StateInstalling
	case updater.EventUpdateReady:
		next = updater.StateReady
		c.promptPending = false
	case updater.EventError:
		next = updater.StateError
		c.promptPending = false
		if info, ok := payload.(updater.ErrorInfo); ok {
			c.errInfo = info
		} else if info, ok := payload.(*updater.ErrorInfo); ok && info != nil {
			c.errInfo = *info
		}
	}
	if next != "" && updateStateRank(next) >= updateStateRank(c.state) {
		c.state = next
	}
	state := c.state
	win := c.win
	c.mu.Unlock()

	if win != nil {
		resizeUpdateWindow(win, state)
	}
}

func (c *desktopUpdateController) bindWindowEvents(ctx context.Context) {
	c.app.Event.On("wails:updater:window:ready", func(_ *application.CustomEvent) {
		c.replayState()
	})
	c.app.Event.On(updater.EventUserInstall, func(_ *application.CustomEvent) {
		c.mu.Lock()
		pending := c.promptPending
		c.mu.Unlock()
		if !pending {
			return
		}
		c.mu.Lock()
		c.installing = true
		c.mu.Unlock()
		go func() {
			err := c.app.Updater.DownloadAndInstall(ctx)
			c.mu.Lock()
			c.installing = false
			c.mu.Unlock()
			if err != nil {
				log.Printf("update install failed: %v", err)
				c.mu.Lock()
				alreadyError := c.state == updater.StateError
				c.mu.Unlock()
				if !alreadyError {
					c.app.Event.Emit(updater.EventError, updater.ErrorInfo{Stage: updater.StageDownload, Message: err.Error()})
				}
			}
		}()
	})
	c.app.Event.On("polywire:updater:retry", func(_ *application.CustomEvent) {
		c.check(ctx, true)
	})
	c.app.Event.On(updater.EventUserCancel, func(_ *application.CustomEvent) {
		c.closePrompt()
	})
	c.app.Event.On(updater.EventUserRemind, func(_ *application.CustomEvent) {
		c.closePrompt()
	})
	c.app.Event.On(updater.EventUserSkip, func(_ *application.CustomEvent) {
		c.mu.Lock()
		rel := c.release
		c.mu.Unlock()
		if rel != nil {
			c.app.Updater.SkipVersion(rel.Version)
		}
		c.closePrompt()
	})
}

func (c *desktopUpdateController) ensureWindow() *application.WebviewWindow {
	c.mu.Lock()
	if win := c.win; win != nil {
		c.mu.Unlock()
		return win
	}
	c.mu.Unlock()

	if existing, ok := c.app.Window.GetByName(updateWindowName); ok && existing != nil {
		if webview, ok := existing.(*application.WebviewWindow); ok {
			c.mu.Lock()
			c.win = webview
			c.mu.Unlock()
			return webview
		}
	}
	win := c.app.Window.NewWithOptions(application.WebviewWindowOptions{
		Name:                 updateWindowName,
		Title:                "Polywire 更新",
		Width:                updateCompactW,
		Height:               updateCompactH,
		HTML:                 updaterWindowHTML,
		AllowSimpleEventEmit: true,
	})
	win.RegisterHook(events.Common.WindowClosing, func(_ *application.WindowEvent) {
		c.mu.Lock()
		if c.win == win {
			c.win = nil
		}
		if !c.installing && !updateFlowInProgress(c.state) {
			c.promptPending = false
		}
		c.mu.Unlock()
	})

	c.mu.Lock()
	c.win = win
	c.mu.Unlock()
	return win
}

func (c *desktopUpdateController) replayState() {
	c.mu.Lock()
	win := c.win
	state := c.state
	rel := c.release
	errInfo := c.errInfo
	c.mu.Unlock()
	if win == nil {
		return
	}
	resizeUpdateWindow(win, state)
	c.app.Event.Emit(updater.EventMeta, updater.Meta{CurrentVersion: desktopVersion})
	switch state {
	case updater.StateChecking:
		c.app.Event.Emit(updater.EventCheckStarted)
	case updater.StateAvailable:
		c.app.Event.Emit(updater.EventUpdateAvailable, rel)
	case updater.StateDownloading:
		c.app.Event.Emit(updater.EventDownloadStarted, rel)
	case updater.StateVerifying:
		c.app.Event.Emit(updater.EventVerifying, rel)
	case updater.StateInstalling:
		c.app.Event.Emit(updater.EventInstalling, rel)
	case updater.StateReady:
		c.app.Event.Emit(updater.EventUpdateReady, rel)
	case updater.StateUpToDate:
		c.app.Event.Emit(updater.EventNoUpdate)
	case updater.StateError:
		c.app.Event.Emit(updater.EventError, errInfo)
	default:
		c.app.Event.Emit(updater.EventCheckStarted)
	}
}

func (c *desktopUpdateController) showWindow(state updater.State) {
	win := c.ensureWindow()
	resizeUpdateWindow(win, state)
	win.Show()
	win.Focus()
}

func (c *desktopUpdateController) closePrompt() {
	c.mu.Lock()
	win := c.win
	if !c.installing && !updateFlowInProgress(c.state) {
		c.promptPending = false
	}
	c.mu.Unlock()
	if win != nil {
		win.Close()
	}
}

// check runs one update check. Interactive checks show the compact checking
// window immediately; automatic checks stay silent unless a newer release or
// user action requires the prompt.
func (c *desktopUpdateController) check(ctx context.Context, interactive bool) {
	c.mu.Lock()
	if c.checking || c.installing || c.promptPending || updateFlowInProgress(c.state) {
		state := c.state
		c.mu.Unlock()
		c.showWindow(state)
		c.replayState()
		return
	}
	c.checking = true
	c.release = nil
	c.errInfo = updater.ErrorInfo{}
	c.state = updater.StateChecking
	c.mu.Unlock()

	if interactive {
		c.showWindow(updater.StateChecking)
	}

	go func() {
		rel, err := c.app.Updater.Check(ctx)
		c.mu.Lock()
		c.checking = false
		// Lifecycle events are delivered through asynchronous listener
		// mailboxes. Reconcile the terminal check result synchronously so a
		// window opened after a silent/background check replays the real
		// outcome instead of the initial checking state.
		if err != nil {
			c.state = updater.StateError
			c.errInfo = updater.ErrorInfo{Stage: updater.StageCheck, Message: err.Error()}
			c.promptPending = false
		} else if rel != nil {
			c.state = updater.StateAvailable
			c.release = rel
			c.promptPending = true
		} else {
			c.state = updater.StateUpToDate
			c.promptPending = false
		}
		state := c.state
		c.mu.Unlock()

		if err != nil {
			log.Printf("update check failed: %v", err)
		}
		if interactive || rel != nil {
			c.showWindow(state)
			c.replayState()
		}
	}()
}
