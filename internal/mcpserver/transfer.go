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

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/lyx10101010/embedded-benchhub/internal/target"
	"github.com/lyx10101010/embedded-benchhub/internal/xfer"
)

// transferInstructions extend Instructions for sending files to a
// bootloader.
const transferInstructions = `

Sending a file to a bootloader over the serial console (no network needed):
- console_send_file sends a file with Kermit (U-Boot "loadb") or YMODEM
  (U-Boot "loady"). Stop in the bootloader first; "help" there shows which
  of the two commands it has.
- Pass the receive command as "command" (for example "loadb 0x80100000"):
  it is typed right before the transfer. Upload the file over HTTP first
  (POST /api/v1/targets/<target>/files?name=uImage.bin with your token,
  body = file; it returns "id") and pass file_id, or pass small files as
  content_base64 + file_name.
- A serial line is slow: about 5 KB/s at 57600 baud, 10 KB/s at 115200.
  Tell the human how long a large image will take before you start.
- The file is only loaded into RAM. What the bootloader does with it next
  (boot it, write it to flash) is another command and your responsibility;
  check the size, and a checksum if the bootloader has one, first.`

func (t *tools) registerTransfer(s *mcp.Server) {
	mcp.AddTool(s, &mcp.Tool{Name: "console_send_file", Annotations: rw(),
		Description: "Send a file to the device over its serial console with Kermit (U-Boot loadb) or YMODEM (U-Boot loady), for a bootloader without network. Needs control. Give file_id from an HTTP upload, or content_base64 with file_name; \"command\" is typed first to start the receiver."}, t.sendFile)
}

type sendFileIn struct {
	where
	Protocol      string `json:"protocol" jsonschema:"kermit (U-Boot loadb) or ymodem (U-Boot loady)"`
	Command       string `json:"command,omitempty" jsonschema:"typed before the transfer to start the receiver, like \"loadb\" or \"loady 0x80100000\"; omit if it already waits"`
	FileID        string `json:"file_id,omitempty" jsonschema:"id returned by the HTTP upload"`
	ContentBase64 string `json:"content_base64,omitempty" jsonschema:"the file, base64-encoded (for small files)"`
	FileName      string `json:"file_name,omitempty" jsonschema:"file name; required with content_base64"`
}

func (t *tools) sendFile(ctx context.Context, req *mcp.CallToolRequest, in sendFileIn) (*mcp.CallToolResult, any, error) {
	a, err := actorFrom(req)
	if err != nil {
		return nil, nil, err
	}
	tg, err := t.target(in.where)
	if err != nil {
		return nil, nil, toolErr(err, "")
	}
	if t.opts.Uploads == nil {
		return nil, nil, errors.New("uploads are not available on this server")
	}
	id := in.FileID
	switch {
	case id != "" && in.ContentBase64 != "":
		return nil, nil, errors.New("give either file_id or content_base64, not both")
	case in.ContentBase64 != "":
		if in.FileName == "" {
			return nil, nil, errors.New("file_name is required with content_base64, for example uImage.bin")
		}
		data, err := base64.StdEncoding.DecodeString(strings.TrimSpace(in.ContentBase64))
		if err != nil {
			return nil, nil, fmt.Errorf("content_base64 is not valid base64: %v", err)
		}
		f, err := t.opts.Uploads.SaveAny(in.FileName, bytes.NewReader(data))
		if err != nil {
			return nil, nil, toolErr(err, "")
		}
		id = f.ID
	case id == "":
		return nil, nil, errors.New("give file_id (from the HTTP upload) or content_base64 with file_name")
	}
	f, err := t.opts.Uploads.Get(id)
	if err != nil {
		return nil, nil, toolErr(err, "")
	}
	data, err := os.ReadFile(f.Path)
	if err != nil {
		return nil, nil, toolErr(err, "")
	}
	protocol := strings.ToLower(strings.TrimSpace(in.Protocol))
	if protocol == "" {
		return nil, nil, fmt.Errorf("protocol is required: %s (U-Boot loadb) or %s (U-Boot loady)", xfer.Kermit, xfer.Ymodem)
	}
	res, err := tg.SendFile(ctx, a, in.Console, target.SendFileOptions{Protocol: protocol, Name: f.Name, Data: data, Command: in.Command})
	if err != nil {
		return nil, nil, toolErr(fmt.Errorf("%w (%d of %d bytes were sent)", err, res.Bytes, len(data)), "")
	}
	rate := float64(res.Bytes) / max(res.Duration.Seconds(), 0.001)
	return text(fmt.Sprintf("sent %s: %d bytes in %s (%.0f bytes/s) with %s\nthe device's output after the transfer starts at since=%d",
		f.Name, res.Bytes, res.Duration.Round(100*time.Millisecond), rate, protocol, res.Next)), nil, nil
}
