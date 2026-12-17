package mcpserver

import (
	"bytes"
	"context"
	"encoding/base64"
	"fmt"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/lyx10101010/embedded-benchhub/internal/api"
	"github.com/lyx10101010/embedded-benchhub/internal/uploads"
)

// serialFlashInstructions extend Instructions for chips that are flashed
// over their serial port.
const serialFlashInstructions = `

Flashing a chip over its serial console (list_targets shows "flasher" on
the console; Espressif chips with esptool):
- serial_flash writes one or more files, each at its flash offset. An
  ESP-IDF build has three: bootloader.bin, partition-table.bin and the
  application; the offsets are in the build's flasher_args.json. A merged
  image goes to offset "0x0".
- Upload each file over HTTP first (POST
  /api/v1/targets/<target>/files?name=app.bin with your token, body =
  file; it returns "id") and pass file_id, or pass small files as
  content_base64 + file_name.
- The console is closed while the tool runs and reads fail with
  "not_connected". Afterwards the chip is reset and the result names the
  offset to read the new firmware's boot log from. If it says the chip
  could not be reset, ask the human to press the board's reset button.
- A flash runs to completion even when a human takes control meanwhile,
  and the chip is reset after it; you get its result, but you no longer
  hold the board. Disconnecting the board, or connecting another device
  on its port, waits until it is done ("flash_running").
- A failed flash returns the tool's own output: read it before trying
  again. "erase_all" wipes everything on the chip, settings included.` + esptoolInstructions

func (t *tools) registerSerialFlash(s *mcp.Server) {
	mcp.AddTool(s, &mcp.Tool{Name: "serial_flash", Annotations: rw(),
		Description: "Program a chip through its serial console with the console's flashing tool (esptool for Espressif chips), then reset it. Needs control. Each file is file_id from an HTTP upload, or content_base64 with file_name, plus the flash offset \"address\"."}, t.serialFlash)
	t.registerEsptool(s)
}

type serialFlashFile struct {
	FileID        string `json:"file_id,omitempty" jsonschema:"id returned by the HTTP upload"`
	ContentBase64 string `json:"content_base64,omitempty" jsonschema:"the file, base64-encoded (for small files)"`
	FileName      string `json:"file_name,omitempty" jsonschema:"file name; required with content_base64"`
	Address       string `json:"address" jsonschema:"flash offset, like \"0x10000\""`
}

type serialFlashIn struct {
	where
	Files    []serialFlashFile `json:"files,omitempty" jsonschema:"the files to write, each with its flash offset"`
	EraseAll bool              `json:"erase_all,omitempty" jsonschema:"erase the whole flash first; without files, only erase"`
}

// uploaded is the i-th file of a call, given as the id of an upload or
// inline as content_base64 with its name, which is stored as an upload.
// Its error is the tool's.
func (t *tools) uploaded(i int, id, contentBase64, name string) (uploads.File, error) {
	switch {
	case id != "" && contentBase64 != "":
		return uploads.File{}, badArgs("files[%d]: give either file_id or content_base64, not both", i)
	case contentBase64 != "":
		if name == "" {
			return uploads.File{}, badArgs("files[%d]: file_name is required with content_base64", i)
		}
		data, err := base64.StdEncoding.DecodeString(strings.TrimSpace(contentBase64))
		if err != nil {
			return uploads.File{}, badArgs("files[%d]: content_base64 is not valid base64: %v", i, err)
		}
		up, err := t.opts.Uploads.SaveAny(name, bytes.NewReader(data))
		if err != nil {
			return uploads.File{}, toolErr(err, "")
		}
		return up, nil
	case id == "":
		return uploads.File{}, badArgs("files[%d]: give file_id (from the HTTP upload) or content_base64 with file_name", i)
	}
	up, err := t.opts.Uploads.Get(id)
	if err != nil {
		return uploads.File{}, toolErr(err, "")
	}
	return up, nil
}

func (t *tools) serialFlash(ctx context.Context, req *mcp.CallToolRequest, in serialFlashIn) (*mcp.CallToolResult, any, error) {
	who, err := principalFrom(req)
	if err != nil {
		return nil, nil, err
	}
	a := who.Actor
	tg, err := t.lookup(a, in.Target)
	if err != nil {
		return nil, nil, toolErr(err, "")
	}
	if t.opts.Uploads == nil {
		return nil, nil, badArgs("uploads are not available on this server")
	}
	files := make([]api.SerialFlashFile, 0, len(in.Files))
	for i, f := range in.Files {
		addr, err := api.ParseAddr(f.Address)
		if err != nil {
			return nil, nil, badArgs("files[%d]: address is required, like \"0x10000\": %v", i, err)
		}
		up, err := t.uploaded(i, f.FileID, f.ContentBase64, f.FileName)
		if err != nil {
			return nil, nil, err
		}
		files = append(files, api.SerialFlashFile{FileID: up.ID, Address: api.Addr(addr)})
	}
	parts, err := api.FlashParts(t.opts.Uploads, files)
	if err != nil {
		return nil, nil, toolErr(err, "")
	}
	res, err := tg.SerialFlash(ctx, a, in.Console, parts, in.EraseAll)
	if err != nil {
		// A refusal comes before the tool runs: there is no output to show.
		partial := ""
		if strings.TrimSpace(res.Log) != "" {
			partial = tailLines(res.Log, 30)
		}
		return nil, nil, toolErr(err, partial)
	}
	var b strings.Builder
	if len(parts) == 0 {
		b.WriteString("flash erased")
	} else {
		b.WriteString("flashed")
		for _, p := range parts {
			fmt.Fprintf(&b, " %s at 0x%x;", p.Name, p.Address)
		}
	}
	if res.Reset {
		fmt.Fprintf(&b, "\nthe chip was reset; its output starts at since=%d", res.Next)
	} else {
		fmt.Fprintf(&b, "\nNOT reset: %s (output continues at since=%d)", res.ResetNote, res.Next)
	}
	b.WriteString(flasherOutput(res.Log, 30))
	return text(b.String()), nil, nil
}
