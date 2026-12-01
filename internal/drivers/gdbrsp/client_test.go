package gdbrsp

import (
	"bufio"
	"encoding/hex"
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
