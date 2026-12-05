package main

import (
	_ "embed"
	"runtime"
	"time"
	"unsafe"

	"fyne.io/systray"
	"golang.org/x/sys/windows"
)

// trayIcon is internal/webui/static/favicon.svg rendered as an icon file.
//
//go:embed tray.ico
var trayIcon []byte

var (
	kernel32                  = windows.NewLazySystemDLL("kernel32.dll")
	procGetConsoleProcessList = kernel32.NewProc("GetConsoleProcessList")
	procFreeConsole           = kernel32.NewProc("FreeConsole")
)

// ownsConsole tells whether this process is alone on its console window:
// the program was double-clicked, not started from a command prompt.
func ownsConsole() bool {
	var pids [2]uint32
	n, _, _ := procGetConsoleProcessList.Call(uintptr(unsafe.Pointer(&pids[0])), 2)
	return n == 1
}

// startTray puts an icon in the notification area: benchhub runs for days
// on a bench PC, and closing its console window stops it. A double-clicked
// benchhub therefore gives its console window up once the icon is there;
// its messages are in the log file, which the menu opens. One started from
// a command prompt leaves that prompt alone. The returned function removes
// the icon.
func startTray(o trayOptions) (stop func()) {
	own := ownsConsole()
	done := make(chan struct{})
	ready := func() {
		systray.SetIcon(trayIcon)
		systray.SetTitle("benchhub")
		systray.SetTooltip("benchhub")
		systray.SetOnTapped(func() { openBrowser(o.URL()) })
		open := systray.AddMenuItem("Open benchhub", "Open the web page in the browser")
		// Shown only while nobody can sign in as an administrator.
		setup := systray.AddMenuItem("Show setup code", "Open the web page with the setup code filled in, to create the first administrator")
		showSetup := func() {
			if setupURL(o) != "" {
				setup.Show()
			} else {
				setup.Hide()
			}
		}
		showSetup()
		recheck := time.NewTicker(2 * time.Second)
		var logClicked chan struct{}
		if o.LogFile != "" {
			logClicked = systray.AddMenuItem("Open log file", "benchhub's messages").ClickedCh
		}
		systray.AddSeparator()
		quit := systray.AddMenuItem("Quit benchhub", "Close every port and stop")
		if own {
			_, _, _ = procFreeConsole.Call()
		}
		go func() {
			for {
				select {
				case <-open.ClickedCh:
					openBrowser(o.URL())
				case <-setup.ClickedCh:
					if u := setupURL(o); u != "" {
						openBrowser(u)
					}
				case <-recheck.C:
					showSetup()
				case <-logClicked:
					openBrowser(o.LogFile)
				case <-quit.ClickedCh:
					o.Quit()
				case <-done:
					recheck.Stop()
					return
				}
			}
		}()
	}
	go func() {
		// The icon's window and its message loop must stay on one thread.
		runtime.LockOSThread()
		defer close(done)
		systray.Run(ready, nil)
	}()
	return func() {
		systray.Quit()
		select {
		case <-done:
		case <-time.After(2 * time.Second):
		}
	}
}
