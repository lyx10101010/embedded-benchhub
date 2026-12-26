package stream

import (
	"context"
	"errors"
	"io"
	"regexp"
	"strings"
	"testing"
	"time"
)

// serialPort is a termPort without a terminal of its own.
type serialPort struct{ io.ReadWriteCloser }

// TestAwaitLogin checks for how long a command waits for the first prompt
// of a new session, and when it does not wait at all.
func TestAwaitLogin(t *testing.T) {
	defer func(d time.Duration) { loginWait = d }(loginWait)
	loginWait = 400 * time.Millisecond
	prompt := regexp.MustCompile(`# $`)
	// open starts a console on a port whose ring already ends with the
	// prompt of an earlier session.
	open := func(t *testing.T, terminal bool) (*Console, *io.PipeWriter) {
		r, device := io.Pipe()
		var port Port = &termPort{PipeReader: r}
		if !terminal {
			port = serialPort{port}
		}
		ring := NewRing(0)
		ring.Write([]byte("root@board:~# "))
		c := NewConsole(ConsoleOptions{Name: "shell", Ring: ring, RetryInterval: time.Hour, Open: func() (Port, error) { return port, nil }})
		ctx, cancel := context.WithCancel(t.Context())
		t.Cleanup(cancel)
		go c.Run(ctx)
		for !c.Status().Connected {
			time.Sleep(time.Millisecond)
		}
		return c, device
	}
	// await tells how long AwaitLogin took, at most limit.
	await := func(t *testing.T, c *Console, limit time.Duration) (string, time.Duration, error) {
		ctx, cancel := context.WithTimeout(t.Context(), limit)
		defer cancel()
		began := time.Now()
		text, err := c.AwaitLogin(ctx, prompt, "root@board:~# ")
		return text, time.Since(began), err
	}

	t.Run("the prompt comes late", func(t *testing.T) {
		c, device := open(t, true)
		go func() {
			time.Sleep(60 * time.Millisecond)
			_, _ = device.Write([]byte("\r\nWelcome\r\n"))
			time.Sleep(60 * time.Millisecond)
			_, _ = device.Write([]byte("root@board:~# "))
		}()
		if _, took, err := await(t, c, 5*time.Second); err != nil || took < 100*time.Millisecond || took > 350*time.Millisecond {
			t.Errorf("waited %s: %v", took, err)
		}
	})
	t.Run("the time is up first", func(t *testing.T) {
		c, device := open(t, true)
		_, _ = device.Write([]byte("Welcome\r\n"))
		text, _, err := await(t, c, 100*time.Millisecond)
		if !errors.Is(err, ErrTimeout) || !strings.Contains(err.Error(), "nothing was sent") || !strings.Contains(text, "Welcome") {
			t.Errorf("%q, %v", text, err)
		}
	})
	t.Run("control is lost meanwhile", func(t *testing.T) {
		c, _ := open(t, true)
		lost := errors.New("control was taken")
		ctx, cancel := context.WithCancelCause(t.Context())
		time.AfterFunc(50*time.Millisecond, func() { cancel(lost) })
		if _, err := c.AwaitLogin(ctx, prompt, ""); !errors.Is(err, lost) {
			t.Errorf("got %v", err)
		}
	})
	t.Run("the pattern never matches", func(t *testing.T) {
		c, device := open(t, true)
		_, _ = device.Write([]byte("board> "))
		if _, took, err := await(t, c, 5*time.Second); err != nil || took < 200*time.Millisecond || took > 2*time.Second {
			t.Errorf("waited %s: %v", took, err)
		}
		if _, took, err := await(t, c, 5*time.Second); err != nil || took > 100*time.Millisecond {
			t.Errorf("waited again, %s: %v", took, err)
		}
	})
	t.Run("somebody typed already", func(t *testing.T) {
		c, _ := open(t, true)
		if err := c.Write([]byte("top\r")); err != nil {
			t.Fatal(err)
		}
		if _, took, err := await(t, c, 5*time.Second); err != nil || took > 100*time.Millisecond {
			t.Errorf("waited %s: %v", took, err)
		}
	})
	t.Run("a serial port has no login of its own", func(t *testing.T) {
		c, _ := open(t, false)
		if _, took, err := await(t, c, 5*time.Second); err != nil || took > 100*time.Millisecond {
			t.Errorf("waited %s: %v", took, err)
		}
	})
}
