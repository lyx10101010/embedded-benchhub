package mcpserver

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"os"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/lyx10101010/embedded-benchhub/internal/target"
)

// filesInstructions extend Instructions for copying files to and from a
// Linux board.
const filesInstructions = `

Files on a Linux board (consoles with "driver": "ssh"):
- console_put_file writes a file on the board and console_get_file reads
  one, over the console's SSH connection but on a channel of their own:
  nothing is typed into the shell. Use them instead of pasting base64
  into the shell or serving the file for the board to wget. Like
  console_exec they need control of that console.
- Text (a config, a script) goes as "content"; a binary as
  content_base64 when small, or uploaded over HTTP first (POST
  /api/v1/targets/<target>/files?name=app with your token, body = file;
  it returns "id") and passed as file_id.
- A file that replaces another is written beside it and renamed over
  it: a running program can be replaced, and a copy that fails leaves the
  old file. It keeps the old file's mode unless you pass "mode" (755 for
  a new program).
- console_get_file returns up to max_bytes (64 KiB unless you raise it,
  1 MiB at most). Fetch larger files over HTTP: POST
  /api/v1/targets/<target>/consoles/<console>/get with {"path": ...}.`

// getFileMax caps what console_get_file returns in a tool result, which
// the agent reads whole.
const (
	getFileDefault = 64 << 10
	getFileMax     = 1 << 20
)

func (t *tools) registerFiles(s *mcp.Server) {
	mcp.AddTool(s, &mcp.Tool{Name: "console_put_file", Annotations: rw(),
		Description: "Write a file on a Linux board over its SSH console, beside the shell (nothing is typed). Needs control of the console. Give content (text), content_base64, or file_id from an HTTP upload."}, t.putFile)
	notDestructive := false
	mcp.AddTool(s, &mcp.Tool{Name: "console_get_file", Annotations: &mcp.ToolAnnotations{DestructiveHint: &notDestructive},
		Description: "Read a file of a Linux board over its SSH console, beside the shell (nothing is typed). Needs control of the console. Text comes back as text, anything else as base64."}, t.getFile)
}

// fileWhere addresses a file tool: the SSH console is found when left out.
type fileWhere struct {
	Target  string `json:"target,omitempty" jsonschema:"board name, or hub/board for a board of another hub; may be omitted when this hub has only one board"`
	Console string `json:"console,omitempty" jsonschema:"an SSH console; defaults to the board's first SSH console"`
}

type putFileIn struct {
	fileWhere
	Path          string `json:"path" jsonschema:"absolute path on the board, like /tmp/app"`
	Content       string `json:"content,omitempty" jsonschema:"the file as text"`
	ContentBase64 string `json:"content_base64,omitempty" jsonschema:"the file, base64-encoded (for small binaries)"`
	FileID        string `json:"file_id,omitempty" jsonschema:"id returned by the HTTP upload"`
	Mode          string `json:"mode,omitempty" jsonschema:"octal mode like 755; default: the mode of the file it replaces, or the board's default"`
}

func (t *tools) putFile(ctx context.Context, req *mcp.CallToolRequest, in putFileIn) (*mcp.CallToolResult, any, error) {
	who, err := principalFrom(req)
	if err != nil {
		return nil, nil, err
	}
	a := who.Actor
	tg, err := t.lookup(a, in.Target)
	if err != nil {
		return nil, nil, toolErr(err, "")
	}
	given := 0
	for _, s := range []string{in.Content, in.ContentBase64, in.FileID} {
		if s != "" {
			given++
		}
	}
	var data []byte
	switch {
	case given == 0:
		return nil, nil, badArgs("give the file as content (text), content_base64 or file_id")
	case given > 1:
		return nil, nil, badArgs("give one of content, content_base64 and file_id")
	case in.FileID != "":
		if t.opts.Uploads == nil {
			return nil, nil, badArgs("uploads are not available on this server")
		}
		f, err := t.opts.Uploads.Get(in.FileID)
		if err != nil {
			return nil, nil, toolErr(err, "")
		}
		if data, err = os.ReadFile(f.Path); err != nil {
			return nil, nil, toolErr(err, "")
		}
	case in.ContentBase64 != "":
		if data, err = base64.StdEncoding.DecodeString(strings.TrimSpace(in.ContentBase64)); err != nil {
			return nil, nil, badArgs("content_base64 is not valid base64: %v", err)
		}
	default:
		data = []byte(in.Content)
	}
	res, err := tg.PutFile(ctx, a, in.Console, target.PutFileOptions{Path: in.Path, Data: data, Mode: in.Mode})
	if err != nil {
		return nil, nil, toolErr(err, "")
	}
	checked := "the board's copy has the same md5"
	if res.Checked != "md5" {
		checked = "the board has no md5sum: its size was checked"
	}
	return text(fmt.Sprintf("wrote %s: %d bytes in %s, md5 %s; %s",
		res.Path, res.Bytes, time.Duration(res.Seconds*float64(time.Second)).Round(10*time.Millisecond), res.MD5, checked)), nil, nil
}

type getFileIn struct {
	fileWhere
	Path     string `json:"path" jsonschema:"absolute path on the board, like /etc/config/network"`
	MaxBytes int64  `json:"max_bytes,omitempty" jsonschema:"refuse a larger file (default 65536, at most 1048576)"`
}

func (t *tools) getFile(ctx context.Context, req *mcp.CallToolRequest, in getFileIn) (*mcp.CallToolResult, any, error) {
	who, err := principalFrom(req)
	if err != nil {
		return nil, nil, err
	}
	a := who.Actor
	tg, err := t.lookup(a, in.Target)
	if err != nil {
		return nil, nil, toolErr(err, "")
	}
	max := in.MaxBytes
	switch {
	case max < 0 || max > getFileMax:
		return nil, nil, badArgs("max_bytes is at most %d; fetch larger files over HTTP: POST /api/v1/targets/<target>/consoles/<console>/get", getFileMax)
	case max == 0:
		max = getFileDefault
	}
	data, res, err := tg.GetFile(ctx, a, in.Console, in.Path, max)
	if err != nil {
		if errors.Is(err, target.ErrFileTooLarge) {
			err = fmt.Errorf("%w; raise max_bytes (up to %d), or fetch it over HTTP: POST /api/v1/targets/<target>/consoles/<console>/get with {\"path\": %q} and your token", err, getFileMax, in.Path)
		}
		return nil, nil, toolErr(err, "")
	}
	head := fmt.Sprintf("%s: %d bytes, md5 %s", res.Path, res.Bytes, res.MD5)
	if utf8.Valid(data) && !bytes.ContainsRune(data, 0) {
		return text(head + "\n" + string(data)), nil, nil
	}
	return text(head + ", not text; base64:\n" + base64.StdEncoding.EncodeToString(data)), nil, nil
}
