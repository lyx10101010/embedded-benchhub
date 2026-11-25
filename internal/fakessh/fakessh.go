// Package fakessh runs an in-process SSH server with a tiny shell, standing
// in for a board's SSH login in tests and demos.
package fakessh

import (
	"crypto/ed25519"
	"crypto/rand"
	"fmt"
	"io"
	"net"
	"strings"
	"sync"
	"sync/atomic"

	"golang.org/x/crypto/ssh"
)

// Prompt is the shell prompt of the fake board.
const Prompt = "root@sshdev:~# "

// Server is a running fake SSH server.
type Server struct {
	// Addr is host:port to dial.
	Addr string
	// Fingerprint is the host key fingerprint ("SHA256:...").
	Fingerprint string

	ln       net.Listener
	config   *ssh.ServerConfig
	breaks   atomic.Int32
	sessions atomic.Int32
	mu       sync.Mutex
	conns    []net.Conn
	closed   bool
}

// Start listens on a random localhost port and accepts user/password.
func Start(user, password string) (*Server, error) {
	_, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return nil, err
	}
	signer, err := ssh.NewSignerFromKey(key)
	if err != nil {
		return nil, err
	}
	return StartWithKey(user, password, signer)
}

// StartWithKey is Start with a given host key, to simulate a reinstalled
// board (new key) or the same board coming back (same key).
func StartWithKey(user, password string, hostKey ssh.Signer) (*Server, error) {
	cfg := &ssh.ServerConfig{
		PasswordCallback: func(c ssh.ConnMetadata, pw []byte) (*ssh.Permissions, error) {
			if c.User() == user && string(pw) == password {
				return nil, nil
			}
			return nil, fmt.Errorf("access denied")
		},
	}
	cfg.AddHostKey(hostKey)
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return nil, err
	}
	s := &Server{Addr: ln.Addr().String(), Fingerprint: ssh.FingerprintSHA256(hostKey.PublicKey()), ln: ln, config: cfg}
	go s.accept()
	return s, nil
}

// Breaks reports how many break requests arrived.
func (s *Server) Breaks() int { return int(s.breaks.Load()) }

// Sessions reports how many shells were started.
func (s *Server) Sessions() int { return int(s.sessions.Load()) }

// DropAll cuts every connection, like a board that rebooted.
func (s *Server) DropAll() {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, c := range s.conns {
		_ = c.Close()
	}
	s.conns = nil
}

// Close stops the server.
func (s *Server) Close() {
	s.mu.Lock()
	s.closed = true
	s.mu.Unlock()
	_ = s.ln.Close()
	s.DropAll()
}

func (s *Server) accept() {
	for {
		c, err := s.ln.Accept()
		if err != nil {
			return
		}
		s.mu.Lock()
		if s.closed {
			s.mu.Unlock()
			_ = c.Close()
			return
		}
		s.conns = append(s.conns, c)
		s.mu.Unlock()
		go s.serve(c)
	}
}

func (s *Server) serve(c net.Conn) {
	conn, chans, reqs, err := ssh.NewServerConn(c, s.config)
	if err != nil {
		_ = c.Close()
		return
	}
	defer conn.Close()
	go ssh.DiscardRequests(reqs)
	for nc := range chans {
		if nc.ChannelType() != "session" {
			_ = nc.Reject(ssh.UnknownChannelType, "only sessions")
			continue
		}
		ch, requests, err := nc.Accept()
		if err != nil {
			continue
		}
		go s.session(ch, requests)
	}
}

func (s *Server) session(ch ssh.Channel, requests <-chan *ssh.Request) {
	defer ch.Close()
	started := false
	for req := range requests {
		switch req.Type {
		case "pty-req", "env", "window-change":
			_ = req.Reply(true, nil)
		case "break":
			s.breaks.Add(1)
			_ = req.Reply(true, nil)
			_, _ = io.WriteString(ch, "^Break\r\n"+Prompt)
		case "shell":
			_ = req.Reply(true, nil)
			if !started {
				started = true
				s.sessions.Add(1)
				go func() {
					shell(ch)
					_ = ch.Close()
				}()
			}
		default:
			_ = req.Reply(false, nil)
		}
	}
}

// shell echoes input and answers a few commands, like a busybox login.
func shell(ch ssh.Channel) {
	_, _ = io.WriteString(ch, "\r\nBusyBox v1.36.1 (fake ssh) built-in shell (ash)\r\n\r\n"+Prompt)
	var line []byte
	buf := make([]byte, 256)
	for {
		n, err := ch.Read(buf)
		if err != nil {
			return
		}
		for _, b := range buf[:n] {
			switch b {
			case '\r', '\n':
				cmd := strings.TrimSpace(string(line))
				line = line[:0]
				_, _ = io.WriteString(ch, "\r\n")
				if cmd == "exit" {
					return
				}
				_, _ = io.WriteString(ch, answer(cmd)+Prompt)
			case 0x03:
				line = line[:0]
				_, _ = io.WriteString(ch, "^C\r\n"+Prompt)
			case 0x7f, 0x08:
				if len(line) > 0 {
					line = line[:len(line)-1]
					_, _ = io.WriteString(ch, "\b \b")
				}
			default:
				line = append(line, b)
				_, _ = ch.Write([]byte{b})
			}
		}
	}
}

func answer(cmd string) string {
	switch {
	case cmd == "":
		return ""
	case cmd == "uname -a":
		return "Linux sshdev 6.1.0 #1 SMP aarch64 GNU/Linux\r\n"
	case strings.HasPrefix(cmd, "printf "):
		return strings.TrimPrefix(cmd, "printf ")
	case strings.HasPrefix(cmd, "echo "):
		return strings.TrimPrefix(cmd, "echo ") + "\r\n"
	}
	return "-sh: " + cmd + ": not found\r\n"
}
