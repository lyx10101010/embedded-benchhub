package app

import (
	"context"
	"fmt"
	"net"

	"github.com/lyx10101010/embedded-benchhub/internal/auth"
	"github.com/lyx10101010/embedded-benchhub/internal/target"
)

// The first port tried for a device's GDB port, and how many are tried.
const (
	firstGDBPort = 3331
	gdbPortTries = 64
)

// listenGDB opens the port on this machine where a person's GDB attaches
// to a device's probe: want, or with 0 the first free port from
// firstGDBPort up. It listens on loopback only. The GDB protocol has no
// login and this port controls the chip, so other machines come through
// the SSH server, which knows who they are.
func listenGDB(want int) (net.Listener, error) {
	if want > 0 {
		return net.Listen("tcp", fmt.Sprintf("127.0.0.1:%d", want))
	}
	var err error
	for port := firstGDBPort; port < firstGDBPort+gdbPortTries; port++ {
		var ln net.Listener
		if ln, err = net.Listen("tcp", fmt.Sprintf("127.0.0.1:%d", port)); err == nil {
			return ln, nil
		}
	}
	return nil, err
}

// serveGDB hands every connection on ln to a core of the device's probe
// ("" for the main core) until ctx ends: as the board's holder when a
// person of this hub holds the whole board, otherwise as local
// (target.ServeLocalDebugger).
func (a *App) serveGDB(ctx context.Context, t *target.Target, core string, ln net.Listener) {
	t.SetDebugPort(core, ln.Addr().(*net.TCPAddr).Port)
	stop := context.AfterFunc(ctx, func() { _ = ln.Close() })
	defer stop()
	defer t.SetDebugPort(core, 0)
	local := auth.LocalAdmin().Actor
	for {
		conn, err := ln.Accept()
		if err != nil {
			return
		}
		go func() {
			if err := t.ServeLocalDebugger(ctx, local, core, conn); err != nil {
				a.logger.Info("a debugger was turned away", "device", t.Name, "reason", err)
			}
		}()
	}
}
