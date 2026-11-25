// Package app assembles a running benchhub from a configuration: consoles,
// targets, session logs, authentication and the HTTP handler.
package app

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"regexp"

	"github.com/lyx10101010/embedded-benchhub/internal/api"
	"github.com/lyx10101010/embedded-benchhub/internal/audit"
	"github.com/lyx10101010/embedded-benchhub/internal/auth"
	"github.com/lyx10101010/embedded-benchhub/internal/config"
	"github.com/lyx10101010/embedded-benchhub/internal/drivers/serial"
	"github.com/lyx10101010/embedded-benchhub/internal/mcpserver"
	"github.com/lyx10101010/embedded-benchhub/internal/stream"
	"github.com/lyx10101010/embedded-benchhub/internal/target"
	"github.com/lyx10101010/embedded-benchhub/internal/webui"
)

// App is a configured benchhub instance.
type App struct {
	Registry *target.Registry
	Logs     map[string]*audit.Log
	Auth     *auth.Auth

	consoles []*stream.Console
	handler  http.Handler
}

// New builds an App. Consoles do not touch the hardware until Start.
func New(cfg *config.Config, version string, logger *slog.Logger) (*App, error) {
	if logger == nil {
		logger = slog.Default()
	}
	a := &App{Logs: make(map[string]*audit.Log)}
	var targets []*target.Target
	for _, tc := range cfg.Targets {
		lg, err := audit.Open(cfg.LogDir, tc.Name)
		if err != nil {
			a.Close()
			return nil, fmt.Errorf("session log for %s: %w", tc.Name, err)
		}
		a.Logs[tc.Name] = lg
		events := target.NewEventLog(0)
		var specs []target.ConsoleSpec
		for _, cc := range tc.Consoles {
			spec, err := a.newConsole(tc.Name, cc, lg, events, logger)
			if err != nil {
				a.Close()
				return nil, err
			}
			specs = append(specs, spec)
		}
		t := target.New(tc.Name, tc.Description, specs, events)
		lg.Attach(t)
		targets = append(targets, t)
	}
	a.Registry = target.NewRegistry(targets...)

	tokens := make([]auth.Token, 0, len(cfg.Tokens))
	for _, t := range cfg.Tokens {
		tokens = append(tokens, auth.Token{Name: t.Name, Role: target.Role(t.Role), Secret: t.Secret})
	}
	a.Auth = auth.New(tokens)

	srv := &api.Server{
		Registry:  a.Registry,
		Auth:      a.Auth,
		Logs:      a.Logs,
		ListPorts: func() (any, error) { return serial.List() },
		MCP: mcpserver.Handler(mcpserver.Options{
			Registry: a.Registry, Auth: a.Auth, Logs: a.Logs, Version: version,
		}),
		Web:     webui.Handler(),
		Version: version,
	}
	a.handler = srv.Handler()
	return a, nil
}

func (a *App) newConsole(targetName string, cc config.Console, lg *audit.Log, events *target.EventLog, logger *slog.Logger) (target.ConsoleSpec, error) {
	fail := func(err error) (target.ConsoleSpec, error) {
		return target.ConsoleSpec{}, fmt.Errorf("target %s console %s: %w", targetName, cc.Name, err)
	}
	open, err := serial.Opener(serial.Config{
		Port: cc.Port, Baud: cc.Baud, DataBits: cc.DataBits, Parity: cc.Parity, StopBits: cc.StopBits,
	})
	if err != nil {
		return fail(err)
	}
	newline, err := stream.DecodeEscapes(cc.Newline)
	if err != nil {
		return fail(fmt.Errorf("newline: %w", err))
	}
	var prompt *regexp.Regexp
	if cc.Prompt != "" {
		if prompt, err = regexp.Compile(cc.Prompt); err != nil {
			return fail(fmt.Errorf("prompt: %w", err))
		}
	}
	name := cc.Name
	var (
		wasConnected bool
		lastErr      string
	)
	c := stream.NewConsole(stream.ConsoleOptions{
		Name:       cc.Name,
		Open:       open,
		BufferSize: cc.BufferSize,
		OnRX:       lg.RX(cc.Name),
		// OnState runs on the console's own goroutine, so the captured
		// variables need no locking.
		OnState: func(st stream.ConsoleStatus) {
			switch {
			case st.Connected && !wasConnected:
				events.Add(target.Event{Kind: "port", Console: name, Detail: "port opened"})
				logger.Info("port opened", "target", targetName, "console", name)
			case !st.Connected && wasConnected:
				events.Add(target.Event{Kind: "port", Console: name, Detail: "port closed: " + st.LastError})
				logger.Warn("port closed", "target", targetName, "console", name, "error", st.LastError)
			case !st.Connected && st.LastError != "" && st.LastError != lastErr:
				logger.Warn("port unavailable, retrying", "target", targetName, "console", name, "error", st.LastError)
			}
			wasConnected, lastErr = st.Connected, st.LastError
		},
	})
	a.consoles = append(a.consoles, c)
	return target.ConsoleSpec{Console: c, Newline: string(newline), Prompt: prompt}, nil
}

// Start opens every console; they stop when ctx is cancelled.
func (a *App) Start(ctx context.Context) {
	for _, c := range a.consoles {
		go c.Run(ctx)
	}
}

// Handler returns the HTTP handler serving the web UI, REST, WebSocket and
// MCP endpoints.
func (a *App) Handler() http.Handler { return a.handler }

// Close flushes and closes the session logs.
func (a *App) Close() {
	for _, l := range a.Logs {
		_ = l.Close()
	}
}
