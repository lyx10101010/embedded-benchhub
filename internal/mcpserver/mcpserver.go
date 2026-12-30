// Package mcpserver exposes benchhub to AI agents as MCP tools over
// streamable HTTP.
package mcpserver

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"

	mcpauth "github.com/modelcontextprotocol/go-sdk/auth"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/lyx10101010/embedded-benchhub/internal/api"
	"github.com/lyx10101010/embedded-benchhub/internal/audit"
	"github.com/lyx10101010/embedded-benchhub/internal/auth"
	"github.com/lyx10101010/embedded-benchhub/internal/bluetooth"
	"github.com/lyx10101010/embedded-benchhub/internal/stream"
	"github.com/lyx10101010/embedded-benchhub/internal/target"
	"github.com/lyx10101010/embedded-benchhub/internal/uploads"
)

// Instructions are sent to the agent when it connects.
const Instructions = `benchhub gives you a seat at a hardware bench that a human also uses.
Each target is a board; each console is one of its serial lines.

How to work:
1. Call list_targets to see boards, consoles and who has control: with
   brief: true for one line per board, then with match (or hub, local,
   connected) for the full details of the boards you use. A board
   with "connected": false has its ports closed: nothing reaches it and its
   consoles only show old output. To use it, acquire_control, then call
   connect. Several boards may share a serial port or a probe (different
   profiles of one bench); connect fails with code "in_use" naming the
   board that has it. Pass take_over only when the human agreed to switch,
   and call disconnect when you are done with a board you connected.
2. Reading never needs control: console_read with no "since" shows the
   most recent output (what is on screen); then pass the returned "next" as
   "since" to follow new output.
3. Before any tool that writes to a board, call acquire_control. Pass consoles: ["shell"] to take only the consoles you use, so a human can keep working on the others; leave consoles out for power, the probe, serial_flash, connect and disconnect, which need the whole board. You only get what nobody else holds.
   The reply ends with the owner's notes on the board, if there are any (list_targets shows "has_notes"; status shows them without taking control): keep to them.
4. A human can take control back at any moment. Your pending call then fails
   with code "revoked". Stop, read the console, and ask the human before
   acquiring control again. Flashing and erasing a chip are the exception:
   they run to completion, because stopping them would leave the chip
   half-written, and return their result.
5. Prefer console_exec for shell commands: it sends the line, waits for the
   prompt and returns clean output.
6. Bootloaders often give only a second or two to interrupt autoboot.
   console_expect_send (pattern + key to send) replies from inside the
   server the instant the pattern appears, but only once it is waiting.
   Your client may run tools that change a device one after another, even
   when you call them together, so do not call the trigger in the same
   batch: start it with a delay first, for example console_exec
   "(sleep 3; reboot) &", then call console_expect_send. To merely wait
   for output after an action, pass the offset console_write returned as
   "since" to console_expect; nothing printed in between is missed.
7. If console_exec times out, the command may still be running (for
   example ping). Until the prompt is back, console_exec refuses to type
   another command (code "console_busy") and shows the recent output. Wait
   and retry, or send "\x03" with console_write, or pass interrupt: true to
   have console_exec send Ctrl-C first. The same goes for a shell left at
   its ">" continuation prompt (code "continuation_prompt"): an unclosed
   quote, or a line longer than the shell takes (about 500 characters).
   On a device whose own prompt is ">", pass prompt "> ?$".
8. A console whose status shows "auto_login": true logs in by itself:
   after a reboot benchhub answers the board's login prompts. Do not type
   a user name or password there; just wait for the shell prompt with
   console_expect. If it does not come, ask the human.
9. Call release_control when you are done.

Access: you are an agent of this hub, or of a hub this one shares boards
with, and the bench's owner decides per board what you may do.
list_targets shows only the boards you may see, with "your_level" on
each: view (read only) or operate (acquire control and write). An agent
never takes control from someone else. A board you may not see is
reported as not found. The
code "forbidden" means your access does not allow what you tried, for
example writing to a board you may only view. Do not retry and do not
look for another way around it: tell the human and ask the board's
owner for access. Control
you hold but do not use is released after a while; call acquire_control
again if you lost it.

Control keys in console_write use C escapes: "\r" Enter, "\x03" Ctrl-C,
"\x04" Ctrl-D, "\e" Escape.`

// Tool groups. The basic tools (listing, control, connecting, reading and
// writing consoles) are always offered; these groups only when the bench
// has the hardware for them and its owner has not turned them off. Every
// tool an agent is offered costs it context, used or not.
const (
	// GroupLine is serial line control: break, DTR/RTS, baud rate.
	GroupLine = "line"
	// GroupAddress changes where a console is reached: its SSH address and
	// saved host key, or its serial port.
	GroupAddress = "address"
	// GroupTransfer sends files to a bootloader over a serial console.
	GroupTransfer = "transfer"
	// GroupFiles copies files to and from a Linux board over an SSH
	// console.
	GroupFiles = "files"
	// GroupProbe is the debug probe, without what GroupFlash holds.
	GroupProbe = "probe"
	// GroupFlash rewrites a chip's flash through the debug probe:
	// programming and erasing.
	GroupFlash = "flash"
	// GroupSerialFlash rewrites a chip's flash through its serial port,
	// with a tool such as esptool, and runs esptool and espefuse with an
	// agent's own arguments (eFuses, encrypted writes).
	GroupSerialFlash = "serial_flash"
	// GroupPower is the power switch.
	GroupPower = "power"
	// GroupBLE is Bluetooth LE: the bench's adapter as the central, for
	// any device in range.
	GroupBLE = "ble"
	// GroupLog reads the session log, and watches what is added to it.
	GroupLog = "log"
)

// Groups lists the tool groups in the order they are shown.
var Groups = []string{GroupLine, GroupAddress, GroupTransfer, GroupFiles, GroupSerialFlash, GroupProbe, GroupFlash, GroupPower, GroupBLE, GroupLog}

// DefaultOff lists the groups an agent gets only after the bench's owner
// turned them on: what flashing does to a board is not undone by a reset,
// and Bluetooth reaches every device in range, not only the bench's.
var DefaultOff = []string{GroupFlash, GroupSerialFlash, GroupBLE}

// GroupTools names the tools of each group, for the settings page.
var GroupTools = map[string][]string{
	GroupLine:     {"console_break", "console_set_lines", "console_config"},
	GroupAddress:  {"console_address"},
	GroupTransfer: {"console_send_file"},
	GroupFiles:    {"console_put_file", "console_get_file"},
	GroupProbe: {"probe_status", "probe_reset", "probe_halt", "probe_go", "probe_read_memory",
		"probe_write_memory", "probe_registers", "probe_write_register", "probe_monitor", "probe_log"},
	GroupFlash:       {"probe_flash", "probe_erase"},
	GroupSerialFlash: {"serial_flash", "esptool"},
	GroupPower:       {"power_status", "power_cycle", "power_off", "power_on"},
	GroupBLE: {"ble_scan", "ble_connect", "ble_disconnect", "ble_connections", "ble_read", "ble_write",
		"ble_subscribe", "ble_notifications"},
	GroupLog: {"get_log", "watch"},
}

// Options configure the MCP server.
type Options struct {
	Registry *target.Registry
	Auth     *auth.Auth
	// LogFor returns the session log of a target, or nil.
	LogFor func(target string) *audit.Log
	// Uploads stores firmware for probe_flash; may be nil.
	Uploads *uploads.Store
	Version string
	// Groups returns the tool groups to offer right now; nil offers all.
	// It is asked for every request, so a new device or a changed setting
	// shows the next time an agent lists the tools.
	Groups func() []string
	// Bluetooth is the bench's Bluetooth LE adapter; nil leaves the
	// Bluetooth tools out.
	Bluetooth *bluetooth.Hub
	// Remote forwards tool calls for boards of other hubs (hub/board) to
	// the hub that owns them; nil: this hub is in no mesh.
	Remote api.Remote
	// Fanout adds the boards of other hubs to list_targets; may be nil.
	Fanout *api.Fanout
	// Hub returns this hub's name, on the owner's side of the mesh: names
	// of boards in what the tools print are qualified with it, as callers
	// of other hubs address them.
	Hub func() string
	// FromContext takes the caller from the request's context
	// (auth.From) instead of a bearer token, and answers in JSON: for the
	// owner's side of the mesh, where the mesh dispatcher has put the
	// caller of another hub there.
	FromContext bool

	// watches counts the running watches, for every server of a Handler.
	watches *watchCount
}

// Handler returns an authenticated streamable-HTTP MCP handler.
func Handler(opts Options) http.Handler {
	opts.watches = new(watchCount)
	// One server per set of groups; a bench has few.
	var (
		mu      sync.Mutex
		servers = map[string]*mcp.Server{}
	)
	server := func(*http.Request) *mcp.Server {
		groups := Groups
		if opts.Groups != nil {
			groups = opts.Groups()
		}
		key := strings.Join(normalGroups(groups), ",")
		mu.Lock()
		defer mu.Unlock()
		srv := servers[key]
		if srv == nil {
			srv = NewServer(opts, groups...)
			servers[key] = srv
		}
		return srv
	}
	h := mcp.NewStreamableHTTPHandler(server, &mcp.StreamableHTTPOptions{
		Stateless: true,
		// The edge waits for one JSON answer to a forwarded call.
		JSONResponse: opts.FromContext,
		// Requests come from the mesh dispatcher with Host <hub>.mesh, not
		// from a browser: the public port never mounts this handler.
		DisableLocalhostProtection: opts.FromContext,
	})
	info := func(p auth.Principal, r *http.Request) *mcpauth.TokenInfo {
		// The user ID ties an MCP session to its caller: by ID, so a
		// renamed agent keeps its session.
		return &mcpauth.TokenInfo{UserID: string(p.Kind) + ":" + p.ID + "@" + p.OriginID, Scopes: []string{string(p.Kind)}, Extra: map[string]any{principalKey: p, requestKey: r.Context()}}
	}
	verify := func(_ context.Context, token string, r *http.Request) (*mcpauth.TokenInfo, error) {
		p, ok := opts.Auth.Lookup(token)
		if !ok {
			return nil, mcpauth.ErrInvalidToken
		}
		return info(p, r), nil
	}
	if opts.FromContext {
		// The caller is the one the mesh dispatcher put in the context;
		// a token in the request counts for nothing. Only a caller of
		// another hub, without rights of this hub's own, comes this way,
		// so a mistaken mount on the public port serves nobody.
		verify = func(_ context.Context, _ string, r *http.Request) (*mcpauth.TokenInfo, error) {
			p, ok := auth.From(r.Context())
			if !ok || p.OriginID == "" {
				return nil, mcpauth.ErrInvalidToken
			}
			return info(p, r), nil
		}
	}
	checked := mcpauth.RequireBearerToken(verify, &mcpauth.RequireBearerTokenOptions{AllowMissingExpiration: true})(h)
	if !opts.FromContext {
		return checked
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// RequireBearerToken wants a token before it asks verify, and
		// principalFrom reads the caller from what verify returns.
		r2 := new(http.Request)
		*r2 = *r
		r2.Header = r.Header.Clone()
		r2.Header.Set("Authorization", "Bearer mesh")
		checked.ServeHTTP(w, r2)
	})
}

// normalGroups returns the known groups among names, in the order of
// Groups, each once.
func normalGroups(names []string) []string {
	var out []string
	for _, g := range Groups {
		if slices.Contains(names, g) {
			out = append(out, g)
		}
	}
	return out
}

// NewServer builds the MCP server with the basic tools and those of the
// given groups, and instructions that mention only what is offered.
func NewServer(opts Options, groups ...string) *mcp.Server {
	if opts.watches == nil {
		opts.watches = new(watchCount)
	}
	groups = normalGroups(groups)
	on := func(g string) bool { return slices.Contains(groups, g) }
	instructions := Instructions
	// Near the start: clients cut long instructions short.
	if on(GroupAddress) {
		instructions = strings.Replace(instructions, "\n\nHow to work:", addressPointer+"\n\nHow to work:", 1)
	}
	if on(GroupLog) {
		instructions = strings.Replace(instructions, "\n\nHow to work:", logInstructions+"\n\nHow to work:", 1)
	}
	if on(GroupAddress) {
		instructions += addressInstructions
	}
	if on(GroupProbe) {
		instructions += probeInstructions
		if on(GroupFlash) {
			instructions += flashInstructions
		} else {
			instructions += noFlashInstructions
		}
	}
	if on(GroupPower) {
		instructions += powerInstructions
	}
	if on(GroupTransfer) {
		instructions += transferInstructions
	}
	if on(GroupFiles) {
		instructions += filesInstructions
	}
	if on(GroupSerialFlash) {
		instructions += serialFlashInstructions
	}
	if on(GroupBLE) && opts.Bluetooth != nil {
		instructions += bleInstructions
	}
	if opts.Remote != nil {
		instructions += meshInstructions
	}
	s := mcp.NewServer(&mcp.Implementation{Name: "benchhub", Version: opts.Version},
		&mcp.ServerOptions{Instructions: instructions})
	t := &tools{opts: opts, moves: on(GroupAddress)}
	// keepWaiting is outermost, so the agent hears progress while a call
	// waits for another hub.
	s.AddReceivingMiddleware(keepWaiting, endWithRequest, t.forward)
	t.register(s)
	if on(GroupLine) {
		t.registerLine(s)
	}
	if on(GroupAddress) {
		t.registerAddress(s)
	}
	if on(GroupTransfer) {
		t.registerTransfer(s)
	}
	if on(GroupFiles) {
		t.registerFiles(s)
	}
	if on(GroupProbe) {
		t.registerProbe(s)
	}
	if on(GroupFlash) {
		t.registerFlash(s)
	}
	if on(GroupSerialFlash) {
		t.registerSerialFlash(s)
	}
	if on(GroupPower) {
		t.registerPower(s)
	}
	if on(GroupBLE) && opts.Bluetooth != nil {
		t.registerBLE(s)
	}
	if on(GroupLog) {
		t.registerLog(s)
	}
	return s
}

type tools struct {
	opts Options
	// moves says console_address is offered.
	moves bool
}

// principalKey is where the verifier puts the caller in TokenInfo.Extra,
// and requestKey the context of the HTTP request.
const (
	principalKey = "principal"
	requestKey   = "request"
)

// principalFrom recovers the caller from the verified bearer token.
func principalFrom(req *mcp.CallToolRequest) (auth.Principal, error) {
	if req != nil && req.Extra != nil && req.Extra.TokenInfo != nil {
		if p, ok := req.Extra.TokenInfo.Extra[principalKey].(auth.Principal); ok {
			return p, nil
		}
	}
	return auth.Principal{}, errors.New("unauthenticated")
}

func text(s string) *mcp.CallToolResult {
	return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: s}}}
}

func asJSON(v any) string {
	b, _ := json.MarshalIndent(v, "", "  ")
	return string(b)
}

// toolErr turns an error into a readable tool error with a stable code and
// any partial output.
// badArgs reports a mistake in a tool's arguments with its code, as
// toolErr reports every other error: "[bad_request] ...".
func badArgs(format string, a ...any) error {
	return toolErr(fmt.Errorf(format, a...), "")
}

func toolErr(err error, partial string) error {
	_, body := api.Classify(err)
	msg := fmt.Sprintf("[%s] %s", body.Code, body.Error)
	if partial != "" {
		msg += "\n--- output seen so far ---\n" + lastLines(partial)
	}
	return errors.New(msg)
}

// Common addressing for every tool.
type where struct {
	Target  string `json:"target,omitempty" jsonschema:"board name, or hub/board for a board of another hub; may be omitted when this hub has only one board"`
	Console string `json:"console,omitempty" jsonschema:"console name; defaults to the target's first console"`
}

// lookup finds a target among those a may see, so a hidden board reads
// like a missing one. On the owner's side of the mesh the error lists
// no boards.
func (t *tools) lookup(a target.Actor, name string) (*target.Target, error) {
	tg, err := t.opts.Registry.GetFor(a, name)
	switch {
	case err == nil || t.opts.Hub == nil:
	case name == "":
		return nil, fmt.Errorf("%w: target name required", target.ErrUnknown)
	default:
		return nil, unknownTarget{t.qualify(name)}
	}
	return tg, err
}

func ro() *mcp.ToolAnnotations { return &mcp.ToolAnnotations{ReadOnlyHint: true} }

func rw() *mcp.ToolAnnotations {
	destructive := true
	return &mcp.ToolAnnotations{DestructiveHint: &destructive}
}

func (t *tools) register(s *mcp.Server) {
	mcp.AddTool(s, &mcp.Tool{Name: "list_targets", Annotations: ro(),
		Description: "List boards: connected or not, their consoles (port open?, output offsets) and who controls each console. brief gives one line per board; match, hub, local and connected narrow the list."}, t.listTargets)
	mcp.AddTool(s, &mcp.Tool{Name: "status", Annotations: ro(),
		Description: "Show one board: control holder, console state and the owner's notes on it."}, t.status)
	mcp.AddTool(s, &mcp.Tool{Name: "acquire_control",
		Description: "Take control of some consoles of a board, or of the whole board when you leave consoles out, so you can write to it. Fails if a human or another agent holds what you ask for."}, t.acquire)
	mcp.AddTool(s, &mcp.Tool{Name: "release_control",
		Description: "Give back control of some consoles, or of everything you hold on the board when you leave consoles out."}, t.release)
	mcp.AddTool(s, &mcp.Tool{Name: "connect", Annotations: rw(),
		Description: "Open a board's ports: its serial or SSH consoles and its debug probe (requires control). Boards start disconnected unless the owner set them to connect when benchhub starts. Fails with code in_use when another connected board uses the same serial port or J-Link; take_over disconnects that board first."}, t.connect)
	mcp.AddTool(s, &mcp.Tool{Name: "disconnect", Annotations: rw(),
		Description: "Close a board's ports so other boards or programs can use them (requires control). Old console output stays readable."}, t.disconnect)
	mcp.AddTool(s, &mcp.Tool{Name: "console_read", Annotations: ro(),
		Description: "Read console output. Without since: the most recent output. With since: output after that offset; waits up to wait_ms for new output. Returns next offset to continue from."}, t.read)
	mcp.AddTool(s, &mcp.Tool{Name: "console_write", Annotations: rw(),
		Description: `Send raw keys to the console (requires control). C escapes: \r Enter, \x03 Ctrl-C. Does not wait for output; follow with console_read or console_expect.`}, t.write)
	mcp.AddTool(s, &mcp.Tool{Name: "console_expect", Annotations: ro(),
		Description: "Wait until a regular expression appears in the output (escape sequences removed). Without since, only output arriving after the call counts."}, t.expect)
	mcp.AddTool(s, &mcp.Tool{Name: "console_expect_send", Annotations: rw(),
		Description: "Wait for a pattern and send a reply the instant it appears, inside the server (requires control). Use it to catch short windows such as 'Hit any key to stop autoboot'."}, t.expectSend)
	mcp.AddTool(s, &mcp.Tool{Name: "console_exec", Annotations: rw(),
		Description: "Run a command and return its output: sends it, skips the echo, waits for the prompt (requires control). The command may span several lines, such as a here-document; the echo of every line is skipped. Uses the console's configured prompt unless you pass one."}, t.exec)
}

// registerLine adds the tools for a serial line's own controls.
func (t *tools) registerLine(s *mcp.Server) {
	mcp.AddTool(s, &mcp.Tool{Name: "console_break", Annotations: rw(),
		Description: "Send a serial line break (requires control)."}, t.breakLine)
	mcp.AddTool(s, &mcp.Tool{Name: "console_set_lines", Annotations: rw(),
		Description: "Set the DTR and/or RTS control lines, which some adapters wire to reset or boot-mode pins (requires control)."}, t.setLines)
	mcp.AddTool(s, &mcp.Tool{Name: "console_config", Annotations: rw(),
		Description: "Change the console baud rate (requires control)."}, t.config)
}

// logInstructions tell of the tools for long tests.
const logInstructions = `

To wait longer than two minutes, for a test, a crash or a rare message, call
watch; do not sleep and do not poll a console. It needs no control. What has
happened already, get_log finds and counts, on several boards and over days.`

// registerLog adds the session log tools.
func (t *tools) registerLog(s *mcp.Server) {
	mcp.AddTool(s, &mcp.Tool{Name: "get_log", Annotations: ro(),
		Description: "Read the session log: received output, keys sent (and by whom) and control changes, for today or a given day. It also searches: pattern, since, until and with find lines of one or several boards over days, in the order of time, and count tells how many of each instead, which suits a long test."}, t.getLog)
	mcp.AddTool(s, &mcp.Tool{Name: "watch", Annotations: ro(),
		Description: "Wait up to 12 hours until an output line matches pattern or a board crashes, and get the line or the output around the crash. With keep_going, watch until the time is up and get how often each happened. Needs no control. Crashes of ESP-IDF, Zephyr and Linux are recognised on serial and RTT consoles. If the call breaks off, get_log with since has what it saw."}, t.watch)
}

type empty struct{}

// listIn narrows list_targets. None of its fields is called target: a
// tool with one is a board tool, sent to the board's hub.
type listIn struct {
	Match     string `json:"match,omitempty" jsonschema:"only boards whose name or description contains this text, ignoring case"`
	Hub       string `json:"hub,omitempty" jsonschema:"only the boards of this hub; no other hub is asked"`
	Local     bool   `json:"local,omitempty" jsonschema:"only this hub's own boards; no other hub is asked"`
	Connected bool   `json:"connected,omitempty" jsonschema:"only boards whose ports are open"`
	Brief     bool   `json:"brief,omitempty" jsonschema:"one line per board instead of JSON"`
}

func (t *tools) listTargets(ctx context.Context, req *mcp.CallToolRequest, in listIn) (*mcp.CallToolResult, any, error) {
	who, err := principalFrom(req)
	if err != nil {
		return nil, nil, err
	}
	a := who.Actor
	filter := api.BoardFilter{Match: in.Match, Hub: in.Hub, Local: in.Local, Connected: in.Connected}
	// A caller of another hub is shown this hub's boards only.
	mesh := t.opts.Fanout != nil && who.OriginID == ""
	if mesh {
		filter = filter.For(t.opts.Fanout.Self())
	}
	out := []api.Board{}
	for _, tg := range t.opts.Registry.Visible(a) {
		out = append(out, api.Board{Status: t.statusFor(a, tg)})
	}
	if mesh {
		out = append(out, t.opts.Fanout.BoardsFor(ctx, who, filter)...)
	}
	out = filter.Filter(out)
	msg := fmt.Sprintf("you are %s\n", a)
	if in.Brief {
		lines := make([]string, len(out))
		for i, b := range out {
			lines[i] = briefBoard(b, a)
		}
		msg += strings.Join(lines, "\n")
	} else {
		msg += asJSON(out)
	}
	if len(out) == 0 && filter != (api.BoardFilter{}) {
		// An empty list alone reads as "there are no boards", and a
		// mistyped hub name looks the same as a hub without any.
		msg = strings.TrimSuffix(msg, "\n") + "\n" + t.nothingListed(who, filter, mesh)
	}
	if mesh {
		var down []string
		for _, h := range t.opts.Fanout.States(who.IsOwner()) {
			if h.State != "ok" && filter.Asks(h.Name) {
				down = append(down, fmt.Sprintf("%s (%s)", h.Name, h.State))
			}
		}
		if len(down) > 0 {
			msg += "\nunreachable hubs: " + strings.Join(down, ", ")
		}
	}
	return text(msg), nil, nil
}

// nothingListed says why a filtered listing is empty: no hub has the
// name asked for, with the names there are, or no board passes.
func (t *tools) nothingListed(who auth.Principal, filter api.BoardFilter, mesh bool) string {
	if mesh && filter.Hub != "" {
		names := []string{t.opts.Fanout.Self() + " (this one)"}
		for _, h := range t.opts.Fanout.States(who.IsOwner()) {
			if h.Name == filter.Hub {
				names = nil
				break
			}
			names = append(names, h.Name)
		}
		if names != nil {
			return fmt.Sprintf("no hub is called %q; the hubs are %s", filter.Hub, strings.Join(names, ", "))
		}
	}
	return "no board passes the filter; call list_targets without it to see every board"
}

// briefDescription is the most of a board's description a brief line
// shows.
const briefDescription = 60

// briefBoard is one line about b for list_targets brief, as a sees it:
// what an agent needs to pick a board and to know what it may do there.
func briefBoard(b api.Board, a target.Actor) string {
	var sb strings.Builder
	sb.WriteString(b.Name + ": ")
	if b.Connected {
		sb.WriteString("connected")
	} else {
		sb.WriteString("disconnected")
	}
	if b.YourLevel != "" {
		sb.WriteString(", " + b.YourLevel)
	}
	holders := map[string]*target.Actor{}
	for _, cc := range b.Control.Consoles {
		holders[cc.Name] = cc.Holder
	}
	var cons []string
	for _, c := range b.Consoles {
		var d []string
		if c.Driver != "" {
			d = append(d, c.Driver)
		}
		if b.Connected && c.State != "" && c.State != stream.StateOpen {
			d = append(d, c.State)
		}
		switch h := holders[c.Name]; {
		case h == nil:
			d = append(d, "free")
		case h.Same(a):
			d = append(d, "held by you")
		default:
			d = append(d, "held by "+h.String())
		}
		if c.AutoLogin {
			d = append(d, "auto_login")
		}
		if c.Flasher != "" {
			d = append(d, "flasher "+c.Flasher)
		}
		cons = append(cons, c.Name+" ("+strings.Join(d, ", ")+")")
	}
	if len(cons) > 0 {
		sb.WriteString("; consoles " + strings.Join(cons, ", "))
	}
	if p := b.Probe; p != nil {
		fmt.Fprintf(&sb, "; probe %s %s %s", p.Driver, p.Device, p.State)
		if p.Run != "" && p.Run != "unknown" {
			sb.WriteString(", " + p.Run)
		}
		if len(p.Cores) > 0 {
			var names []string
			for _, c := range p.Cores {
				names = append(names, c.Name)
			}
			sb.WriteString(" (cores " + strings.Join(names, ", ") + ")")
		}
	}
	if p := b.Power; p != nil {
		sb.WriteString("; power " + p.State)
	}
	if c := b.LastCrash; c != nil && time.Since(c.Time) < 24*time.Hour {
		fmt.Fprintf(&sb, "; %s crashed %s ago", c.Console, age(time.Since(c.Time)))
	}
	if b.HasNotes {
		sb.WriteString("; has notes")
	}
	if d := []rune(strings.TrimSpace(b.Description)); len(d) > 0 {
		if len(d) > briefDescription {
			d = append(d[:briefDescription], '…')
		}
		sb.WriteString(" — " + string(d))
	}
	return sb.String()
}

// age is d in its largest unit: 42s, 12m, 5h. Another hub's clock may be
// ahead of this one's.
func age(d time.Duration) string {
	switch d = max(0, d); {
	case d < time.Minute:
		return fmt.Sprintf("%ds", int(d.Seconds()))
	case d < time.Hour:
		return fmt.Sprintf("%dm", int(d.Minutes()))
	}
	return fmt.Sprintf("%dh", int(d.Hours()))
}

type statusIn struct {
	Target string `json:"target,omitempty" jsonschema:"board name, or hub/board for a board of another hub; may be omitted when this hub has only one board"`
}

func (t *tools) status(_ context.Context, req *mcp.CallToolRequest, in statusIn) (*mcp.CallToolResult, any, error) {
	who, err := principalFrom(req)
	if err != nil {
		return nil, nil, err
	}
	a := who.Actor
	tg, err := t.lookup(a, in.Target)
	if err != nil {
		return nil, nil, toolErr(err, "")
	}
	st := t.statusFor(a, tg)
	return text(asJSON(st) + notesText(tg) + t.movedHint(st)), nil, nil
}

// notesText is what the board's owner wrote for whoever works on it, to
// follow a tool's reply; "" without notes. Every writing tool needs
// acquire_control first, so an agent has read them before it changes
// anything, without a tool of their own that it would have to remember.
func notesText(tg *target.Target) string {
	notes := tg.Notes()
	if notes == "" {
		return ""
	}
	return "\n\nNotes from the board's owner. Keep to them; if they conflict with your task, ask the human:\n" + notes
}

// controlIn is the input of acquire_control and release_control.
type controlIn struct {
	Target   string   `json:"target,omitempty" jsonschema:"board name, or hub/board for a board of another hub; may be omitted when this hub has only one board"`
	Consoles []string `json:"consoles,omitempty" jsonschema:"consoles to acquire, for example [\"shell\"]; leave out for the whole board (power, probe, serial_flash, connect need it)"`
}

func (t *tools) acquire(_ context.Context, req *mcp.CallToolRequest, in controlIn) (*mcp.CallToolResult, any, error) {
	who, err := principalFrom(req)
	if err != nil {
		return nil, nil, err
	}
	a := who.Actor
	tg, err := t.lookup(a, in.Target)
	if err != nil {
		return nil, nil, toolErr(err, "")
	}
	if _, err := tg.Acquire(a, in.Consoles); err != nil {
		return nil, nil, toolErr(err, "")
	}
	return text("control acquired\n" + asJSON(tg.ControlFor(a)) + notesText(tg)), nil, nil
}

type connectIn struct {
	Target   string `json:"target,omitempty" jsonschema:"board name, or hub/board for a board of another hub; may be omitted when this hub has only one board"`
	TakeOver bool   `json:"take_over,omitempty" jsonschema:"disconnect other boards that use the same serial port or debug probe first; only when the human agreed"`
}

func (t *tools) connect(ctx context.Context, req *mcp.CallToolRequest, in connectIn) (*mcp.CallToolResult, any, error) {
	who, err := principalFrom(req)
	if err != nil {
		return nil, nil, err
	}
	a := who.Actor
	tg, err := t.lookup(a, in.Target)
	if err != nil {
		return nil, nil, toolErr(err, "")
	}
	if err := tg.Connect(ctx, a, in.TakeOver); err != nil {
		return nil, nil, toolErr(t.qualifyInUse(err), "")
	}
	return text("connected; ports are opening\n" + asJSON(t.statusFor(a, tg))), nil, nil
}

func (t *tools) disconnect(ctx context.Context, req *mcp.CallToolRequest, in statusIn) (*mcp.CallToolResult, any, error) {
	who, err := principalFrom(req)
	if err != nil {
		return nil, nil, err
	}
	a := who.Actor
	tg, err := t.lookup(a, in.Target)
	if err != nil {
		return nil, nil, toolErr(err, "")
	}
	if err := tg.Disconnect(ctx, a); err != nil {
		return nil, nil, toolErr(err, "")
	}
	return text("disconnected\n" + asJSON(t.statusFor(a, tg))), nil, nil
}

func (t *tools) release(_ context.Context, req *mcp.CallToolRequest, in controlIn) (*mcp.CallToolResult, any, error) {
	who, err := principalFrom(req)
	if err != nil {
		return nil, nil, err
	}
	a := who.Actor
	tg, err := t.lookup(a, in.Target)
	if err != nil {
		return nil, nil, toolErr(err, "")
	}
	if err := tg.CheckConsoles(in.Consoles); err != nil {
		return nil, nil, toolErr(err, "")
	}
	tg.Release(a, in.Consoles)
	return text("control state now\n" + asJSON(tg.ControlFor(a))), nil, nil
}

type readIn struct {
	where
	Since    *int64 `json:"since,omitempty" jsonschema:"stream offset to read from (the next value of a previous call); omit for the latest output"`
	MaxBytes int    `json:"max_bytes,omitempty" jsonschema:"maximum bytes to return (default 16384, max 262144)"`
	WaitMS   int    `json:"wait_ms,omitempty" jsonschema:"when nothing new is available, wait up to this long for output (max 120000)"`
	Raw      bool   `json:"raw,omitempty" jsonschema:"keep escape sequences and show control bytes as \\xHH"`
}

func (t *tools) read(ctx context.Context, req *mcp.CallToolRequest, in readIn) (*mcp.CallToolResult, any, error) {
	who, err := principalFrom(req)
	if err != nil {
		return nil, nil, err
	}
	a := who.Actor
	tg, err := t.lookup(a, in.Target)
	if err != nil {
		return nil, nil, toolErr(err, "")
	}
	res, err := tg.Read(ctx, a, in.Console, in.Since, in.MaxBytes, time.Duration(in.WaitMS)*time.Millisecond, in.Raw)
	if err != nil {
		return nil, nil, toolErr(err, "")
	}
	head := fmt.Sprintf("from=%d next=%d", res.From, res.Next)
	if res.Lost > 0 {
		head += fmt.Sprintf(" lost=%d (output overwritten before it was read)", res.Lost)
	}
	if res.More {
		head += " more=true (call again with since=next)"
	}
	return text(head + "\n---\n" + res.Data), nil, nil
}

type writeIn struct {
	where
	Data    string `json:"data" jsonschema:"keys to send; C escapes allowed (\\r Enter, \\x03 Ctrl-C)"`
	Literal bool   `json:"literal,omitempty" jsonschema:"send data exactly as given, without decoding escapes"`
}

func (t *tools) write(ctx context.Context, req *mcp.CallToolRequest, in writeIn) (*mcp.CallToolResult, any, error) {
	who, err := principalFrom(req)
	if err != nil {
		return nil, nil, err
	}
	a := who.Actor
	tg, err := t.lookup(a, in.Target)
	if err != nil {
		return nil, nil, toolErr(err, "")
	}
	data := []byte(in.Data)
	if !in.Literal {
		if data, err = stream.DecodeEscapes(in.Data); err != nil {
			return nil, nil, toolErr(err, "")
		}
	}
	c, err := tg.Console(in.Console)
	if err != nil {
		return nil, nil, toolErr(err, "")
	}
	_, before := c.Ring().Bounds()
	if err := tg.Write(ctx, a, in.Console, data, target.WriteOptions{}); err != nil {
		return nil, nil, toolErr(err, "")
	}
	return text(fmt.Sprintf("sent %d bytes; output caused by them starts at offset %d (pass it as since to console_expect or console_read)", len(data), before)), nil, nil
}

type expectIn struct {
	where
	Pattern   string `json:"pattern" jsonschema:"Go regular expression matched against output with escape sequences and carriage returns removed"`
	Since     *int64 `json:"since,omitempty" jsonschema:"search from this offset; omit to consider only output that arrives after the call"`
	TimeoutMS int    `json:"timeout_ms,omitempty" jsonschema:"how long to wait (default 10000, max 120000)"`
}

func (t *tools) expectArgs(a target.Actor, in expectIn) (*target.Target, *regexp.Regexp, int64, error) {
	tg, err := t.lookup(a, in.Target)
	if err != nil {
		return nil, nil, 0, err
	}
	if in.Pattern == "" {
		return nil, nil, 0, errors.New("pattern is required")
	}
	re, err := regexp.Compile(in.Pattern)
	if err != nil {
		return nil, nil, 0, err
	}
	c, err := tg.Console(in.Console)
	if err != nil {
		return nil, nil, 0, err
	}
	_, since := c.Ring().Bounds()
	if in.Since != nil {
		since = *in.Since
	}
	return tg, re, since, nil
}

// shownLines is how many lines of output a reply shows before a match or
// a failure. Waiting from an early offset can pass a whole boot log; the
// lines just before are what explain the result, and console_read shows
// the rest.
const shownLines = 40

// lastLines keeps the last shownLines lines of s and says how many it
// left out.
func lastLines(s string) string {
	body := strings.TrimSuffix(s, "\n")
	lines := strings.Split(body, "\n")
	if len(lines) <= shownLines {
		return s
	}
	kept := strings.Join(lines[len(lines)-shownLines:], "\n")
	if strings.HasSuffix(s, "\n") {
		kept += "\n"
	}
	return fmt.Sprintf("(%d earlier lines omitted; console_read shows them)\n%s", len(lines)-shownLines, kept)
}

func matchText(m stream.Match) string {
	var b strings.Builder
	fmt.Fprintf(&b, "matched %q at offset %d; continue from next=%d\n", m.Text, m.Start, m.End)
	if m.Truncated {
		b.WriteString("(output before the match was truncated)\n")
	}
	b.WriteString("--- output before the match ---\n")
	b.WriteString(lastLines(m.Before))
	return b.String()
}

func (t *tools) expect(ctx context.Context, req *mcp.CallToolRequest, in expectIn) (*mcp.CallToolResult, any, error) {
	who, err := principalFrom(req)
	if err != nil {
		return nil, nil, err
	}
	a := who.Actor
	tg, re, since, err := t.expectArgs(a, in)
	if err != nil {
		return nil, nil, toolErr(err, "")
	}
	m, err := tg.Expect(ctx, a, in.Console, since, re, target.ClampWait(in.TimeoutMS))
	if err != nil {
		return nil, nil, toolErr(err, m.Before)
	}
	return text(matchText(m)), nil, nil
}

type expectSendIn struct {
	expectIn
	Send string `json:"send" jsonschema:"reply to send when the pattern matches; C escapes allowed"`
}

func (t *tools) expectSend(ctx context.Context, req *mcp.CallToolRequest, in expectSendIn) (*mcp.CallToolResult, any, error) {
	who, err := principalFrom(req)
	if err != nil {
		return nil, nil, err
	}
	a := who.Actor
	tg, re, since, err := t.expectArgs(a, in.expectIn)
	if err != nil {
		return nil, nil, toolErr(err, "")
	}
	reply, err := stream.DecodeEscapes(in.Send)
	if err != nil {
		return nil, nil, toolErr(err, "")
	}
	m, err := tg.ExpectSend(ctx, a, in.Console, since, re, reply, target.ClampWait(in.TimeoutMS))
	if err != nil {
		return nil, nil, toolErr(err, m.Before)
	}
	return text(fmt.Sprintf("sent %s\n%s", target.Printable(reply, 80), matchText(m))), nil, nil
}

type execIn struct {
	where
	Cmd       string `json:"cmd" jsonschema:"command line to run, without the trailing Enter"`
	Prompt    string `json:"prompt,omitempty" jsonschema:"regular expression for the prompt that ends the command; defaults to the console's configured prompt"`
	TimeoutMS int    `json:"timeout_ms,omitempty" jsonschema:"how long to wait for the prompt (default 10000, max 120000)"`
	Interrupt bool   `json:"interrupt,omitempty" jsonschema:"when the console is busy with an earlier command or the shell waits for the rest of a line, send Ctrl-C first instead of failing"`
}

func (t *tools) exec(ctx context.Context, req *mcp.CallToolRequest, in execIn) (*mcp.CallToolResult, any, error) {
	who, err := principalFrom(req)
	if err != nil {
		return nil, nil, err
	}
	a := who.Actor
	tg, err := t.lookup(a, in.Target)
	if err != nil {
		return nil, nil, toolErr(err, "")
	}
	var prompt *regexp.Regexp
	if in.Prompt != "" {
		if prompt, err = regexp.Compile(in.Prompt); err != nil {
			return nil, nil, toolErr(err, "")
		}
	}
	res, err := tg.Exec(ctx, a, in.Console, in.Cmd, prompt, target.ClampWait(in.TimeoutMS), in.Interrupt)
	if err != nil {
		if res.Warning != "" {
			err = fmt.Errorf("%w (warning: %s)", err, res.Warning)
		}
		return nil, nil, toolErr(err, res.Output)
	}
	head := fmt.Sprintf("prompt %q, next=%d", res.Prompt, res.Next)
	if res.Truncated {
		head += " (output truncated at the front)"
	}
	if res.Warning != "" {
		head += "\nwarning: " + res.Warning
	}
	return text(head + "\n---\n" + res.Output), nil, nil
}

type breakIn struct {
	where
	MS int `json:"ms,omitempty" jsonschema:"break length in milliseconds (default 250, max 5000)"`
}

func (t *tools) breakLine(ctx context.Context, req *mcp.CallToolRequest, in breakIn) (*mcp.CallToolResult, any, error) {
	who, err := principalFrom(req)
	if err != nil {
		return nil, nil, err
	}
	a := who.Actor
	tg, err := t.lookup(a, in.Target)
	if err != nil {
		return nil, nil, toolErr(err, "")
	}
	if err := tg.Break(ctx, a, in.Console, time.Duration(in.MS)*time.Millisecond); err != nil {
		return nil, nil, toolErr(err, "")
	}
	return text("break sent"), nil, nil
}

type linesIn struct {
	where
	DTR *bool `json:"dtr,omitempty" jsonschema:"set DTR on or off; omit to leave unchanged"`
	RTS *bool `json:"rts,omitempty" jsonschema:"set RTS on or off; omit to leave unchanged"`
}

func (t *tools) setLines(ctx context.Context, req *mcp.CallToolRequest, in linesIn) (*mcp.CallToolResult, any, error) {
	who, err := principalFrom(req)
	if err != nil {
		return nil, nil, err
	}
	a := who.Actor
	tg, err := t.lookup(a, in.Target)
	if err != nil {
		return nil, nil, toolErr(err, "")
	}
	if in.DTR == nil && in.RTS == nil {
		return nil, nil, toolErr(errors.New("give dtr and/or rts"), "")
	}
	if err := tg.SetLines(ctx, a, in.Console, in.DTR, in.RTS); err != nil {
		return nil, nil, toolErr(err, "")
	}
	return text("lines set"), nil, nil
}

type configIn struct {
	where
	Baud int `json:"baud" jsonschema:"new baud rate, for example 115200"`
}

func (t *tools) config(ctx context.Context, req *mcp.CallToolRequest, in configIn) (*mcp.CallToolResult, any, error) {
	who, err := principalFrom(req)
	if err != nil {
		return nil, nil, err
	}
	a := who.Actor
	tg, err := t.lookup(a, in.Target)
	if err != nil {
		return nil, nil, toolErr(err, "")
	}
	if err := tg.SetBaud(ctx, a, in.Console, in.Baud); err != nil {
		return nil, nil, toolErr(err, "")
	}
	return text(fmt.Sprintf("baud set to %d", in.Baud)), nil, nil
}

type logIn struct {
	Target     string   `json:"target,omitempty" jsonschema:"board name, or hub/board for a board of another hub; may be omitted when this hub has only one board"`
	Console    string   `json:"console,omitempty" jsonschema:"only this console; left out, all of them"`
	Day        string   `json:"day,omitempty" jsonschema:"YYYY-MM-DD; defaults to today"`
	Since      string   `json:"since,omitempty" jsonschema:"start of a search: how long ago (90m, 8h, 2d), a time (14:05) or a day and time (2026-01-02 14:05), by the hub's clock; at most 31 days"`
	Until      string   `json:"until,omitempty" jsonschema:"end of a search, written like since (default now)"`
	Pattern    string   `json:"pattern,omitempty" jsonschema:"regular expression; return only the output lines it matches"`
	Count      bool     `json:"count,omitempty" jsonschema:"count the matching lines instead of listing them: for each console and each text of the pattern's first group, how many, the first and the last time"`
	With       []string `json:"with,omitempty" jsonschema:"more boards of the same hub, each board or board:console, merged with target by time"`
	Limit      int      `json:"limit,omitempty" jsonschema:"return only the last N entries (default 200)"`
	MaxBytes   int      `json:"max_bytes,omitempty" jsonschema:"maximum bytes to return, newest kept (default 16384, max 262144)"`
	SkipOutput bool     `json:"skip_output,omitempty" jsonschema:"leave out received output, to see keys sent, control changes and port events"`
}

// logText formats session log entries, newest last, in at most max bytes:
// one received entry can hold minutes of output, so the number of entries
// does not bound the reply. What does not fit is the oldest, and the reply
// says so.
func logText(entries []audit.Entry, max int) string {
	lines := make([]string, len(entries))
	for i, e := range entries {
		data := e.Data
		if e.Kind == "rx" {
			data = stream.StripANSI([]byte(data))
		} else if e.Kind == "tx" {
			data = target.Printable([]byte(data), 200)
		}
		lines[i] = fmt.Sprintf("%s %-11s %-14s %s\n", e.Time.Format("15:04:05.000"), e.Kind, e.Actor, strings.TrimRight(data, "\n"))
	}
	size, first := 0, len(lines)
	for first > 0 && size+len(lines[first-1]) <= max {
		first--
		size += len(lines[first])
	}
	body := strings.Join(lines[first:], "")
	if first == 0 {
		return body
	}
	if first == len(lines) {
		// The newest entry alone is too long: keep its end.
		last := lines[len(lines)-1]
		body = last[len(last)-max:]
		if i := strings.IndexByte(body, '\n'); i >= 0 && i < len(body)-1 {
			body = body[i+1:]
		}
		return fmt.Sprintf("(%d earlier entries and the start of this one left out; pass skip_output, a smaller limit or a larger max_bytes)\n%s", first-1, body)
	}
	return fmt.Sprintf("(%d earlier entries left out; pass skip_output, a smaller limit or a larger max_bytes)\n%s", first, body)
}

func (t *tools) getLog(ctx context.Context, req *mcp.CallToolRequest, in logIn) (*mcp.CallToolResult, any, error) {
	who, err := principalFrom(req)
	if err != nil {
		return nil, nil, err
	}
	a := who.Actor
	tg, err := t.lookup(a, in.Target)
	if err != nil {
		return nil, nil, toolErr(err, "")
	}
	var l *audit.Log
	if t.opts.LogFor != nil {
		l = t.opts.LogFor(tg.Name)
	}
	if l == nil {
		return text("no session log for this target"), nil, nil
	}
	if in.Since != "" || in.Until != "" || in.Pattern != "" || in.Count || len(in.With) > 0 {
		return t.searchLog(ctx, a, tg, in)
	}
	q := audit.Query{Day: in.Day, Console: in.Console, Limit: in.Limit}
	if in.SkipOutput {
		q.Allow = func(e audit.Entry) bool { return e.Kind != "rx" }
	}
	entries, err := api.ReadLog(l, tg, a, q)
	if err != nil {
		return nil, nil, toolErr(err, "")
	}
	if len(entries) == 0 {
		return text(logWarning(l) + "no entries"), nil, nil
	}
	return text(logWarning(l) + logText(entries, logBytes(in.MaxBytes))), nil, nil
}

// logBytes is how large a log reply may be when asked for max bytes.
func logBytes(max int) int {
	if max <= 0 {
		return 16384
	}
	return min(max, 262144)
}

// logWarning is a line for the top of a reply when l is not being written:
// without it, missing entries pass for a silent board.
func logWarning(l *audit.Log) string {
	if err := l.Err(); err != nil {
		return fmt.Sprintf("warning: the session log is not being written, so entries are missing: %v\n", err)
	}
	return ""
}
