package mcpserver

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"net/url"
	"strings"
	"unicode/utf8"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/lyx10101010/embedded-benchhub/internal/api"
	"github.com/lyx10101010/embedded-benchhub/internal/target"
)

// esptoolInstructions extend serialFlashInstructions with the tool that
// runs esptool and espefuse as the agent likes.
const esptoolInstructions = `
- The esptool tool runs Espressif's esptool or espefuse ("program") on
  that console's port with your own arguments ("args", what follows the
  program's name), for what serial_flash does not do: eFuses, encrypted
  writes (--encrypt-files, --no-stub, --force), reading the flash or the
  chip's security state. It needs the whole board, like serial_flash.
  benchhub puts --port first, and the device's --chip and (for esptool)
  --baud when your args give none: leave --port out.
- Files go by name alone, no paths: each run has a folder of its own.
  "files" puts uploaded files there under their names; files the program
  writes there (read_flash, dump) come back with a file_id, inline when
  small (text up to 64 KiB, binary up to 4 KiB in base64: read a few
  bytes of flash to see them), and are fetched over HTTP: GET
  /api/v1/targets/<target>/files/<file_id> with your token. A file_id
  can go into a later run's files.
- esptool resets the chip when it is done unless you pass --after
  no_reset (no-reset in esptool 5); then pass reset: true and benchhub
  resets it once the console is open again, so the boot log is complete.
- Burning eFuses cannot be undone: do it only when the human asked for
  it. espefuse asks to type BURN, which nothing answers here: pass
  --do-not-confirm before the command.
- A program that fails returns "tool_failed" with all it printed.`

// toolOutputShown caps the program's output in a result, from its end;
// the others cap which files it writes are shown inline. A binary file
// comes in base64, a third larger, and an agent can rarely read one: a
// backup of some partitions is better passed on by its file_id.
const (
	toolOutputShown = 64 << 10
	inlineTextMax   = 64 << 10
	inlineBinaryMax = 4 << 10
	inlineTotalMax  = 256 << 10
)

func (t *tools) registerEsptool(s *mcp.Server) {
	mcp.AddTool(s, &mcp.Tool{Name: "esptool", Annotations: rw(),
		Description: "Run esptool or espefuse with your own arguments on a serial console that has esptool as its flashing tool: eFuses, encrypted writes, reading the flash. Needs control of the whole board. benchhub adds --port; files go by name, from file_id or content_base64; files the program writes come back. eFuse burns cannot be undone."}, t.esptool)
}

type esptoolFile struct {
	FileID        string `json:"file_id,omitempty" jsonschema:"id returned by the HTTP upload, or by an earlier run"`
	ContentBase64 string `json:"content_base64,omitempty" jsonschema:"the file, base64-encoded (for small files)"`
	FileName      string `json:"file_name,omitempty" jsonschema:"file name; required with content_base64"`
	Name          string `json:"name,omitempty" jsonschema:"the name args use for the file; default: file_name, or the uploaded file's name"`
}

type esptoolIn struct {
	where
	Program string        `json:"program,omitempty" jsonschema:"esptool (the default) or espefuse"`
	Args    []string      `json:"args,omitempty" jsonschema:"the program's arguments, one per element, without --port: for example [\"--no-stub\", \"get_security_info\"]"`
	Files   []esptoolFile `json:"files,omitempty" jsonschema:"files to put in the run's folder"`
	Reset   bool          `json:"reset,omitempty" jsonschema:"once the program succeeded and the console is open again, reset the chip through RTS so its boot log is complete; pair it with --after no_reset"`
}

func (t *tools) esptool(ctx context.Context, req *mcp.CallToolRequest, in esptoolIn) (*mcp.CallToolResult, any, error) {
	who, err := principalFrom(req)
	if err != nil {
		return nil, nil, err
	}
	a := who.Actor
	tg, err := t.lookup(a, in.Target)
	if err != nil {
		return nil, nil, toolErr(err, "")
	}
	if t.opts.Uploads == nil && len(in.Files) > 0 {
		return nil, nil, badArgs("uploads are not available on this server")
	}
	files := make([]target.ToolFile, 0, len(in.Files))
	for i, f := range in.Files {
		up, err := t.uploaded(i, f.FileID, f.ContentBase64, f.FileName)
		if err != nil {
			return nil, nil, err
		}
		name := f.Name
		switch {
		case name != "":
		case f.FileName != "":
			name = f.FileName
		default:
			name = up.Name
		}
		files = append(files, target.ToolFile{Name: name, File: up.Path})
	}
	res, err := tg.SerialTool(ctx, a, in.Console, target.ToolRequest{Program: in.Program, Args: in.Args, Files: files, Reset: in.Reset})
	var failed *target.ToolFailedError
	if err != nil && !errors.As(err, &failed) {
		return nil, nil, toolErr(err, "")
	}
	var b strings.Builder
	if failed != nil {
		_, body := api.Classify(err)
		fmt.Fprintf(&b, "[%s] %s\n", body.Code, body.Error)
	} else {
		fmt.Fprintf(&b, "%s succeeded\n", res.Program)
	}
	b.WriteString(toolLog(res.Log))
	b.WriteString(t.toolOutputs(tg, res.Outputs))
	switch {
	case res.Reset:
		fmt.Fprintf(&b, "\nthe chip was reset; its output starts at since=%d", res.Next)
	case res.ResetNote != "":
		fmt.Fprintf(&b, "\nNOT reset: %s (output continues at since=%d)", res.ResetNote, res.Next)
	default:
		fmt.Fprintf(&b, "\nthe chip's output continues at since=%d", res.Next)
	}
	out := text(b.String())
	out.IsError = failed != nil
	return out, nil, nil
}

// toolLog is what a program printed, its end when it is long.
func toolLog(log string) string {
	if strings.TrimSpace(log) == "" {
		return "(it printed nothing)\n"
	}
	if len(log) > toolOutputShown {
		cut := len(log) - toolOutputShown
		if i := strings.IndexByte(log[cut:], '\n'); i >= 0 {
			cut += i + 1
		}
		log = fmt.Sprintf("(%d bytes omitted)\n%s", cut, log[cut:])
	}
	return "--- output ---\n" + strings.TrimRight(log, "\n") + "\n"
}

// toolOutputs keeps the files a run wrote as uploads and lists them, with
// the small ones inline.
func (t *tools) toolOutputs(tg *target.Target, outs []target.ToolOutput) string {
	if len(outs) == 0 {
		return ""
	}
	var b strings.Builder
	b.WriteString("--- files it wrote ---\n")
	inline := 0
	for _, o := range outs {
		switch {
		case o.Data == nil:
			fmt.Fprintf(&b, "%s: %d bytes, too large to keep\n", o.Name, o.Size)
			continue
		case len(o.Data) == 0:
			fmt.Fprintf(&b, "%s: empty\n", o.Name)
			continue
		case t.opts.Uploads == nil:
			fmt.Fprintf(&b, "%s: %d bytes, not kept (no uploads on this server)\n", o.Name, len(o.Data))
			continue
		}
		up, err := t.opts.Uploads.SaveAny(o.Name, bytes.NewReader(o.Data))
		if err != nil {
			fmt.Fprintf(&b, "%s: %d bytes, not kept: %v\n", o.Name, len(o.Data), err)
			continue
		}
		fmt.Fprintf(&b, "%s: %d bytes, sha256 %s, file_id %s (GET /api/v1/targets/%s/files/%s)\n",
			o.Name, up.Size, up.SHA256, up.ID, url.PathEscape(t.qualify(tg.Name)), up.ID)
		text := utf8.Valid(o.Data) && !bytes.ContainsRune(o.Data, 0)
		limit := inlineBinaryMax
		if text {
			limit = inlineTextMax
		}
		if len(o.Data) > limit || inline+len(o.Data) > inlineTotalMax {
			continue
		}
		inline += len(o.Data)
		if text {
			fmt.Fprintf(&b, "%s\n", strings.TrimRight(string(o.Data), "\n"))
		} else {
			fmt.Fprintf(&b, "base64: %s\n", base64.StdEncoding.EncodeToString(o.Data))
		}
	}
	return b.String()
}
