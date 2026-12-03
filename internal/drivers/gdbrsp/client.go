// Package gdbrsp is a small client for the GDB remote serial protocol:
// enough to drive a probe's GDB server (J-Link GDB Server, OpenOCD) with
// monitor commands, memory and register access. It runs no debugger.
package gdbrsp

import (
	"bufio"
	"bytes"
	"encoding/hex"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"net"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Client is one connection to a GDB server.
type Client struct {
	mu    sync.Mutex
	conn  net.Conn
	r     *bufio.Reader
	noAck bool
	regs  []Register // register layout from the target description
	// noLayout means the description names an architecture other than Arm
	// but no registers, so their numbering is unknown.
	noLayout bool
	reply    time.Duration
	// hasMemMap says the server offers its memory map; flash holds the
	// flash regions from it, read on the first write (nil: not yet read).
	hasMemMap bool
	flash     []region
	// broken is the connection error that ended this client.
	broken error
}

// region is a span of target memory, [start, start+length).
type region struct{ start, length uint64 }

// SetReplyTimeout sets how long a reply may take (default one minute). A
// monitor command that programs flash can be silent for longer.
func (c *Client) SetReplyTimeout(d time.Duration) {
	c.mu.Lock()
	c.reply = d
	c.mu.Unlock()
}

// Register is one CPU register as described by the target.
type Register struct {
	Name    string `json:"name"`
	Num     int    `json:"-"`
	Bits    int    `json:"bits"`
	Value   uint64 `json:"value"`
	Missing bool   `json:"-"`
}

// ErrUnsupported means the stub answered with an empty packet.
var ErrUnsupported = errors.New("not supported by the GDB server")

// ErrNoRegisterLayout means the server describes a core other than Arm
// without its registers, as Espressif's OpenOCD does for Xtensa: which
// value in a register reply is which register is unknown.
var ErrNoRegisterLayout = errors.New("the GDB server does not say which registers this core has")

// ErrConnection means the connection to the server broke (it closed it, or
// a reply never came): the client is of no further use. A refusal from
// the server, such as an error reply, is not ErrConnection.
var ErrConnection = errors.New("lost the connection to the GDB server")

// ErrFlashWrite means a memory write would reach flash, which the server's
// memory map marks as such. GDB does not write flash with memory packets
// either: OpenOCD answers OK and the chip ignores the write.
var ErrFlashWrite = errors.New("this is flash, which memory writes do not program")

// Dial connects to the GDB server at addr and does the opening handshake.
func Dial(addr string, timeout time.Duration) (*Client, error) {
	conn, err := net.DialTimeout("tcp", addr, timeout)
	if err != nil {
		return nil, err
	}
	c := &Client{conn: conn, r: bufio.NewReader(conn)}
	if err := c.handshake(); err != nil {
		_ = conn.Close()
		return nil, err
	}
	return c, nil
}

// Close ends the connection.
func (c *Client) Close() error { return c.conn.Close() }

// Detach tells the server that the debugger leaves: it takes out the
// breakpoints and watchpoints it set and lets the target run. Close the
// client afterwards.
func (c *Client) Detach() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	r, err := c.request("D")
	if err != nil {
		return err
	}
	if r != "OK" {
		return fmt.Errorf("detach: unexpected reply %q", r)
	}
	return nil
}

func (c *Client) handshake() error {
	sup, err := c.request("qSupported:multiprocess-;swbreak+;hwbreak+;qRelocInsn-;xmlRegisters=arm")
	if err != nil {
		return fmt.Errorf("gdb handshake: %w", err)
	}
	c.hasMemMap = strings.Contains(sup, "qXfer:memory-map:read+")
	if strings.Contains(sup, "QStartNoAckMode+") {
		if r, err := c.request("QStartNoAckMode"); err == nil && r == "OK" {
			c.noAck = true
		}
	}
	// The stop reason; J-Link may halt the CPU when a debugger attaches.
	if _, err := c.request("?"); err != nil {
		return fmt.Errorf("gdb status: %w", err)
	}
	return nil
}

func checksum(b []byte) byte {
	var s byte
	for _, x := range b {
		s += x
	}
	return s
}

// send writes one packet and waits for its acknowledgement.
func (c *Client) send(payload string) error {
	pkt := fmt.Sprintf("$%s#%02x", payload, checksum([]byte(payload)))
	for attempt := 0; attempt < 3; attempt++ {
		_ = c.conn.SetDeadline(time.Now().Add(30 * time.Second))
		if _, err := io.WriteString(c.conn, pkt); err != nil {
			return c.lost(err)
		}
		if c.noAck {
			return nil
		}
		for {
			b, err := c.r.ReadByte()
			if err != nil {
				return c.lost(err)
			}
			if b == '+' {
				return nil
			}
			if b == '-' {
				break
			}
		}
	}
	return errors.New("gdb server rejected the packet")
}

// recv reads one packet, verifies it and expands run-length encoding.
func (c *Client) recv() (string, error) {
	wait := c.reply
	if wait <= 0 {
		wait = 60 * time.Second
	}
	_ = c.conn.SetDeadline(time.Now().Add(wait))
	for {
		b, err := c.r.ReadByte()
		if err != nil {
			return "", c.lost(err)
		}
		if b == '$' {
			break
		}
	}
	data, err := c.r.ReadBytes('#')
	if err != nil {
		return "", c.lost(err)
	}
	data = data[:len(data)-1]
	sum := make([]byte, 2)
	if _, err := io.ReadFull(c.r, sum); err != nil {
		return "", c.lost(err)
	}
	want, _ := strconv.ParseUint(string(sum), 16, 8)
	if !c.noAck {
		if byte(want) != checksum(data) {
			_, _ = c.conn.Write([]byte("-"))
			return c.recv()
		}
		_, _ = c.conn.Write([]byte("+"))
	}
	return expandRLE(data), nil
}

// expandRLE decodes "x*n" runs: the character before '*' repeats n-29 more
// times.
func expandRLE(b []byte) string {
	if bytes.IndexByte(b, '*') < 0 {
		return string(b)
	}
	var out []byte
	for i := 0; i < len(b); i++ {
		if b[i] == '*' && i > 0 && i+1 < len(b) {
			n := int(b[i+1]) - 29
			last := out[len(out)-1]
			for j := 0; j < n; j++ {
				out = append(out, last)
			}
			i++
			continue
		}
		out = append(out, b[i])
	}
	return string(out)
}

// lost marks the client as broken by a connection error and returns it as
// ErrConnection. After a read timed out, a late reply could be taken for
// the answer to the next request, so a timeout breaks the client too.
func (c *Client) lost(err error) error {
	if c.broken == nil {
		c.broken = fmt.Errorf("%w: %v", ErrConnection, err)
	}
	return c.broken
}

func (c *Client) request(payload string) (string, error) {
	if c.broken != nil {
		return "", c.broken
	}
	if err := c.send(payload); err != nil {
		return "", err
	}
	return c.recv()
}

func replyErr(r string) error {
	if r == "" {
		return ErrUnsupported
	}
	if len(r) == 3 && r[0] == 'E' {
		return fmt.Errorf("gdb server error %s", r)
	}
	return nil
}

// Monitor runs a "monitor" command and returns its console output.
func (c *Client) Monitor(cmd string) (string, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.broken != nil {
		return "", c.broken
	}
	if err := c.send("qRcmd," + hex.EncodeToString([]byte(cmd))); err != nil {
		return "", err
	}
	var out strings.Builder
	for {
		r, err := c.recv()
		if err != nil {
			return out.String(), err
		}
		switch {
		case r == "OK":
			return out.String(), nil
		case r == "O":
			// OpenOCD's keep-alive during a long command: not its end.
		case len(r) > 1 && r[0] == 'O':
			if b, err := hex.DecodeString(r[1:]); err == nil {
				out.Write(b)
			}
		default:
			if err := replyErr(r); err != nil {
				return out.String(), fmt.Errorf("monitor %s: %w", cmd, err)
			}
			if b, err := hex.DecodeString(r); err == nil {
				out.Write(b)
			}
			return out.String(), nil
		}
	}
}

// maxChunk bounds the size of one memory packet.
const maxChunk = 1024

// ReadMemory reads n bytes at addr.
func (c *Client) ReadMemory(addr uint64, n int) ([]byte, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	out := make([]byte, 0, n)
	for len(out) < n {
		size := min(maxChunk, n-len(out))
		r, err := c.request(fmt.Sprintf("m%x,%x", addr+uint64(len(out)), size))
		if err != nil {
			return out, err
		}
		if err := replyErr(r); err != nil {
			return out, fmt.Errorf("read 0x%x: %w", addr+uint64(len(out)), err)
		}
		b, err := hex.DecodeString(r)
		if err != nil || len(b) == 0 {
			return out, fmt.Errorf("read 0x%x: bad reply", addr+uint64(len(out)))
		}
		out = append(out, b...)
	}
	return out[:n], nil
}

// WriteMemory writes data at addr. It refuses, with ErrFlashWrite, a write
// that reaches a flash region of the server's memory map.
func (c *Client) WriteMemory(addr uint64, data []byte) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	flash, err := c.flashRegions()
	if err != nil {
		return err
	}
	end := addr + uint64(len(data))
	for _, f := range flash {
		if addr < f.start+f.length && f.start < end {
			return fmt.Errorf("write 0x%x: %w (0x%x-0x%x)", addr, ErrFlashWrite, f.start, f.start+f.length-1)
		}
	}
	for off := 0; off < len(data); off += maxChunk {
		chunk := data[off:min(off+maxChunk, len(data))]
		r, err := c.request(fmt.Sprintf("M%x,%x:%s", addr+uint64(off), len(chunk), hex.EncodeToString(chunk)))
		if err != nil {
			return err
		}
		if r != "OK" {
			if err := replyErr(r); err != nil {
				return fmt.Errorf("write 0x%x: %w", addr+uint64(off), err)
			}
			return fmt.Errorf("write 0x%x: unexpected reply %q", addr+uint64(off), r)
		}
	}
	return nil
}

// flashRegions returns the flash regions of the server's memory map,
// reading the map once. A server without one has none.
func (c *Client) flashRegions() ([]region, error) {
	if !c.hasMemMap || c.flash != nil {
		return c.flash, nil
	}
	doc, err := c.xfer("memory-map", "")
	if err != nil {
		if errors.Is(err, ErrConnection) {
			return nil, err
		}
		c.hasMemMap = false // unreadable: as if there were none
		return nil, nil
	}
	var m struct {
		Memory []struct {
			Type   string `xml:"type,attr"`
			Start  string `xml:"start,attr"`
			Length string `xml:"length,attr"`
		} `xml:"memory"`
	}
	if err := xml.Unmarshal([]byte(doc), &m); err != nil {
		c.hasMemMap = false
		return nil, nil
	}
	c.flash = []region{}
	for _, r := range m.Memory {
		start, err1 := strconv.ParseUint(r.Start, 0, 64)
		length, err2 := strconv.ParseUint(r.Length, 0, 64)
		if r.Type == "flash" && err1 == nil && err2 == nil && length > 0 {
			c.flash = append(c.flash, region{start, length})
		}
	}
	return c.flash, nil
}

// xfer reads a whole qXfer object, such as a target description annex or
// the memory map.
func (c *Client) xfer(object, annex string) (string, error) {
	var doc strings.Builder
	for off := 0; ; {
		r, err := c.request(fmt.Sprintf("qXfer:%s:read:%s:%x,%x", object, annex, off, 0xfff))
		if err != nil {
			return "", err
		}
		if err := replyErr(r); err != nil {
			return "", err
		}
		doc.WriteString(r[1:])
		off += len(r) - 1
		if r[0] == 'l' {
			return doc.String(), nil
		}
		if r[0] != 'm' || len(r) == 1 {
			return "", errors.New("bad qXfer reply")
		}
	}
}

// fallbackRegs is the GDB numbering of the ARMv7-M/ARMv8-M core registers,
// used when the server does not describe the target.
var fallbackRegs = func() []Register {
	var r []Register
	for i := 0; i <= 12; i++ {
		r = append(r, Register{Name: fmt.Sprintf("r%d", i), Num: i, Bits: 32})
	}
	return append(r,
		Register{Name: "sp", Num: 13, Bits: 32},
		Register{Name: "lr", Num: 14, Bits: 32},
		Register{Name: "pc", Num: 15, Bits: 32},
		Register{Name: "xpsr", Num: 25, Bits: 32})
}()

// layout returns the register layout, reading the target description once.
// Without a description, or with an Arm one that lists no registers, it is
// the Arm core's.
func (c *Client) layout() ([]Register, error) {
	if c.noLayout {
		return nil, ErrNoRegisterLayout
	}
	if c.regs != nil {
		return c.regs, nil
	}
	arch := ""
	regs, err := c.targetRegisters("target.xml", map[string]bool{}, &arch)
	switch {
	case err == nil && len(regs) > 0:
		c.regs = regs
	case err == nil && arch != "" && !strings.HasPrefix(strings.ToLower(arch), "arm"):
		c.noLayout = true
		return nil, ErrNoRegisterLayout
	default:
		c.regs = fallbackRegs
	}
	return c.regs, nil
}

type xmlTarget struct {
	Architecture string `xml:"architecture"`
	Includes     []struct {
		Href string `xml:"href,attr"`
	} `xml:"include"`
	Features []xmlFeature `xml:"feature"`
	Regs     []xmlReg     `xml:"reg"`
}

type xmlFeature struct {
	Regs []xmlReg `xml:"reg"`
}

type xmlReg struct {
	Name    string `xml:"name,attr"`
	Bitsize int    `xml:"bitsize,attr"`
	Regnum  string `xml:"regnum,attr"`
}

// targetRegisters reads an annex of the target description and the files
// it includes, numbering registers the way GDB does. It sets *arch to the
// architecture the description names.
func (c *Client) targetRegisters(annex string, seen map[string]bool, arch *string) ([]Register, error) {
	if seen[annex] {
		return nil, nil
	}
	seen[annex] = true
	doc, err := c.xfer("features", annex)
	if err != nil {
		return nil, err
	}
	var t xmlTarget
	if err := xml.Unmarshal([]byte(doc), &t); err != nil {
		// A bare <feature> document.
		var f xmlFeature
		if err2 := xml.Unmarshal([]byte(doc), &f); err2 != nil {
			return nil, err
		}
		t.Features = []xmlFeature{f}
	}
	if a := strings.TrimSpace(t.Architecture); a != "" {
		*arch = a
	}
	var regs []Register
	for _, inc := range t.Includes {
		more, err := c.targetRegisters(inc.Href, seen, arch)
		if err != nil {
			return nil, err
		}
		regs = append(regs, more...)
	}
	all := append([]xmlReg(nil), t.Regs...)
	for _, f := range t.Features {
		all = append(all, f.Regs...)
	}
	next := 0
	if len(regs) > 0 {
		next = regs[len(regs)-1].Num + 1
	}
	for _, x := range all {
		num := next
		if x.Regnum != "" {
			if n, err := strconv.Atoi(x.Regnum); err == nil {
				num = n
			}
		}
		regs = append(regs, Register{Name: x.Name, Num: num, Bits: x.Bitsize})
		next = num + 1
	}
	return regs, nil
}

// Registers reads every described register. The target must be halted.
//
// Like GDB, it reads them all with one "g" packet, which lists the
// described registers in register-number order, and uses "p" only for
// registers the "g" reply does not cover.
func (c *Client) Registers() ([]Register, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	l, err := c.layout()
	if err != nil {
		return nil, err
	}
	layout := append([]Register(nil), l...)
	sort.SliceStable(layout, func(i, j int) bool { return layout[i].Num < layout[j].Num })
	g, err := c.request("g")
	if err != nil {
		return nil, err
	}
	if replyErr(g) != nil {
		g = ""
	}
	out := make([]Register, 0, len(layout))
	off := 0 // in hex digits
	for _, reg := range layout {
		size := 2 * regBytes(reg.Bits) // in hex digits
		var val string
		if off+size <= len(g) {
			val = g[off : off+size]
			off += size
		} else {
			r, err := c.request(fmt.Sprintf("p%x", reg.Num))
			if err != nil {
				return out, err
			}
			if replyErr(r) != nil {
				continue // not available on this core
			}
			val = r
		}
		if strings.Trim(val, "x") == "" || strings.Contains(val, "x") {
			continue // unavailable
		}
		reg.Value = decodeLE(val)
		out = append(out, reg)
	}
	if len(out) == 0 {
		return nil, errors.New("no registers could be read; is the target halted?")
	}
	return out, nil
}

// WriteRegister sets a register by name. The target must be halted.
func (c *Client) WriteRegister(name string, value uint64) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	layout, err := c.layout()
	if err != nil {
		return err
	}
	for _, reg := range layout {
		if !strings.EqualFold(reg.Name, name) {
			continue
		}
		r, err := c.request(fmt.Sprintf("P%x=%s", reg.Num, encodeLE(value, regBytes(reg.Bits))))
		if err != nil {
			return err
		}
		if r != "OK" {
			if err := replyErr(r); err != nil {
				return fmt.Errorf("write register %s: %w", name, err)
			}
		}
		return nil
	}
	return fmt.Errorf("unknown register %q", name)
}

// regBytes is how many bytes a register of the given width takes in the
// protocol: whole bytes, so 1 for primask (1 bit) and control (3 bits).
// GDB servers check it; OpenOCD drops the connection on a wrong size.
func regBytes(bits int) int {
	if bits <= 0 {
		bits = 32
	}
	return (bits + 7) / 8
}

func decodeLE(h string) uint64 {
	b, _ := hex.DecodeString(h)
	var v uint64
	for i := len(b) - 1; i >= 0; i-- {
		if i < 8 {
			v = v<<8 | uint64(b[i])
		}
	}
	return v
}

func encodeLE(v uint64, n int) string {
	if n <= 0 {
		n = 4
	}
	b := make([]byte, n)
	for i := 0; i < n && i < 8; i++ {
		b[i] = byte(v >> (8 * i))
	}
	return hex.EncodeToString(b)
}
