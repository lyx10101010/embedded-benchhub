package main

import (
	"io"
	"os"
	"path/filepath"
	"runtime"
	"syscall"
)

// maxRunLog is the size at which benchhub.log is moved to benchhub.log.1
// on the next start.
const maxRunLog = 10 << 20

// openRunLog opens benchhub.log in dir for appending. The server's messages
// and the stack trace of a crash are written there as well as to the
// console, so they survive the console window closing.
func openRunLog(dir string) (*os.File, error) {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, err
	}
	path := filepath.Join(dir, "benchhub.log")
	if st, err := os.Stat(path); err == nil && st.Size() > maxRunLog {
		_ = os.Rename(path, path+".1")
	}
	return os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
}

// bestEffort is a writer whose failures do not matter: the console, which
// is gone once a double-clicked benchhub sits behind its tray icon. Without
// it, io.MultiWriter would stop before the log file.
type bestEffort struct{ w io.Writer }

// Write always reports success.
func (b bestEffort) Write(p []byte) (int, error) {
	_, _ = b.w.Write(p)
	return len(p), nil
}

// stopReason describes the signal that stops benchhub.
func stopReason(s os.Signal) string {
	switch {
	case s == os.Interrupt:
		return "Ctrl+C"
	case s == syscall.SIGTERM && runtime.GOOS == "windows":
		return "the console window was closed, or Windows is signing out or shutting down"
	}
	return s.String()
}
