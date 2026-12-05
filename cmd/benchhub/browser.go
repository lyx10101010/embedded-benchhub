package main

import (
	"bufio"
	"context"
	"fmt"
	"os"
	"os/exec"
	"runtime"
	"time"
)

// pageWait is how long a start waits for a page left open by an earlier run
// before it opens one. Such a page asks again every second.
const pageWait = 3 * time.Second

// openUnlessShown calls open, and says so, unless a page that is already open in a
// browser on this machine shows up within wait. After a restart or an
// update the old tab carries on, and a second one would only be in the way.
func openUnlessShown(ctx context.Context, seen <-chan struct{}, wait time.Duration, open func()) (opened bool) {
	if wait > 0 {
		t := time.NewTimer(wait)
		defer t.Stop()
		select {
		case <-seen:
			return false
		case <-ctx.Done():
			return false
		case <-t.C:
		}
	}
	open()
	return true
}

// launchURL is the page base opens on the bench machine. While setup is
// needed it carries the setup code after "#": a fragment never reaches
// the server or its logs, and the page fills the code in by itself.
func launchURL(base, code string) string {
	if code == "" {
		return base
	}
	return base + "#setup=" + code
}

// openBrowser opens url in the default browser. Failures are ignored: the
// URL is printed on the console anyway.
func openBrowser(url string) {
	var cmd *exec.Cmd
	switch runtime.GOOS {
	case "windows":
		cmd = exec.Command("rundll32", "url.dll,FileProtocolHandler", url)
	case "darwin":
		cmd = exec.Command("open", url)
	default:
		if os.Getenv("DISPLAY") == "" && os.Getenv("WAYLAND_DISPLAY") == "" {
			return
		}
		cmd = exec.Command("xdg-open", url)
	}
	if err := cmd.Start(); err == nil {
		go func() { _ = cmd.Wait() }()
	}
}

// waitIfDoubleClicked keeps the console window open on Windows after a fatal
// error, so a user who double-clicked the program can read the message.
func waitIfDoubleClicked() {
	if runtime.GOOS != "windows" {
		return
	}
	fmt.Fprintln(os.Stderr, "Press Enter to close this window.")
	_, _ = bufio.NewReader(os.Stdin).ReadString('\n')
}
