package firmware

import (
	"bytes"
	"debug/elf"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func write(t *testing.T, name string, data []byte) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), name)
	if err := os.WriteFile(p, data, 0o644); err != nil {
		t.Fatal(err)
	}
	return p
}

func roundTrip(t *testing.T, segs []Segment) []Segment {
	t.Helper()
	var buf bytes.Buffer
	if err := WriteHex(&buf, segs); err != nil {
		t.Fatal(err)
	}
	back, err := Load(write(t, "x.hex", buf.Bytes()), 0)
	if err != nil {
		t.Fatalf("%v\n%s", err, buf.String())
	}
	return back
}

func TestBinaryToHexAndBack(t *testing.T) {
	// Crosses a 64 KiB boundary, so an extended address record is needed.
	data := make([]byte, 300)
	for i := range data {
		data[i] = byte(i * 7)
	}
	bin := write(t, "app.bin", data)
	segs, err := Load(bin, 0xfff80)
	if err != nil || len(segs) != 1 || segs[0].Addr != 0xfff80 {
		t.Fatalf("load bin: %+v %v", segs, err)
	}
	back := roundTrip(t, segs)
	if len(back) != 1 || back[0].Addr != 0xfff80 || !bytes.Equal(back[0].Data, data) {
		t.Fatalf("round trip: %+v", back)
	}

	path, remove, err := HexFile(bin, 0x2000)
	if err != nil {
		t.Fatal(err)
	}
	defer remove()
	if !strings.HasSuffix(path, ".hex") {
		t.Fatalf("HexFile gave %s", path)
	}
	got, _ := Load(path, 0)
	if len(got) != 1 || got[0].Addr != 0x2000 || !bytes.Equal(got[0].Data, data) {
		t.Fatalf("HexFile content: %+v", got)
	}
	remove()
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatal("temporary HEX file not removed")
	}
	// A HEX file is used as it is.
	if p, _, _ := HexFile(path+".keep.hex", 0); p != path+".keep.hex" {
		t.Fatalf("HexFile converted a HEX file: %s", p)
	}
}

func TestSegmentsAreMergedAndGapsKept(t *testing.T) {
	back := roundTrip(t, []Segment{{0x1000, []byte{3, 4}}, {0x0, []byte{1}}, {0x1002, []byte{5}}})
	if len(back) != 2 || back[0].Addr != 0 || back[1].Addr != 0x1000 || !bytes.Equal(back[1].Data, []byte{3, 4, 5}) {
		t.Fatalf("segments: %+v", back)
	}
}

func srecLine(typ byte, addr []byte, data []byte) string {
	b := append([]byte{byte(len(addr) + len(data) + 1)}, addr...)
	b = append(b, data...)
	var sum byte
	for _, c := range b {
		sum += c
	}
	return fmt.Sprintf("S%c%s%02X\n", typ, strings.ToUpper(hex.EncodeToString(b)), ^sum)
}

func TestSrec(t *testing.T) {
	s := srecLine('0', []byte{0, 0}, []byte("hdr")) +
		srecLine('3', []byte{0x00, 0x01, 0x00, 0x00}, []byte{0xde, 0xad}) +
		srecLine('1', []byte{0x00, 0x10}, []byte{0xbe, 0xef}) +
		srecLine('7', []byte{0, 0, 0, 0}, nil)
	segs, err := Load(write(t, "app.s37", []byte(s)), 0)
	if err != nil || len(segs) != 2 || segs[0].Addr != 0x10 || segs[1].Addr != 0x10000 || !bytes.Equal(segs[1].Data, []byte{0xde, 0xad}) {
		t.Fatalf("srec: %+v %v", segs, err)
	}
	bad := strings.Replace(s, "DEAD", "DEAE", 1)
	if _, err := Load(write(t, "bad.s37", []byte(bad)), 0); err == nil || !strings.Contains(err.Error(), "checksum") {
		t.Fatalf("bad checksum accepted: %v", err)
	}
}

func TestELF(t *testing.T) {
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	f, err := elf.Open(exe)
	if err != nil {
		t.Skip("test binary is not ELF")
	}
	defer f.Close()
	var want []uint64
	for _, p := range f.Progs {
		if p.Type == elf.PT_LOAD && p.Filesz > 0 {
			want = append(want, p.Paddr)
		}
	}
	data, _ := os.ReadFile(exe)
	segs, err := Load(write(t, "app.elf", data), 0)
	if err != nil || len(segs) == 0 || segs[0].Addr != want[0] {
		t.Fatalf("elf: %d segments, first at %#x, want %#x: %v", len(segs), segs[0].Addr, want[0], err)
	}
}

func TestBadInput(t *testing.T) {
	for name, body := range map[string]string{
		"noeof.hex":    ":0100000001FE\n",
		"checksum.hex": ":0100000001FF\n:00000001FF\n",
		"garbage.hex":  "hello\n",
		"app.zip":      "PK",
		"empty.bin":    "",
	} {
		if _, err := Load(write(t, name, []byte(body)), 0); err == nil {
			t.Errorf("%s accepted", name)
		}
	}
}
