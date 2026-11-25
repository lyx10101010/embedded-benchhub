// Package firmware reads firmware images (Intel HEX, raw binary, ELF and
// Motorola S-record) into memory segments and writes segments as Intel HEX,
// so a programmer that only takes HEX files can flash any of them.
package firmware

import (
	"bufio"
	"bytes"
	"debug/elf"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
)

// Segment is a run of bytes at an address.
type Segment struct {
	Addr uint64
	Data []byte
}

// IsHex tells whether path names an Intel HEX file.
func IsHex(path string) bool {
	switch strings.ToLower(filepath.Ext(path)) {
	case ".hex", ".ihex":
		return true
	}
	return false
}

// Load reads the image at path. base is the load address of a raw binary
// (.bin); the other formats carry their own addresses.
func Load(path string, base uint64) ([]Segment, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var segs []Segment
	switch ext := strings.ToLower(filepath.Ext(path)); ext {
	case ".hex", ".ihex":
		segs, err = parseHex(data)
	case ".bin":
		segs = []Segment{{Addr: base, Data: data}}
	case ".elf", ".axf", ".out":
		segs, err = parseELF(data)
	case ".srec", ".s19", ".s28", ".s37", ".mot":
		segs, err = parseSrec(data)
	default:
		return nil, fmt.Errorf("unknown firmware format %q", ext)
	}
	if err != nil {
		return nil, fmt.Errorf("%s: %w", filepath.Base(path), err)
	}
	segs = merge(segs)
	if len(segs) == 0 {
		return nil, fmt.Errorf("%s: no data", filepath.Base(path))
	}
	return segs, nil
}

// merge sorts segments and joins adjacent ones.
func merge(segs []Segment) []Segment {
	sort.SliceStable(segs, func(i, j int) bool { return segs[i].Addr < segs[j].Addr })
	var out []Segment
	for _, s := range segs {
		if len(s.Data) == 0 {
			continue
		}
		if n := len(out); n > 0 && out[n-1].Addr+uint64(len(out[n-1].Data)) == s.Addr {
			out[n-1].Data = append(out[n-1].Data, s.Data...)
			continue
		}
		out = append(out, Segment{Addr: s.Addr, Data: append([]byte(nil), s.Data...)})
	}
	return out
}

func parseHex(data []byte) ([]Segment, error) {
	var segs []Segment
	var upper uint64
	sc := bufio.NewScanner(bytes.NewReader(data))
	sc.Buffer(make([]byte, 1024), 1<<20)
	for line := 1; sc.Scan(); line++ {
		rec := strings.TrimSpace(sc.Text())
		if rec == "" {
			continue
		}
		if rec[0] != ':' {
			return nil, fmt.Errorf("line %d: not an Intel HEX record", line)
		}
		b, err := hex.DecodeString(rec[1:])
		if err != nil || len(b) < 5 || len(b) != int(b[0])+5 {
			return nil, fmt.Errorf("line %d: malformed record", line)
		}
		var sum byte
		for _, c := range b {
			sum += c
		}
		if sum != 0 {
			return nil, fmt.Errorf("line %d: bad checksum", line)
		}
		n, off, typ, payload := int(b[0]), uint64(b[1])<<8|uint64(b[2]), b[3], b[4:4+int(b[0])]
		switch typ {
		case 0x00:
			segs = append(segs, Segment{Addr: upper + off, Data: append([]byte(nil), payload...)})
		case 0x01:
			return segs, nil
		case 0x02:
			if n != 2 {
				return nil, fmt.Errorf("line %d: malformed segment address", line)
			}
			upper = (uint64(payload[0])<<8 | uint64(payload[1])) << 4
		case 0x04:
			if n != 2 {
				return nil, fmt.Errorf("line %d: malformed linear address", line)
			}
			upper = (uint64(payload[0])<<8 | uint64(payload[1])) << 16
		case 0x03, 0x05: // start address: not needed to program
		default:
			return nil, fmt.Errorf("line %d: unknown record type %02x", line, typ)
		}
	}
	if err := sc.Err(); err != nil {
		return nil, err
	}
	return nil, errors.New("no end-of-file record")
}

func parseELF(data []byte) ([]Segment, error) {
	f, err := elf.NewFile(bytes.NewReader(data))
	if err != nil {
		return nil, err
	}
	defer f.Close()
	var segs []Segment
	for _, p := range f.Progs {
		if p.Type != elf.PT_LOAD || p.Filesz == 0 {
			continue
		}
		b := make([]byte, p.Filesz)
		if _, err := io.ReadFull(p.Open(), b); err != nil {
			return nil, err
		}
		// The physical address is where the bytes live in flash.
		segs = append(segs, Segment{Addr: p.Paddr, Data: b})
	}
	return segs, nil
}

func parseSrec(data []byte) ([]Segment, error) {
	var segs []Segment
	sc := bufio.NewScanner(bytes.NewReader(data))
	sc.Buffer(make([]byte, 1024), 1<<20)
	for line := 1; sc.Scan(); line++ {
		rec := strings.TrimSpace(sc.Text())
		if rec == "" {
			continue
		}
		if len(rec) < 4 || rec[0] != 'S' {
			return nil, fmt.Errorf("line %d: not an S-record", line)
		}
		b, err := hex.DecodeString(rec[2:])
		if err != nil || len(b) < 1 || len(b) != int(b[0])+1 {
			return nil, fmt.Errorf("line %d: malformed record", line)
		}
		var sum byte
		for _, c := range b {
			sum += c
		}
		if sum != 0xff {
			return nil, fmt.Errorf("line %d: bad checksum", line)
		}
		var alen int
		switch rec[1] {
		case '1':
			alen = 2
		case '2':
			alen = 3
		case '3':
			alen = 4
		default:
			continue // header, count and start records
		}
		body := b[1 : len(b)-1]
		if len(body) < alen {
			return nil, fmt.Errorf("line %d: malformed record", line)
		}
		addr, _ := strconv.ParseUint(hex.EncodeToString(body[:alen]), 16, 64)
		segs = append(segs, Segment{Addr: addr, Data: append([]byte(nil), body[alen:]...)})
	}
	return segs, sc.Err()
}

// WriteHex writes segments as Intel HEX with 32-bit (extended linear)
// addresses.
func WriteHex(w io.Writer, segs []Segment) error {
	bw := bufio.NewWriter(w)
	record := func(typ byte, off uint16, payload []byte) {
		b := append([]byte{byte(len(payload)), byte(off >> 8), byte(off), typ}, payload...)
		var sum byte
		for _, c := range b {
			sum += c
		}
		fmt.Fprintf(bw, ":%s%02X\n", strings.ToUpper(hex.EncodeToString(b)), -sum)
	}
	upper := uint64(1) << 63 // no extended address emitted yet
	for _, s := range segs {
		if s.Addr+uint64(len(s.Data)) > 1<<32 {
			return fmt.Errorf("segment at 0x%x does not fit 32-bit addresses", s.Addr)
		}
		for i := 0; i < len(s.Data); {
			addr := s.Addr + uint64(i)
			if addr>>16 != upper {
				upper = addr >> 16
				record(0x04, 0, []byte{byte(upper >> 8), byte(upper)})
			}
			n := min(16, len(s.Data)-i, int(0x10000-addr&0xffff))
			record(0x00, uint16(addr), s.Data[i:i+n])
			i += n
		}
	}
	record(0x01, 0, nil)
	return bw.Flush()
}

// HexFile returns an Intel HEX version of the image at path: path itself
// when it is HEX already, otherwise a temporary file that remove deletes.
func HexFile(path string, base uint64) (hexPath string, remove func(), err error) {
	if IsHex(path) {
		return path, func() {}, nil
	}
	segs, err := Load(path, base)
	if err != nil {
		return "", nil, err
	}
	f, err := os.CreateTemp("", "benchhub-*.hex")
	if err != nil {
		return "", nil, err
	}
	remove = func() { _ = os.Remove(f.Name()) }
	if err := WriteHex(f, segs); err != nil {
		_ = f.Close()
		remove()
		return "", nil, err
	}
	if err := f.Close(); err != nil {
		remove()
		return "", nil, err
	}
	return f.Name(), remove, nil
}
