//go:build !windows

package main

// startTray does nothing here: the notification-area icon is for Windows,
// where benchhub is started by double-clicking.
func startTray(trayOptions) (stop func()) { return func() {} }
