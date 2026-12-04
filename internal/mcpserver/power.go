package mcpserver

import (
	"context"
	"fmt"
	"regexp"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/lyx10101010/embedded-benchhub/internal/stream"
	"github.com/lyx10101010/embedded-benchhub/internal/target"
)

// powerInstructions extend Instructions for boards with a power switch.
const powerInstructions = `

Boards with a power switch (list_targets shows "power"):
- power_cycle turns the board off and on again; it needs control, like a
  console write. Use it for a board that hangs.
- To reach the bootloader, give power_cycle "expect" and "send": the
  "stop autoboot" window is shorter than the time until your next call, so
  the reply must be sent inside the server, for example
  expect "Hit any key to stop autoboot", send "4".
- power_on and power_cycle say where the console output after them starts
  (since=N); pass it to console_expect or console_read.
- power_off leaves the board off until power_on. Do not leave a board off
  when you are done.
- The state "unknown" means the relay cannot be read back and has not been
  set since benchhub started; the board is most likely on.`

func (t *tools) registerPower(s *mcp.Server) {
	mcp.AddTool(s, &mcp.Tool{Name: "power_status", Annotations: ro(),
		Description: "Show the board's power switch: on, off or unknown."}, t.powerStatus)
	mcp.AddTool(s, &mcp.Tool{Name: "power_cycle", Annotations: rw(),
		Description: "Turn the board's power off, wait and turn it on again, like pulling the plug. With expect (and send) it then waits for a pattern in the boot output and replies at once, which catches a bootloader's short autoboot window. Needs control."}, t.powerCycle)
	mcp.AddTool(s, &mcp.Tool{Name: "power_off", Annotations: rw(),
		Description: "Turn the board's power off. It stays off until power_on. Needs control."}, t.powerOff)
	mcp.AddTool(s, &mcp.Tool{Name: "power_on", Annotations: rw(),
		Description: "Turn the board's power on. Needs control."}, t.powerOn)
}

// powerDone reports the switch after an operation. since is the offset of
// the first console's output at the start of the operation.
func (t *tools) powerDone(tg *target.Target, since int64, console string, err error) (*mcp.CallToolResult, any, error) {
	if err != nil {
		return nil, nil, toolErr(err, "")
	}
	st, err := tg.PowerStatus()
	if err != nil {
		return nil, nil, toolErr(err, "")
	}
	out := asJSON(st)
	if console != "" {
		out += fmt.Sprintf("\nconsole %s: output after this call starts at since=%d", console, since)
	}
	return text(out), nil, nil
}

// consoleEnd returns a console's name and the offset its next output gets.
// A device without consoles gives "".
func consoleEnd(tg *target.Target, name string) (string, int64) {
	c, err := tg.Console(name)
	if err != nil {
		return "", 0
	}
	_, end := c.Ring().Bounds()
	return c.Name(), end
}

func (t *tools) powerStatus(_ context.Context, req *mcp.CallToolRequest, in probeIn) (*mcp.CallToolResult, any, error) {
	who, err := principalFrom(req)
	if err != nil {
		return nil, nil, err
	}
	a := who.Actor
	tg, err := t.lookup(a, in.Target)
	if err != nil {
		return nil, nil, toolErr(err, "")
	}
	return t.powerDone(tg, 0, "", tg.MayRead(a, ""))
}

func (t *tools) powerSet(ctx context.Context, req *mcp.CallToolRequest, name string, on bool) (*mcp.CallToolResult, any, error) {
	who, err := principalFrom(req)
	if err != nil {
		return nil, nil, err
	}
	a := who.Actor
	tg, err := t.lookup(a, name)
	if err != nil {
		return nil, nil, toolErr(err, "")
	}
	console, since := consoleEnd(tg, "")
	if !on {
		console = ""
	}
	return t.powerDone(tg, since, console, tg.PowerSet(ctx, a, on))
}

func (t *tools) powerOn(ctx context.Context, req *mcp.CallToolRequest, in probeIn) (*mcp.CallToolResult, any, error) {
	return t.powerSet(ctx, req, in.Target, true)
}

func (t *tools) powerOff(ctx context.Context, req *mcp.CallToolRequest, in probeIn) (*mcp.CallToolResult, any, error) {
	return t.powerSet(ctx, req, in.Target, false)
}

type powerCycleIn struct {
	probeIn
	OffMS     int    `json:"off_ms,omitempty" jsonschema:"how long the power stays off, in milliseconds; default: the device's setting, usually 2000"`
	Expect    string `json:"expect,omitempty" jsonschema:"after the power is back, wait for this Go regular expression in the console output, like console_expect"`
	Send      string `json:"send,omitempty" jsonschema:"with expect: reply sent inside the server the moment the pattern matches, like console_expect_send; C escapes allowed"`
	Console   string `json:"console,omitempty" jsonschema:"console for expect; defaults to the target's first console"`
	TimeoutMS int    `json:"timeout_ms,omitempty" jsonschema:"how long to wait for expect (default 10000, max 120000)"`
}

func (t *tools) powerCycle(ctx context.Context, req *mcp.CallToolRequest, in powerCycleIn) (*mcp.CallToolResult, any, error) {
	who, err := principalFrom(req)
	if err != nil {
		return nil, nil, err
	}
	a := who.Actor
	tg, err := t.lookup(a, in.Target)
	if err != nil {
		return nil, nil, toolErr(err, "")
	}
	var re *regexp.Regexp
	if in.Expect != "" {
		if re, err = regexp.Compile(in.Expect); err != nil {
			return nil, nil, toolErr(err, "")
		}
		if _, err := tg.Console(in.Console); err != nil {
			return nil, nil, toolErr(err, "")
		}
	} else if in.Send != "" {
		return nil, nil, badArgs("send needs expect: the pattern to wait for before replying")
	}
	console, since := consoleEnd(tg, in.Console)
	if err := tg.PowerCycle(ctx, a, time.Duration(in.OffMS)*time.Millisecond); err != nil {
		return nil, nil, toolErr(err, "")
	}
	res, _, err := t.powerDone(tg, since, console, nil)
	if err != nil || re == nil {
		return res, nil, err
	}
	var m stream.Match
	if in.Send != "" {
		reply, uerr := stream.DecodeEscapes(in.Send)
		if uerr != nil {
			return nil, nil, toolErr(uerr, "")
		}
		m, err = tg.ExpectSend(ctx, a, in.Console, since, re, reply, target.ClampWait(in.TimeoutMS))
	} else {
		m, err = tg.Expect(ctx, a, in.Console, since, re, target.ClampWait(in.TimeoutMS))
	}
	if err != nil {
		return nil, nil, toolErr(fmt.Errorf("the power was cycled, but: %w", err), m.Before)
	}
	return text(res.Content[0].(*mcp.TextContent).Text + "\n" + matchText(m)), nil, nil
}
