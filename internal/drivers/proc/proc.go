// Package proc has what the probe drivers share for running a vendor's
// GDB server as a child process: free ports, its recent output, and
// stopping it.
package proc

import (
	"net"
	"os/exec"
	"strings"
	"sync"
)

// FreePorts returns n TCP ports on loopback that are free right now.
func FreePorts(n int) ([]int, error) {
	var out []int
	var lns []net.Listener
	defer func() {
		for _, l := range lns {
			_ = l.Close()
		}
	}()
	for i := 0; i < n; i++ {
		l, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			return nil, err
		}
		lns = append(lns, l)
		out = append(out, l.Addr().(*net.TCPAddr).Port)
	}
	return out, nil
}

// Tail keeps the end of a program's output.
type Tail struct {
	mu sync.Mutex
	// Max is how many bytes are kept.
	Max int
	buf []byte
	// total counts every byte ever written, for Mark and Since.
	total int64
}

// Write appends p.
func (t *Tail) Write(p []byte) (int, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.buf = append(t.buf, p...)
	t.total += int64(len(p))
	if len(t.buf) > t.Max {
		t.buf = t.buf[len(t.buf)-t.Max:]
	}
	return len(p), nil
}

// String returns what is kept.
func (t *Tail) String() string {
	t.mu.Lock()
	defer t.mu.Unlock()
	return string(t.buf)
}

// Mark returns the position of the next byte written, for Since.
func (t *Tail) Mark() int64 {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.total
}

// Since returns what was written after mark, as far as it is still kept.
func (t *Tail) Since(mark int64) string {
	t.mu.Lock()
	defer t.mu.Unlock()
	n := min(t.total-mark, int64(len(t.buf)))
	if n <= 0 {
		return ""
	}
	return string(t.buf[int64(len(t.buf))-n:])
}

// LastLines returns the last n lines on one line.
func (t *Tail) LastLines(n int) string {
	t.mu.Lock()
	defer t.mu.Unlock()
	return LastLines(string(t.buf), n)
}

// LastLines returns the last n lines of s on one line, for error messages.
func LastLines(s string, n int) string {
	lines := strings.Split(strings.TrimSpace(strings.ReplaceAll(s, "\r", "")), "\n")
	if len(lines) > n {
		lines = lines[len(lines)-n:]
	}
	return strings.Join(lines, " / ")
}

// Start starts a vendor tool so that it ends with benchhub. On Windows a
// child process outlives its parent: a GDB Server left behind by a benchhub
// that was closed or killed held on to the probe, and the next benchhub
// could not reach the target until the probe lost power. There, the child
// joins a job object that Windows closes, killing the child, when benchhub
// ends in any way. Elsewhere the tools stop when their pipes close.
func Start(cmd *exec.Cmd) error {
	if err := cmd.Start(); err != nil {
		return err
	}
	endWithUs(cmd)
	return nil
}

// Run is Start followed by Wait.
func Run(cmd *exec.Cmd) error {
	if err := Start(cmd); err != nil {
		return err
	}
	return cmd.Wait()
}
