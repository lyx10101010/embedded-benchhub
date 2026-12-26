// Package client talks to a running benchhub over its REST API and
// WebSocket. It is what the benchhub command's client subcommands use; it
// holds no logic of its own, so the rules stay those of the server.
package client

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/coder/websocket"
)

// Client is a connection to one benchhub.
type Client struct {
	// URL is the server's address, for example http://localhost:7300.
	URL string
	// Token is a session (from Login), personal or share-link token.
	// Without one the server refuses every request but Login.
	Token string
	// HTTP is the client used for requests (default: one without proxies,
	// because a bench is on the local network).
	HTTP *http.Client
}

// Error is an error reply from the server.
type Error struct {
	Status  int
	Code    string
	Message string
	// Partial is the output seen before a timeout.
	Partial string
}

func (e *Error) Error() string { return e.Message }

// Actor is who an operation is done as.
type Actor struct {
	Kind string `json:"kind"`
	Name string `json:"name"`
	// Origin is the hub a user of another hub signed in to; empty for
	// the server's own users.
	Origin string `json:"origin,omitempty"`
}

// Control says who may type. State is free, human or agent when nobody or
// one actor holds the whole board, and partial when anything else is held.
// Holder and Since are set only for a whole-board holder; Consoles says
// who holds each console.
type Control struct {
	State    string           `json:"state"`
	Holder   *Actor           `json:"holder,omitempty"`
	Since    time.Time        `json:"since,omitzero"`
	Consoles []ConsoleControl `json:"consoles,omitempty"`
}

// ConsoleControl is who controls one console. State is free, human or
// agent; Holder is empty when it is free or the server hides it.
type ConsoleControl struct {
	Name   string    `json:"name"`
	State  string    `json:"state"`
	Holder *Actor    `json:"holder,omitempty"`
	Since  time.Time `json:"since,omitzero"`
}

// Console is the status of one console.
type Console struct {
	Name      string `json:"name"`
	Connected bool   `json:"connected"`
	Driver    string `json:"driver,omitempty"`
	Port      string `json:"port,omitempty"`
	Baud      int    `json:"baud,omitempty"`
	LastError string `json:"last_error,omitempty"`
	// Transfer is the file transfer running on the console, if any.
	Transfer *Transfer `json:"transfer,omitempty"`
}

// Transfer is the progress of a file transfer.
type Transfer struct {
	Name     string `json:"name"`
	Protocol string `json:"protocol"`
	Sent     int64  `json:"sent"`
	Total    int64  `json:"total"`
}

// SendResult says how a file transfer went.
type SendResult struct {
	Bytes   int64   `json:"bytes"`
	Seconds float64 `json:"seconds"`
	// Next is the console offset after the transfer.
	Next int64 `json:"next"`
}

// Power is the state of a device's power switch.
type Power struct {
	Driver string `json:"driver"`
	Where  string `json:"where,omitempty"`
	// State is on, off or unknown.
	State     string `json:"state"`
	LastError string `json:"last_error,omitempty"`
}

// Target is the status of one device.
type Target struct {
	Name        string    `json:"name"`
	Description string    `json:"description,omitempty"`
	Connected   bool      `json:"connected"`
	Control     Control   `json:"control"`
	Consoles    []Console `json:"consoles"`
	Power       *Power    `json:"power,omitempty"`
	// Hub is the hub the device is on, for a device of another hub that
	// the server reaches over its mesh; empty for the server's own.
	Hub string `json:"hub,omitempty"`
	// Path lists the hubs a request passes to reach Hub, ending with it.
	Path []string `json:"path,omitempty"`
}

// ReadResult is a slice of console output.
type ReadResult struct {
	Data string `json:"data"`
	From int64  `json:"from"`
	Next int64  `json:"next"`
	Lost int64  `json:"lost,omitempty"`
	More bool   `json:"more,omitempty"`
}

// ExecResult is the output of one command.
type ExecResult struct {
	Output    string `json:"output"`
	Prompt    string `json:"prompt"`
	Next      int64  `json:"next"`
	Truncated bool   `json:"truncated,omitempty"`
	Warning   string `json:"warning,omitempty"`
}

func (c *Client) http() *http.Client {
	if c.HTTP != nil {
		return c.HTTP
	}
	return &http.Client{Transport: &http.Transport{Proxy: nil}}
}

func (c *Client) authorize(h http.Header) {
	if c.Token != "" {
		h.Set("Authorization", "Bearer "+c.Token)
	}
}

// do sends one request and decodes the JSON reply into out, which may be nil.
func (c *Client) do(ctx context.Context, method, path string, body, out any) error {
	var rd io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return err
		}
		rd = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, strings.TrimRight(c.URL, "/")+path, rd)
	if err != nil {
		return err
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	c.authorize(req.Header)
	resp, err := c.http().Do(req)
	if err != nil {
		return fmt.Errorf("cannot reach benchhub at %s: %w", c.URL, err)
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(resp.Body)
	if err != nil {
		return err
	}
	if resp.StatusCode >= 300 {
		return errorFrom(resp, data)
	}
	if out == nil {
		return nil
	}
	return json.Unmarshal(data, out)
}

// errorFrom is the error a reply that is not a success stands for.
func errorFrom(resp *http.Response, data []byte) *Error {
	e := &Error{Status: resp.StatusCode}
	var eb struct {
		Error   string `json:"error"`
		Code    string `json:"code"`
		Partial string `json:"partial"`
	}
	if json.Unmarshal(data, &eb) == nil && eb.Error != "" {
		e.Message, e.Code, e.Partial = eb.Error, eb.Code, eb.Partial
	} else {
		e.Message = strings.TrimSpace(string(data))
	}
	if e.Message == "" {
		e.Message = resp.Status
	}
	return e
}

// Login signs in with the hub owner's password and returns the session
// secret to use as Token, and the owner's name. The server counts a wrong
// password against the caller's address, like a login in the browser.
func (c *Client) Login(ctx context.Context, password string) (token, name string, err error) {
	var out struct {
		Token string `json:"token"`
		Actor struct {
			Name string `json:"name"`
		} `json:"actor"`
	}
	body := map[string]string{"password": password}
	if err := c.do(ctx, "POST", "/api/v1/login", body, &out); err != nil {
		return "", "", err
	}
	if out.Token == "" {
		return "", "", errors.New("the server signed in but gave no session")
	}
	return out.Token, out.Actor.Name, nil
}

// Logout ends the session that Token is. A personal token is not
// revoked by it.
func (c *Client) Logout(ctx context.Context) error {
	return c.do(ctx, "POST", "/api/v1/logout", nil, nil)
}

func consolePath(target, console string) string {
	return "/api/v1/targets/" + url.PathEscape(target) + "/consoles/" + url.PathEscape(console)
}

// Targets lists the devices.
func (c *Client) Targets(ctx context.Context) ([]Target, error) {
	return c.TargetsWhere(ctx, Filter{})
}

// Filter narrows a list of devices. Hubs whose devices it leaves out are
// not asked.
type Filter struct {
	// Match keeps the devices whose name or description contains it,
	// ignoring case.
	Match string
	// Hub keeps the devices of that hub.
	Hub string
	// Local keeps the server's own devices.
	Local bool
	// Connected keeps the devices whose ports are open.
	Connected bool
}

// TargetsWhere lists the devices that pass f.
func (c *Client) TargetsWhere(ctx context.Context, f Filter) ([]Target, error) {
	q := url.Values{}
	if f.Match != "" {
		q.Set("match", f.Match)
	}
	if f.Hub != "" {
		q.Set("hub", f.Hub)
	}
	if f.Local {
		q.Set("local", "1")
	}
	if f.Connected {
		q.Set("connected", "1")
	}
	path := "/api/v1/targets"
	if len(q) > 0 {
		path += "?" + q.Encode()
	}
	var out []Target
	return out, c.do(ctx, "GET", path, nil, &out)
}

// Target returns the status of one device.
func (c *Client) Target(ctx context.Context, name string) (Target, error) {
	var out Target
	return out, c.do(ctx, "GET", "/api/v1/targets/"+url.PathEscape(name), nil, &out)
}

// Console returns the name of the console to use: console itself, or the
// device's first console when it is empty.
func (c *Client) Console(ctx context.Context, target, console string) (string, error) {
	if console != "" {
		return console, nil
	}
	t, err := c.Target(ctx, target)
	if err != nil {
		return "", err
	}
	if len(t.Consoles) == 0 {
		return "", fmt.Errorf("device %s has no console", target)
	}
	return t.Consoles[0].Name, nil
}

// Read returns the newest output of a console: at most maxBytes of it (0
// for the server's default), after waiting up to wait for something new.
func (c *Client) Read(ctx context.Context, target, console string, maxBytes int, wait time.Duration) (ReadResult, error) {
	q := url.Values{}
	if maxBytes > 0 {
		q.Set("max_bytes", strconv.Itoa(maxBytes))
	}
	if wait > 0 {
		q.Set("wait_ms", strconv.FormatInt(wait.Milliseconds(), 10))
	}
	var out ReadResult
	return out, c.do(ctx, "GET", consolePath(target, console)+"/read?"+q.Encode(), nil, &out)
}

// Exec runs one command and waits for the prompt. prompt may be empty to
// use the console's configured one. On a timeout the error is an *Error
// with the output so far in Partial.
func (c *Client) Exec(ctx context.Context, target, console, cmd, prompt string, timeout time.Duration, interrupt bool) (ExecResult, error) {
	body := map[string]any{"cmd": cmd, "interrupt": interrupt}
	if prompt != "" {
		body["prompt"] = prompt
	}
	if timeout > 0 {
		body["timeout_ms"] = timeout.Milliseconds()
	}
	var out ExecResult
	return out, c.do(ctx, "POST", consolePath(target, console)+"/exec", body, &out)
}

// Connect opens the ports of a device. With takeOver, a device that uses
// the same port is disconnected first.
func (c *Client) Connect(ctx context.Context, target string, takeOver bool) (Target, error) {
	var out Target
	return out, c.do(ctx, "POST", "/api/v1/targets/"+url.PathEscape(target)+"/connect", map[string]any{"take_over": takeOver}, &out)
}

// Disconnect closes the ports of a device.
func (c *Client) Disconnect(ctx context.Context, target string) (Target, error) {
	var out Target
	return out, c.do(ctx, "POST", "/api/v1/targets/"+url.PathEscape(target)+"/disconnect", nil, &out)
}

// Acquire takes control of the named consoles of a device, or of the
// whole board when none is named.
func (c *Client) Acquire(ctx context.Context, target string, consoles ...string) (Control, error) {
	var out Control
	return out, c.do(ctx, "POST", "/api/v1/targets/"+url.PathEscape(target)+"/control/acquire", consolesBody(consoles), &out)
}

// Release gives control of the named consoles of a device back, or
// everything held on the board when none is named.
func (c *Client) Release(ctx context.Context, target string, consoles ...string) (Control, error) {
	var out Control
	return out, c.do(ctx, "POST", "/api/v1/targets/"+url.PathEscape(target)+"/control/release", consolesBody(consoles), &out)
}

// consolesBody is the body of acquire and release: none for the whole
// board, which is what the server takes a missing body to mean.
func consolesBody(consoles []string) any {
	if len(consoles) == 0 {
		return nil
	}
	return map[string][]string{"consoles": consoles}
}

// Power does op on a device's power switch: "status", "on", "off" or
// "cycle". off is how long a cycle keeps the device off; zero uses the
// device's setting.
func (c *Client) Power(ctx context.Context, target, op string, off time.Duration) (Power, error) {
	var out Power
	path := "/api/v1/targets/" + url.PathEscape(target) + "/power"
	switch op {
	case "status":
		return out, c.do(ctx, "GET", path, nil, &out)
	case "on", "off":
		return out, c.do(ctx, "POST", path+"/"+op, nil, &out)
	case "cycle":
		return out, c.do(ctx, "POST", path+"/cycle", map[string]any{"off_ms": off.Milliseconds()}, &out)
	}
	return out, fmt.Errorf("unknown power operation %q: use on, off, cycle or status", op)
}

// BLEAdvert is a Bluetooth LE device heard in a scan.
type BLEAdvert struct {
	Address  string   `json:"address"`
	Name     string   `json:"name,omitempty"`
	RSSI     int      `json:"rssi"`
	Services []string `json:"services,omitempty"`
}

// BLEScan listens for Bluetooth LE advertisements near the bench for
// seconds (the server's default when zero) and returns the devices heard,
// strongest first. A name or service UUID keeps only the devices whose
// name contains it or that advertise it.
func (c *Client) BLEScan(ctx context.Context, seconds int, name, service string) ([]BLEAdvert, error) {
	q := url.Values{}
	if seconds > 0 {
		q.Set("seconds", strconv.Itoa(seconds))
	}
	if name != "" {
		q.Set("name", name)
	}
	if service != "" {
		q.Set("service", service)
	}
	path := "/api/v1/ble/scan"
	if len(q) > 0 {
		path += "?" + q.Encode()
	}
	var out []BLEAdvert
	return out, c.do(ctx, "GET", path, nil, &out)
}

// Upload stores a file on the server for a later SendFile and returns its
// id.
func (c *Client) Upload(ctx context.Context, target, name string, r io.Reader) (string, error) {
	u := strings.TrimRight(c.URL, "/") + "/api/v1/targets/" + url.PathEscape(target) + "/files?name=" + url.QueryEscape(name)
	req, err := http.NewRequestWithContext(ctx, "POST", u, r)
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/octet-stream")
	c.authorize(req.Header)
	resp, err := c.http().Do(req)
	if err != nil {
		return "", fmt.Errorf("cannot reach benchhub at %s: %w", c.URL, err)
	}
	defer resp.Body.Close()
	data, _ := io.ReadAll(resp.Body)
	var out struct {
		ID    string `json:"id"`
		Error string `json:"error"`
		Code  string `json:"code"`
	}
	_ = json.Unmarshal(data, &out)
	if resp.StatusCode >= 300 {
		msg := out.Error
		if msg == "" {
			msg = resp.Status
		}
		return "", &Error{Status: resp.StatusCode, Code: out.Code, Message: msg}
	}
	return out.ID, nil
}

// SendFile sends an uploaded file to the device over a console with
// "kermit" or "ymodem". command, if not empty, is typed first to start the
// device's receiver. The call returns when the transfer is over.
func (c *Client) SendFile(ctx context.Context, target, console, protocol, fileID, command string) (SendResult, error) {
	var out SendResult
	body := map[string]any{"protocol": protocol, "file_id": fileID}
	if command != "" {
		body["command"] = command
	}
	return out, c.do(ctx, "POST", consolePath(target, console)+"/send", body, &out)
}

// FileResult says what was copied to or from a board.
type FileResult struct {
	Path  string `json:"path"`
	Bytes int64  `json:"bytes"`
	MD5   string `json:"md5"`
	// Checked is how the board's copy of a written file was checked:
	// "md5", or "size" on a board without md5sum.
	Checked string  `json:"checked,omitempty"`
	Seconds float64 `json:"seconds"`
}

// SSHConsole returns the name of the console to copy files over: console
// itself, or the device's first SSH console when it is empty.
func (c *Client) SSHConsole(ctx context.Context, target, console string) (string, error) {
	if console != "" {
		return console, nil
	}
	t, err := c.Target(ctx, target)
	if err != nil {
		return "", err
	}
	for _, con := range t.Consoles {
		if con.Driver == "ssh" {
			return con.Name, nil
		}
	}
	return "", fmt.Errorf("device %s has no SSH console: files are copied over SSH consoles only", target)
}

// PutFile writes an uploaded file at path on the board, over an SSH
// console. mode is octal, like "755"; empty keeps the mode of the file it
// replaces.
func (c *Client) PutFile(ctx context.Context, target, console, fileID, path, mode string) (FileResult, error) {
	var out FileResult
	body := map[string]any{"file_id": fileID, "path": path}
	if mode != "" {
		body["mode"] = mode
	}
	return out, c.do(ctx, "POST", consolePath(target, console)+"/put", body, &out)
}

// GetFile copies the file at path on the board to w, over an SSH console.
func (c *Client) GetFile(ctx context.Context, target, console, path string, w io.Writer) (FileResult, error) {
	b, _ := json.Marshal(map[string]any{"path": path})
	req, err := http.NewRequestWithContext(ctx, "POST", strings.TrimRight(c.URL, "/")+consolePath(target, console)+"/get", bytes.NewReader(b))
	if err != nil {
		return FileResult{}, err
	}
	req.Header.Set("Content-Type", "application/json")
	c.authorize(req.Header)
	resp, err := c.http().Do(req)
	if err != nil {
		return FileResult{}, fmt.Errorf("cannot reach benchhub at %s: %w", c.URL, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 {
		data, _ := io.ReadAll(resp.Body)
		return FileResult{}, errorFrom(resp, data)
	}
	n, err := io.Copy(w, resp.Body)
	if err != nil {
		return FileResult{}, err
	}
	if resp.ContentLength >= 0 && n != resp.ContentLength {
		return FileResult{}, fmt.Errorf("got %d of %d bytes", n, resp.ContentLength)
	}
	return FileResult{Path: path, Bytes: n, MD5: resp.Header.Get("Benchhub-Md5")}, nil
}

// FlashFile is one uploaded file of a serial flash and its flash offset,
// such as "0x10000".
type FlashFile struct {
	FileID  string `json:"file_id"`
	Address string `json:"address"`
}

// FlashResult says how a serial flash went.
type FlashResult struct {
	// Log is what the flashing tool printed.
	Log       string `json:"log"`
	Reset     bool   `json:"reset"`
	ResetNote string `json:"reset_note,omitempty"`
	// Next is the console offset where the new firmware's output starts.
	Next int64 `json:"next"`
}

// SerialFlash programs the chip behind a serial console with the
// console's flashing tool, from files uploaded with Upload.
func (c *Client) SerialFlash(ctx context.Context, target, console string, files []FlashFile, eraseAll bool) (FlashResult, error) {
	var out FlashResult
	body := map[string]any{"files": files, "erase_all": eraseAll}
	return out, c.do(ctx, "POST", consolePath(target, console)+"/flash", body, &out)
}

// Session is a live connection to one console: output arrives as it is
// printed, and keys can be sent.
type Session struct {
	conn *websocket.Conn
}

// Message is a notice from the server during a session.
type Message struct {
	Type    string   `json:"type"`
	Control *Control `json:"control,omitempty"`
	Error   string   `json:"error,omitempty"`
	Code    string   `json:"code,omitempty"`
	Lost    int64    `json:"lost,omitempty"`
}

// Attach opens a session on a console. It starts with the recent history.
func (c *Client) Attach(ctx context.Context, target, console string) (*Session, error) {
	var ticket struct {
		Ticket string `json:"ticket"`
	}
	if err := c.do(ctx, "POST", "/api/v1/ws-ticket", nil, &ticket); err != nil {
		return nil, err
	}
	u, err := url.Parse(strings.TrimRight(c.URL, "/"))
	if err != nil {
		return nil, err
	}
	// Set the escaped path with the plain one: a board of another hub
	// ("hub/board") must stay one segment, escaped once, as in c.do.
	raw := u.EscapedPath() + "/ws/targets/" + url.PathEscape(target) + "/consoles/" + url.PathEscape(console)
	if u.Path, err = url.PathUnescape(raw); err != nil {
		return nil, err
	}
	u.RawPath = raw
	u.RawQuery = url.Values{"ticket": {ticket.Ticket}}.Encode()
	conn, resp, err := websocket.Dial(ctx, u.String(), &websocket.DialOptions{HTTPClient: c.http()})
	if err != nil {
		if resp != nil && resp.StatusCode == http.StatusNotFound {
			return nil, fmt.Errorf("no console %s on device %s", console, target)
		}
		return nil, err
	}
	conn.SetReadLimit(4 << 20)
	return &Session{conn: conn}, nil
}

// Next returns the next thing the server sent: console output, or a
// message. Exactly one of the two is set.
func (s *Session) Next(ctx context.Context) ([]byte, *Message, error) {
	typ, data, err := s.conn.Read(ctx)
	if err != nil {
		return nil, nil, err
	}
	if typ == websocket.MessageBinary {
		return data, nil, nil
	}
	var m Message
	if err := json.Unmarshal(data, &m); err != nil {
		return nil, nil, err
	}
	return nil, &m, nil
}

func (s *Session) send(ctx context.Context, m map[string]any) error {
	b, _ := json.Marshal(m)
	return s.conn.Write(ctx, websocket.MessageText, b)
}

// Input types data on the console. The server takes control for a person
// who types while the device is free, as it does in the browser.
func (s *Session) Input(ctx context.Context, data []byte) error {
	return s.send(ctx, map[string]any{"type": "input", "data": string(data)})
}

// Size tells the size of the terminal the session is shown in, which an SSH
// console takes on. An older server ignores it.
func (s *Session) Size(ctx context.Context, cols, rows int) error {
	return s.send(ctx, map[string]any{"type": "size", "cols": cols, "rows": rows})
}

// scope is the WebSocket scope of an operation on this session's console
// or on the whole board.
func scope(wholeBoard bool) string {
	if wholeBoard {
		return "board"
	}
	return "console"
}

// Take asks for control of this session's console, or of the whole board.
func (s *Session) Take(ctx context.Context, wholeBoard bool) error {
	return s.send(ctx, map[string]any{"type": "take", "scope": scope(wholeBoard)})
}

// Release gives control of this session's console back, or everything the
// user holds on the board.
func (s *Session) Release(ctx context.Context, wholeBoard bool) error {
	return s.send(ctx, map[string]any{"type": "release", "scope": scope(wholeBoard)})
}

// Break sends a serial break.
func (s *Session) Break(ctx context.Context) error {
	return s.send(ctx, map[string]any{"type": "break", "ms": 250})
}

// Close ends the session.
func (s *Session) Close() { _ = s.conn.Close(websocket.StatusNormalClosure, "") }

// IsClosed tells whether err only says that the session ended.
func IsClosed(err error) bool {
	return errors.Is(err, context.Canceled) || websocket.CloseStatus(err) != -1 || errors.Is(err, io.EOF)
}
