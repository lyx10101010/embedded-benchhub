package mcpserver

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/lyx10101010/embedded-benchhub/internal/stream"
	"github.com/lyx10101010/embedded-benchhub/internal/target"
)

// addressPointer tells of the tool at the start of the instructions.
const addressPointer = `

A console that does not open any more after a reboot or an upgrade: the
board may have another IP address, SSH host key or serial port.
console_address shows and changes them.`

// addressInstructions extend Instructions with what to do about a board
// that is reached another way after a reboot or an upgrade.
const addressInstructions = `

A console that no longer opens after a reboot, a reinstall or an upgrade
(status shows its last_error) may have moved. console_address shows how a
console is reached and changes it; it needs control of that console only,
and the board's other consoles stay open:
- SSH times out or is refused: the board may have another IP address. Read
  it on the board's serial console ("ip addr"), then pass address.
- SSH fails with a host key mismatch: first make sure that the address is
  still this board's. Its old address may belong to another device now;
  then change address and keep the key. Pass forget_host_key: true only
  when the board was reinstalled or upgraded, which gives it a new key.
  The board's serial console, if it has one, can show its own key.
- The serial port is gone: call it without changes to see the PC's serial
  ports, pick a free one of the same kind, pass port, and check from the
  output that it is your board. If it is not, change it back.
- The change is saved for everyone who uses the board. The reply has the
  old value; say in your report what you changed.`

// movedHint points out console_address where an agent finds out that a
// console does not open; "" when all are open or the tool is not offered.
func (t *tools) movedHint(st target.Status) string {
	var names []string
	for _, c := range st.Consoles {
		if (c.Driver == "ssh" || c.Driver == "serial") && !c.Connected && c.LastError != "" && c.State != stream.StatePaused {
			names = append(names, c.Name)
		}
	}
	if !t.moves || !st.Connected || len(names) == 0 {
		return ""
	}
	what := "Console " + names[0] + " does"
	if len(names) > 1 {
		what = "Consoles " + strings.Join(names, ", ") + " do"
	}
	return "\n\n" + what + " not open. If the board has another address, SSH host key or serial port now, console_address shows and changes it."
}

func (t *tools) registerAddress(s *mcp.Server) {
	mcp.AddTool(s, &mcp.Tool{Name: "console_address", Annotations: rw(),
		Description: "Show or change where a console is reached: the SSH address, the saved SSH host key, or the PC's serial port, when a board came back from a reboot or an upgrade with another IP address, key or COM port. Without a change it shows the settings and, for a serial console, the PC's serial ports and who uses them. A change needs control of that console, is saved, and waits for the first connection."}, t.address)
}

type addressIn struct {
	where
	Address       string `json:"address,omitempty" jsonschema:"new address of an SSH console: host or host:port; without a port the old one is kept"`
	ForgetHostKey bool   `json:"forget_host_key,omitempty" jsonschema:"drop the saved SSH host key and save the one the next connection finds; only when the board was reinstalled or upgraded"`
	Port          string `json:"port,omitempty" jsonschema:"new serial port of a serial console, one the PC has now, for example COM47 or /dev/ttyUSB1"`
}

func (t *tools) address(ctx context.Context, req *mcp.CallToolRequest, in addressIn) (*mcp.CallToolResult, any, error) {
	who, err := principalFrom(req)
	if err != nil {
		return nil, nil, err
	}
	a := who.Actor
	tg, err := t.lookup(a, in.Target)
	if err != nil {
		return nil, nil, toolErr(err, "")
	}
	con, err := tg.Console(in.Console)
	if err != nil {
		return nil, nil, toolErr(err, "")
	}
	name := t.qualify(tg.Name) + "/" + con.Name()
	ch := target.AddressChange{Address: strings.TrimSpace(in.Address), ForgetHostKey: in.ForgetHostKey, Port: strings.TrimSpace(in.Port)}
	if ch == (target.AddressChange{}) {
		at, err := tg.Address(a, con.Name())
		if err != nil {
			return nil, nil, toolErr(err, "")
		}
		return text(t.showAddress(name, at, con.Status().Connected)), nil, nil
	}
	res, err := tg.SetAddress(ctx, a, con.Name(), ch)
	if err != nil {
		err = t.qualifyInUse(err)
		if res.Changed {
			return nil, nil, toolErr(fmt.Errorf("%w\n%sthe change is saved", err, moved(name, res)), "")
		}
		return nil, nil, toolErr(err, "")
	}
	var b strings.Builder
	b.WriteString(moved(name, res))
	switch {
	case !tg.Connected():
		b.WriteString("the board is disconnected: connect opens the console there")
	case res.Connected && res.Changed:
		fmt.Fprintf(&b, "connected; new output starts at since=%d", res.Next)
	case res.Connected:
		fmt.Fprintf(&b, "the console is open; its output continues at since=%d", res.Next)
	case errors.Is(res.Err, stream.ErrReopened):
		b.WriteString("someone moved the console again before it connected: call console_address without changes to see where it is")
	case res.Err != nil:
		fmt.Fprintf(&b, "NOT connected: %s\nbenchhub keeps trying", res.Err)
		if res.Changed {
			b.WriteString("; if this was the wrong change, change it back")
		}
	default:
		b.WriteString("not connected yet; benchhub keeps trying: look at status")
	}
	return text(b.String()), nil, nil
}

// moved is the line that says what a change did.
func moved(name string, res target.AddressResult) string {
	now, was := reachedAt(res.Now), reachedAt(res.Was)
	line := name + ": " + now
	switch {
	case !res.Changed:
		return line + ", as before: nothing was changed\n"
	case now != was:
		line += " (was " + was + ")"
	}
	if res.Now.Driver == "ssh" {
		switch {
		case res.Was.HostKey == "":
			line += ", no host key was saved"
		case res.Now.HostKey == "":
			line += ", saved host key forgotten: " + res.Was.HostKey
		default:
			line += ", host key unchanged"
		}
	}
	return line + "\n"
}

// reachedAt names where a console is, a serial port with the adapter it
// follows.
func reachedAt(at target.Address) string {
	if at.USBSerial == "" {
		return at.Where
	}
	return at.Where + " (USB adapter " + at.USBSerial + ")"
}

// showAddress is a console's address and, for a serial console, the ports
// it could be on. open says the console is open now: its port is there,
// even when the system does not list it by that name.
func (t *tools) showAddress(name string, at target.Address, open bool) string {
	var b strings.Builder
	fmt.Fprintf(&b, "%s: %s", name, reachedAt(at))
	if at.Driver == "ssh" {
		if at.HostKey == "" {
			b.WriteString("\nno host key is saved: the next connection saves the board's")
		} else {
			b.WriteString("\nsaved host key: " + at.HostKey)
		}
		return b.String()
	}
	here := open
	var list strings.Builder
	for _, p := range at.Ports {
		here = here || p.Own
		fmt.Fprintf(&list, "\n  %s  %s", p.Name, t.portLine(p))
	}
	if !here {
		b.WriteString(" (not there now)")
	}
	if len(at.Ports) == 0 {
		b.WriteString("\nthe PC has no serial ports now")
		return b.String()
	}
	b.WriteString("\nserial ports of the PC:" + list.String())
	return b.String()
}

// portLine describes a serial port and says who uses it.
func (t *tools) portLine(p target.SerialPort) string {
	var kind string
	if p.USB {
		kind = p.Product
		if p.VID != "" {
			kind += " (" + p.VID + ":" + p.PID + ")"
		}
		if p.USBSerial != "" {
			kind += " serial " + p.USBSerial
		}
		if kind = strings.TrimSpace(kind); kind == "" {
			kind = "USB"
		}
	} else if kind = p.Product; kind == "" {
		kind = "not USB"
	}
	by := "another board"
	if p.UsedBy != "" {
		by = t.qualify(p.UsedBy)
	}
	switch {
	case p.InUse:
		kind += "  in use by " + by
	case p.Used:
		kind += "  free, but set for " + by + ", which is disconnected"
	case !p.Own && !p.Failed:
		kind += "  free"
	}
	if p.Own {
		kind += "  this console's port"
	}
	if p.Failed {
		kind += "  not working: Windows has not started its driver"
	}
	return kind
}
