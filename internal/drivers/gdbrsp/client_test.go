package gdbrsp

import (
	"bufio"
	"encoding/hex"
	"errors"
	"fmt"
	"net"
	"strings"
	"testing"
	"time"
)

func TestRSPHelpers(t *testing.T) {
	if got := expandRLE([]byte("0* ")); got != "0000" {
		t.Fatalf("expandRLE = %q", got)
	}
	if v := decodeLE("78563412"); v != 0x12345678 {
		t.Fatalf("decodeLE = %x", v)
	}
	if s := encodeLE(0x12345678, 4); s != "78563412" {
		t.Fatalf("encodeLE = %s", s)
	}
}

// server is a GDB server that answers each request with the packets
// replies gives for it, acknowledging as GDB servers do. A nil answer
// closes the connection, as OpenOCD does after some errors.
func server(t *testing.T, replies func(req string) []string) string {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	go func() {
		conn, err := ln.Accept()
		if err != nil {
			return
		}
		defer conn.Close()
		r := bufio.NewReader(conn)
		for {
			b, err := r.ReadByte()
			if err != nil {
				return
			}
			if b != '$' {
				continue // the client's acknowledgements
			}
			req, err := r.ReadString('#')
			if err != nil {
				return
			}
			if _, err := r.Discard(2); err != nil {
				return
			}
			fmt.Fprint(conn, "+")
			answer := replies(strings.TrimSuffix(req, "#"))
			if answer == nil {
				return
			}
			for _, p := range answer {
				fmt.Fprintf(conn, "$%s#%02x", p, checksum([]byte(p)))
			}
		}
	}()
	return ln.Addr().String()
}

// OpenOCD sends an empty "O" packet now and then while a long monitor
// command runs. The command has not ended there, and its own reply must
// not be left for the next request.
func TestMonitorWaitsThroughKeepAlives(t *testing.T) {
	addr := server(t, func(req string) []string {
		switch {
		case strings.HasPrefix(req, "qSupported"):
			return []string{"PacketSize=4000"}
		case req == "?":
			return []string{"S05"}
		case strings.HasPrefix(req, "qRcmd,"):
			return []string{"O", "O" + hex.EncodeToString([]byte("** Programming Finished **\n")), "O", "OK"}
		case strings.HasPrefix(req, "m"):
			return []string{"01020304"}
		}
		return []string{""}
	})
	c, err := Dial(addr, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	out, err := c.Monitor("program app.elf verify reset")
	if err != nil || out != "** Programming Finished **\n" {
		t.Fatalf("monitor = %q, %v", out, err)
	}
	b, err := c.ReadMemory(0x20000000, 4)
	if err != nil || string(b) != "\x01\x02\x03\x04" {
		t.Fatalf("the next request got %x, %v", b, err)
	}
}

// OpenOCD describes some Cortex-M registers by their real width: primask
// and faultmask have 1 bit, control 3. GDB still sends every register in
// whole bytes, and OpenOCD drops the connection when a write carries more:
// "gdb sent 32 bits for a 1-bit register (primask)".
func TestNarrowRegistersTravelInWholeBytes(t *testing.T) {
	const desc = `<target><architecture>arm</architecture><feature name="org.gnu.gdb.arm.m-profile">` +
		`<reg name="r0" bitsize="32"/><reg name="xpsr" bitsize="32" regnum="25"/></feature>` +
		`<feature name="org.gnu.gdb.arm.m-system"><reg name="primask" bitsize="1" regnum="28"/>` +
		`<reg name="basepri" bitsize="8"/><reg name="control" bitsize="3" regnum="31"/></feature></target>`
	writes := make(chan string, 4)
	addr := server(t, func(req string) []string {
		switch {
		case strings.HasPrefix(req, "qSupported"):
			return []string{"PacketSize=4000;qXfer:features:read+"}
		case req == "?":
			return []string{"S05"}
		case strings.HasPrefix(req, "qXfer:features:read:target.xml:"):
			return []string{"l" + desc}
		case req == "g":
			return []string{"11000000" + "00000001"} // the core registers described: r0, xpsr
		case req == "p1c":
			return []string{"01"}
		case req == "p1d":
			return []string{"80"}
		case req == "p1f":
			return []string{"06"}
		case strings.HasPrefix(req, "P"):
			writes <- req
			if _, val, _ := strings.Cut(req, "="); len(val) != 2 {
				return []string{"E01"}
			}
			return []string{"OK"}
		}
		return []string{""}
	})
	c, err := Dial(addr, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	regs, err := c.Registers()
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]uint64{}
	for _, r := range regs {
		got[r.Name] = r.Value
	}
	for name, want := range map[string]uint64{"r0": 0x11, "xpsr": 0x01000000, "primask": 1, "basepri": 0x80, "control": 6} {
		if v, ok := got[name]; !ok || v != want {
			t.Errorf("%s = %#x (listed: %v), want %#x", name, v, ok, want)
		}
	}
	for _, w := range []struct {
		name  string
		value uint64
		sent  string
	}{{"primask", 1, "P1c=01"}, {"control", 0, "P1f=00"}, {"basepri", 0xff, "P1d=ff"}} {
		if err := c.WriteRegister(w.name, w.value); err != nil {
			t.Errorf("write %s: %v", w.name, err)
		}
		if got := <-writes; got != w.sent {
			t.Errorf("write %s sent %q, want %q", w.name, got, w.sent)
		}
	}
}

// A connection the server closed is not a refusal from the server: the
// client is dead, and its owner must be able to tell.
func TestALostConnectionIsErrConnection(t *testing.T) {
	addr := server(t, func(req string) []string {
		switch {
		case strings.HasPrefix(req, "qSupported"):
			return []string{"PacketSize=4000"}
		case req == "?":
			return []string{"S05"}
		case strings.HasPrefix(req, "m6"):
			return []string{"E0E"}
		}
		return nil // anything else: the server closes the connection
	})
	c, err := Dial(addr, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	c.SetReplyTimeout(2 * time.Second)
	if _, err := c.ReadMemory(0x60000000, 4); err == nil || errors.Is(err, ErrConnection) {
		t.Fatalf("an error reply = %v; want an error that is not ErrConnection", err)
	}
	// The server closes the connection on this read.
	if _, err := c.ReadMemory(0x20000000, 4); !errors.Is(err, ErrConnection) {
		t.Fatalf("after the server closed the connection: %v; want ErrConnection", err)
	}
	if err := c.WriteMemory(0x20000000, []byte{1}); !errors.Is(err, ErrConnection) {
		t.Fatalf("writing on a closed connection: %v; want ErrConnection", err)
	}
}

// GDB does not write flash with memory packets when the server's memory map
// marks it as flash: OpenOCD answers OK and the chip ignores the write.
func TestWritesIntoFlashAreRefused(t *testing.T) {
	const memMap = `<?xml version="1.0"?><!DOCTYPE memory-map PUBLIC "+//IDN gnu.org//DTD GDB Memory Map V1.0//EN" "http://sourceware.org/gdb/gdb-memory-map.dtd">` +
		`<memory-map><memory type="flash" start="0x08000000" length="0x80000"><property name="blocksize">0x4000</property></memory>` +
		`<memory type="ram" start="0x20000000" length="0x18000"/></memory-map>`
	for _, c := range []struct {
		name    string
		mapped  bool
		addr    uint64
		n       int
		refused bool
	}{
		{"flash", true, 0x08000000, 4, true},
		{"last flash byte", true, 0x0807ffff, 1, true},
		{"straddling flash's start", true, 0x07fffffe, 4, true},
		{"ram", true, 0x20000000, 4, false},
		{"just past flash", true, 0x08080000, 4, false},
		{"no memory map", false, 0x08000000, 4, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			var wrote bool
			addr := server(t, func(req string) []string {
				switch {
				case strings.HasPrefix(req, "qSupported"):
					if c.mapped {
						return []string{"PacketSize=4000;qXfer:memory-map:read+"}
					}
					return []string{"PacketSize=4000"}
				case req == "?":
					return []string{"S05"}
				case strings.HasPrefix(req, "qXfer:memory-map:read::"):
					return []string{"l" + memMap}
				case strings.HasPrefix(req, "M"):
					wrote = true
					return []string{"OK"}
				}
				return []string{""}
			})
			cl, err := Dial(addr, time.Second)
			if err != nil {
				t.Fatal(err)
			}
			defer cl.Close()
			err = cl.WriteMemory(c.addr, make([]byte, c.n))
			if c.refused {
				if !errors.Is(err, ErrFlashWrite) || wrote {
					t.Fatalf("write at %#x = %v (sent: %v); want ErrFlashWrite and nothing sent", c.addr, err, wrote)
				}
				return
			}
			if err != nil || !wrote {
				t.Fatalf("write at %#x = %v (sent: %v); want it sent", c.addr, err, wrote)
			}
		})
	}
}

// Espressif's OpenOCD describes an Xtensa core by its architecture alone,
// with no registers. The Arm numbering must not be put on it: its "g" reply
// starts with pc, and r0..xpsr would name the wrong values.
func TestADescriptionWithoutRegistersIsNotArm(t *testing.T) {
	for _, c := range []struct {
		name, xml string
		wantErr   bool
	}{
		{"xtensa", `<?xml version="1.0"?><!DOCTYPE target SYSTEM "gdb-target.dtd"><target version="1.0"><architecture>xtensa</architecture></target>`, true},
		{"arm without registers", `<target><architecture>arm</architecture></target>`, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			addr := server(t, func(req string) []string {
				switch {
				case strings.HasPrefix(req, "qSupported"):
					return []string{"PacketSize=4000;qXfer:features:read+"}
				case req == "?":
					return []string{"S05"}
				case strings.HasPrefix(req, "qXfer:features:read:target.xml:"):
					return []string{"l" + c.xml}
				case req == "g":
					return []string{strings.Repeat("2a8c3740", 20)}
				}
				return []string{"E01"}
			})
			cl, err := Dial(addr, time.Second)
			if err != nil {
				t.Fatal(err)
			}
			defer cl.Close()
			regs, err := cl.Registers()
			if c.wantErr {
				if !errors.Is(err, ErrNoRegisterLayout) {
					t.Fatalf("Registers = %v, %v; want ErrNoRegisterLayout", regs, err)
				}
				if err := cl.WriteRegister("pc", 1); !errors.Is(err, ErrNoRegisterLayout) {
					t.Fatalf("WriteRegister = %v; want ErrNoRegisterLayout", err)
				}
				return
			}
			if err != nil || len(regs) == 0 || regs[0].Name != "r0" {
				t.Fatalf("Registers = %v, %v; want the Arm core registers", regs, err)
			}
		})
	}
}
