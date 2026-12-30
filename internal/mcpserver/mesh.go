package mcpserver

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/lyx10101010/embedded-benchhub/internal/api"
	"github.com/lyx10101010/embedded-benchhub/internal/auth"
	"github.com/lyx10101010/embedded-benchhub/internal/target"
)

// ForwardProtocol is the MCP protocol version of the tool calls one hub
// forwards to another. It has no handshake, so a forwarded call is one
// HTTP round trip.
const ForwardProtocol = "2026-07-28"

// meshInstructions end the instructions of a hub in a mesh: the spec's
// paragraph, verbatim.
const meshInstructions = `

Boards of other hubs are named hub/board. Use the name exactly as
list_targets shows it. Their owners decide what you may do there; the
rules are the same. If a call fails with "mesh_unreachable", the link
to that hub is down: wait and retry, do not look for the board
elsewhere.`

// maxForwardReply is the largest answer to a forwarded call the edge
// reads: far more than any tool prints (a console read is at most
// 256 KiB).
const maxForwardReply = 16 << 20

// toolGroup is the group of each tool that has one; the basic tools have
// none.
var toolGroup = func() map[string]string {
	m := map[string]string{}
	for g, names := range GroupTools {
		for _, n := range names {
			m[n] = g
		}
	}
	return m
}()

// basicBoardTools are the basic tools that take a target.
var basicBoardTools = []string{"status", "acquire_control", "release_control", "connect", "disconnect",
	"console_read", "console_write", "console_expect", "console_expect_send", "console_exec"}

// boardTool says whether tool is one this hub knows to take a target, so
// a call of it may be routed by the target's hub. Any other call, a tool
// without a target or one this hub does not know, is answered here: a
// newer hub's tools never pass by this hub's switches.
func boardTool(tool string) bool {
	_, grouped := toolGroup[tool]
	return grouped || slices.Contains(basicBoardTools, tool)
}

// self is this hub's name in the mesh: the edge's from Remote, the
// owner's from Hub; "" when it is in none.
func (t *tools) self() string {
	switch {
	case t.opts.Remote != nil:
		return t.opts.Remote.Self()
	case t.opts.Hub != nil:
		return t.opts.Hub()
	}
	return ""
}

// qualify is name as users of other hubs address it, on the owner's side
// of the mesh: hub/name. Elsewhere it is name.
func (t *tools) qualify(name string) string {
	if t.opts.Hub != nil && name != "" {
		if hub := t.opts.Hub(); hub != "" {
			return hub + "/" + name
		}
	}
	return name
}

// qualifyInUse names the device that has a port hub/device over the mesh,
// as a user of another hub addresses it.
func (t *tools) qualifyInUse(err error) error {
	var inUse *target.InUseError
	if errors.As(err, &inUse) && inUse.Device != "" {
		q := *inUse
		q.Device = t.qualify(q.Device)
		return &q
	}
	return err
}

// statusFor is tg's status as a sees it, with the name qualified and,
// for a user of another hub, without the GDB port.
func (t *tools) statusFor(a target.Actor, tg *target.Target) target.Status {
	st := tg.StatusFor(a)
	st.Name = t.qualify(st.Name)
	if t.opts.Hub != nil && st.Probe != nil && st.Probe.GDBPort != 0 {
		// The port is on this hub's PC: localhost:<port> on the
		// caller's may be one of their own boards.
		ps := *st.Probe
		ps.GDBPort = 0
		st.Probe = &ps
	}
	return st
}

// unknownTarget is a board that does not exist here or is hidden from
// the caller, named as the caller named it. Unlike the registry's error
// it lists no other boards: a user of another hub learns of this hub's
// boards only from list_targets.
type unknownTarget struct{ name string }

func (e unknownTarget) Error() string { return fmt.Sprintf("unknown target %q", e.name) }

func (e unknownTarget) Unwrap() error { return target.ErrUnknown }

// errorResult is a tool error with its code, as the agent reads every
// tool error: "[code] message".
func errorResult(code, msg string) *mcp.CallToolResult {
	return &mcp.CallToolResult{IsError: true, Content: []mcp.Content{&mcp.TextContent{Text: "[" + code + "] " + msg}}}
}

// toolErrResult is toolErr's error as a result.
func toolErrResult(err error) *mcp.CallToolResult {
	return &mcp.CallToolResult{IsError: true, Content: []mcp.Content{&mcp.TextContent{Text: toolErr(err, "").Error()}}}
}

// forward routes tool calls by the hub in their target argument. A
// board of another hub (hub/board) is used through the hub that owns it:
// the call goes there, and its result comes back as the owner gave it.
// This hub's own name as the prefix means its own board, which the call
// then names bare. Only the raw arguments are looked at, so every tool,
// including future ones, is forwarded the same way.
func (t *tools) forward(next mcp.MethodHandler) mcp.MethodHandler {
	return func(ctx context.Context, method string, req mcp.Request) (mcp.Result, error) {
		if method != "tools/call" {
			return next(ctx, method, req)
		}
		call, ok := req.(*mcp.CallToolRequest)
		if !ok || call.Params == nil || !boardTool(call.Params.Name) {
			return next(ctx, method, req)
		}
		self := t.self()
		if self == "" {
			return next(ctx, method, req)
		}
		args, name, ok := targetArg(call.Params.Arguments)
		if !ok {
			return next(ctx, method, req)
		}
		hub, board, ok := api.SplitName(name, self)
		switch {
		case !ok:
			return errorResult("not_found", fmt.Sprintf("unknown target %q", name)), nil
		case hub == "":
			if board != name {
				raw, err := withTarget(args, board)
				if err != nil {
					return toolErrResult(err), nil
				}
				call.Params.Arguments = raw
			}
			return next(ctx, method, req)
		case t.opts.Remote == nil:
			// The owner's side does not send calls on.
			return errorResult("not_found", fmt.Sprintf("unknown target %q", name)), nil
		}
		tool := call.Params.Name
		group := toolGroup[tool]
		if group == GroupBLE {
			return errorResult("bad_request", "Bluetooth is that of the hub you are connected to"), nil
		}
		if group != "" {
			on := Groups
			if t.opts.Groups != nil {
				on = t.opts.Groups()
			}
			if !slices.Contains(on, group) {
				return errorResult("tool_off", fmt.Sprintf("the %s tools are turned off for agents on this hub", group)), nil
			}
			// A hub that is not listed, or in conflict, is refused by
			// Transport below.
			for _, h := range t.opts.Remote.Hubs() {
				if h.Name == hub && !h.Conflict && !slices.Contains(h.Groups, group) {
					return errorResult("tool_off", fmt.Sprintf("%s does not offer the %s tools to agents: they are turned off there, or its benchhub is too old and needs an update", hub, group)), nil
				}
			}
		}
		who, err := principalFrom(call)
		if err != nil {
			return nil, err
		}
		if err := withArg(args, hub, self, name); err != nil {
			return toolErrResult(err), nil
		}
		raw, err := withTarget(args, board)
		if err != nil {
			return toolErrResult(err), nil
		}
		res := t.send(ctx, who, hub, tool, raw)
		// An older hub refuses an argument it does not know, so nothing ran
		// there.
		switch {
		case refusedArg(res, args, "core"):
			return errorResult("no_such_core", hub+" does not support cores; update it"), nil
		case tool == "get_log" && refusedArg(res, args, "since", "until", "pattern", "count", "with"):
			return errorResult("unsupported", hub+" cannot search its log yet; update it, or read a day at a time with day and limit"), nil
		case tool == "watch" && errorHas(res, `unknown tool "watch"`):
			return errorResult("unsupported", hub+" has no watch yet; update it, or look at the board's output now and then"), nil
		}
		return res, nil
	}
}

// errorHas tells whether res is an error with s in its text.
func errorHas(res *mcp.CallToolResult, s string) bool {
	return res != nil && res.IsError && slices.ContainsFunc(res.Content, func(c mcp.Content) bool {
		tc, ok := c.(*mcp.TextContent)
		return ok && strings.Contains(tc.Text, s)
	})
}

// refusedArg tells whether a hub refused a call for one of names, which
// args has, as one from before that argument does.
func refusedArg(res *mcp.CallToolResult, args map[string]json.RawMessage, names ...string) bool {
	return errorHas(res, "additional properties") && slices.ContainsFunc(names, func(name string) bool {
		_, given := args[name]
		return given && errorHas(res, `"`+name+`"`)
	})
}

// targetArg finds the target argument in a call's raw arguments: the
// arguments as an object, and the target's value. ok is false when there
// is no target given as a string; the tool then deals with it.
func targetArg(raw json.RawMessage) (args map[string]json.RawMessage, name string, ok bool) {
	if len(raw) == 0 || json.Unmarshal(raw, &args) != nil || args == nil {
		return nil, "", false
	}
	v, found := args["target"]
	if !found || json.Unmarshal(v, &name) != nil {
		return nil, "", false
	}
	return args, name, true
}

// withTarget is args with target set to board, encoded.
func withTarget(args map[string]json.RawMessage, board string) (json.RawMessage, error) {
	b, err := json.Marshal(board)
	if err != nil {
		return nil, err
	}
	args["target"] = b
	return json.Marshal(args)
}

// send makes the tool call at hub as who, and returns the owner's result.
// Every failure is an error result, never a protocol error, so the agent
// reads it like any tool error.
func (t *tools) send(ctx context.Context, who auth.Principal, hub, tool string, args json.RawMessage) *mcp.CallToolResult {
	rt, err := t.opts.Remote.Transport(who, hub)
	if err != nil {
		return toolErrResult(err)
	}
	body, err := json.Marshal(map[string]any{
		"jsonrpc": "2.0",
		"id":      1,
		"method":  "tools/call",
		"params": map[string]any{
			"name":      tool,
			"arguments": args,
			"_meta": map[string]any{
				"io.modelcontextprotocol/protocolVersion":    ForwardProtocol,
				"io.modelcontextprotocol/clientInfo":         map[string]any{"name": "benchhub", "version": t.opts.Version},
				"io.modelcontextprotocol/clientCapabilities": map[string]any{},
			},
		},
	})
	if err != nil {
		return toolErrResult(err)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://"+hub+".mesh/mcp", bytes.NewReader(body))
	if err != nil {
		return toolErrResult(err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	req.Header.Set("Mcp-Protocol-Version", ForwardProtocol)
	req.Header.Set("Mcp-Method", "tools/call")
	req.Header.Set("Mcp-Name", tool)
	// lost is any failure on the way: a broken stream, a reset, a
	// timeout. A mesh error keeps its own code and text.
	lost := func(err error) *mcp.CallToolResult {
		var me interface{ MeshCode() string }
		switch {
		case ctx.Err() != nil:
			// The caller went away; nobody reads an answer.
			return toolErrResult(ctx.Err())
		case errors.As(err, &me):
			return toolErrResult(err)
		}
		return errorResult("mesh_unreachable", "link to "+hub+" lost")
	}
	resp, err := rt.RoundTrip(req)
	if err != nil {
		return lost(err)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxForwardReply))
	if err != nil {
		return lost(err)
	}
	var reply struct {
		Result *mcp.CallToolResult `json:"result"`
		Error  *struct {
			Message string `json:"message"`
		} `json:"error"`
	}
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		var eb api.ErrorBody
		if json.Unmarshal(raw, &eb) == nil && eb.Code != "" && eb.Error != "" {
			return errorResult(eb.Code, eb.Error)
		}
		// go-sdk answers a protocol error, such as a tool the owner does
		// not have, with a 4xx status and the JSON-RPC error.
		if json.Unmarshal(raw, &reply) == nil && reply.Error != nil {
			return errorResult("bad_request", fmt.Sprintf("%s: %s", hub, reply.Error.Message))
		}
		code := "mesh_unreachable"
		switch resp.StatusCode {
		case http.StatusNotFound:
			code = "not_found"
		case http.StatusUnauthorized, http.StatusForbidden:
			code = "forbidden"
		}
		return errorResult(code, fmt.Sprintf("%s answered %s", hub, resp.Status))
	}
	if strings.HasPrefix(resp.Header.Get("Content-Type"), "text/event-stream") {
		raw = lastEvent(raw)
	}
	switch err := json.Unmarshal(raw, &reply); {
	case err != nil, reply.Result == nil && reply.Error == nil:
		return errorResult("mesh_unreachable", fmt.Sprintf("%s sent an answer that is not one", hub))
	case reply.Error != nil:
		return errorResult("bad_request", fmt.Sprintf("%s: %s", hub, reply.Error.Message))
	}
	return reply.Result
}

// lastEvent is the data of the last server-sent event in a stream: the
// reply, after any notifications.
func lastEvent(stream []byte) []byte {
	var last []byte
	for _, line := range bytes.Split(stream, []byte("\n")) {
		if rest, ok := bytes.CutPrefix(line, []byte("data:")); ok {
			last = bytes.TrimSpace(rest)
		}
	}
	return last
}
