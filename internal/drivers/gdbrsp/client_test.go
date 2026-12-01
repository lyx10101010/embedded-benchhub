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
// replies gives for it, acknowledging as GDB servers do.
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
			for _, p := range replies(strings.TrimSuffix(req, "#")) {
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
