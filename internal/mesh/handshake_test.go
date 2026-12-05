package mesh

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/base64"
	"encoding/json"
	"net"
	"testing"
	"time"
)

var (
	dialerPeer   = peer{Name: "lab-a", ID: id(1)}
	acceptorPeer = peer{Name: "lab-b", ID: id(2)}
	keyAB        = bytes.Repeat([]byte{7}, 32)
)

// secretOf is the acceptor's lookup for a hub that has a link to lab-a
// only.
func secretOf(hub string) ([]byte, bool) {
	if hub == "lab-a" {
		return keyAB, true
	}
	return nil, false
}

// pipe returns the two ends of an in-memory connection.
func pipe(t *testing.T) (net.Conn, net.Conn) {
	t.Helper()
	a, b := net.Pipe()
	t.Cleanup(func() { a.Close(); b.Close() })
	return a, b
}

type acceptResult struct {
	p   peer
	err error
}

// acceptOn runs acceptHandshake for lab-b on c, which a dialer claiming
// claimed reaches.
func acceptOn(c net.Conn, claimed string) <-chan acceptResult {
	ch := make(chan acceptResult, 1)
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_, p, err := acceptHandshake(ctx, c, acceptorPeer, claimed, secretOf)
		if err != nil {
			c.Close()
		}
		ch <- acceptResult{p, err}
	}()
	return ch
}

func wait(t *testing.T, ch <-chan acceptResult) acceptResult {
	t.Helper()
	select {
	case r := <-ch:
		return r
	case <-time.After(5 * time.Second):
		t.Fatal("the acceptor did not finish")
		return acceptResult{}
	}
}

// fakeDialer is a dialer written by hand: it runs TLS and sends what the
// test tells it to.
type fakeDialer struct {
	t  *testing.T
	tc *tls.Conn
}

func newFakeDialer(t *testing.T, c net.Conn) *fakeDialer {
	t.Helper()
	cfg, err := tlsConfig(false)
	if err != nil {
		t.Fatal(err)
	}
	tc := tls.Client(c, cfg)
	c.SetDeadline(time.Now().Add(5 * time.Second))
	if err := tc.Handshake(); err != nil {
		t.Fatal(err)
	}
	return &fakeDialer{t: t, tc: tc}
}

func (f *fakeDialer) send(line []byte) {
	f.t.Helper()
	if _, err := f.tc.Write(line); err != nil {
		f.t.Fatal(err)
	}
}

func (f *fakeDialer) hello() []byte {
	b, _ := json.Marshal(helloLine{Hub: dialerPeer.Name, ID: dialerPeer.ID})
	line := append(b, '\n')
	f.send(line)
	return line
}

func (f *fakeDialer) readAcceptor() peer {
	f.t.Helper()
	b, err := readLine(f.tc, maxHandshakeLine)
	if err != nil {
		f.t.Fatal(err)
	}
	var h helloLine
	if err := json.Unmarshal(b, &h); err != nil {
		f.t.Fatal(err)
	}
	return peer{Name: h.Hub, ID: h.ID}
}

func (f *fakeDialer) ekm() []byte {
	f.t.Helper()
	ekm, err := exporter(f.tc)
	if err != nil {
		f.t.Fatal(err)
	}
	return ekm
}

// expectNoProof fails the test if the acceptor answers with its proof,
// which it sends only when it accepted the dialer's.
func (f *fakeDialer) expectNoProof() {
	f.t.Helper()
	if line, err := readLine(f.tc, maxHandshakeLine); err == nil {
		f.t.Fatalf("the acceptor accepted and sent %s", line)
	}
}

func proofLineOf(p []byte) []byte {
	b, _ := json.Marshal(proofLine{Proof: base64.RawURLEncoding.EncodeToString(p)})
	return append(b, '\n')
}

func TestHandshakeProvesBothSides(t *testing.T) {
	d, a := pipe(t)
	res := acceptOn(a, "lab-a")
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_, got, err := dialHandshake(ctx, d, dialerPeer, "lab-b", keyAB)
	if err != nil {
		t.Fatal(err)
	}
	if got != acceptorPeer {
		t.Fatalf("dialer got %+v", got)
	}
	r := wait(t, res)
	if r.err != nil || r.p != dialerPeer {
		t.Fatalf("acceptor got %+v, %v", r.p, r.err)
	}
}

func TestHandshakeWrongSecretRefused(t *testing.T) {
	d, a := pipe(t)
	res := acceptOn(a, "lab-a")
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_, got, err := dialHandshake(ctx, d, dialerPeer, "lab-b", bytes.Repeat([]byte{9}, 32))
	if err == nil || got != (peer{}) {
		t.Fatalf("dialer: %+v, %v", got, err)
	}
	if r := wait(t, res); r.err == nil || r.p != (peer{}) {
		t.Fatalf("acceptor: %+v, %v", r.p, r.err)
	}
}

func TestHandshakeHeaderMustMatchHello(t *testing.T) {
	d, a := pipe(t)
	// The header said lab-a, the hello line says lab-a too, but the
	// acceptor was told another name: refused.
	res := acceptOn(a, "lab-z")
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if _, _, err := dialHandshake(ctx, d, dialerPeer, "lab-b", keyAB); err == nil {
		t.Fatal("dialer: want an error")
	}
	if r := wait(t, res); r.err == nil {
		t.Fatal("acceptor: want an error")
	}
}

func TestManInTheMiddleRefused(t *testing.T) {
	d, r1 := pipe(t)
	r2, a := pipe(t)
	res := acceptOn(a, "lab-a")

	// The relay terminates TLS toward each side and copies the lines.
	go func() {
		defer r1.Close()
		defer r2.Close()
		scfg, err := tlsConfig(true)
		if err != nil {
			return
		}
		ccfg, err := tlsConfig(false)
		if err != nil {
			return
		}
		toDialer := tls.Server(r1, scfg)
		toAcceptor := tls.Client(r2, ccfg)
		hops := []struct{ from, to *tls.Conn }{
			{toDialer, toAcceptor}, // dialer hello
			{toAcceptor, toDialer}, // acceptor hello
			{toDialer, toAcceptor}, // dialer proof
			{toAcceptor, toDialer}, // acceptor proof
		}
		for _, h := range hops {
			line, err := readLine(h.from, maxHandshakeLine)
			if err != nil {
				return
			}
			if _, err := h.to.Write(append(line, '\n')); err != nil {
				return
			}
		}
	}()

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_, got, err := dialHandshake(ctx, d, dialerPeer, "lab-b", keyAB)
	if err == nil || got != (peer{}) {
		t.Fatalf("dialer through the relay: %+v, %v", got, err)
	}
	if r := wait(t, res); r.err == nil || r.p != (peer{}) {
		t.Fatalf("acceptor through the relay: %+v, %v", r.p, r.err)
	}
}

func TestReflectedProofRefused(t *testing.T) {
	d, a := pipe(t)
	res := acceptOn(a, "lab-a")
	f := newFakeDialer(t, d)
	f.hello()
	acc := f.readAcceptor()
	// The acceptor's own proof for this session, sent as the dialer's.
	f.send(proofLineOf(proof(keyAB, roleAcceptor, dialerPeer, acc, f.ekm())))
	f.expectNoProof()
	if r := wait(t, res); r.err == nil || r.p != (peer{}) {
		t.Fatalf("reflected proof accepted: %+v", r.p)
	}
}

func TestReplayedHandshakeRefused(t *testing.T) {
	// A good handshake, recorded.
	d, a := pipe(t)
	res := acceptOn(a, "lab-a")
	f := newFakeDialer(t, d)
	hello := f.hello()
	acc := f.readAcceptor()
	proofLine := proofLineOf(proof(keyAB, roleDialer, dialerPeer, acc, f.ekm()))
	f.send(proofLine)
	if _, err := readLine(f.tc, maxHandshakeLine); err != nil {
		t.Fatalf("no proof from the acceptor: %v", err)
	}
	if r := wait(t, res); r.err != nil {
		t.Fatalf("the recorded handshake failed: %v", r.err)
	}

	// The same lines on a new TLS session.
	d2, a2 := pipe(t)
	res2 := acceptOn(a2, "lab-a")
	f2 := newFakeDialer(t, d2)
	f2.send(hello)
	f2.readAcceptor()
	f2.send(proofLine)
	f2.expectNoProof()
	if r := wait(t, res2); r.err == nil || r.p != (peer{}) {
		t.Fatalf("replayed handshake accepted: %+v", r.p)
	}
}

func TestAcceptorRefusalsAreAlike(t *testing.T) {
	self := acceptorPeer
	cases := []struct {
		name    string
		self    peer
		dialer  peer
		claimed string
		key     []byte
	}{
		{"unknown hub", self, peer{"lab-x", id(9)}, "lab-x", keyAB},
		{"own name", self, peer{"lab-b", id(9)}, "lab-b", keyAB},
		{"own id", self, peer{"lab-a", self.ID}, "lab-a", keyAB},
		{"empty own name", peer{"", self.ID}, dialerPeer, "lab-a", keyAB},
		{"wrong secret", self, dialerPeer, "lab-a", bytes.Repeat([]byte{9}, 32)},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			d, a := pipe(t)
			ch := make(chan acceptResult, 1)
			go func() {
				ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
				defer cancel()
				lookup := func(hub string) ([]byte, bool) {
					if hub == "lab-a" || hub == "lab-b" {
						return keyAB, true
					}
					return nil, false
				}
				_, p, err := acceptHandshake(ctx, a, c.self, c.claimed, lookup)
				a.Close()
				ch <- acceptResult{p, err}
			}()
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			want := c.self.Name
			_, _, derr := dialHandshake(ctx, d, c.dialer, want, c.key)
			if derr == nil {
				t.Fatal("dialer: want an error")
			}
			if r := wait(t, ch); r.err == nil || r.p != (peer{}) {
				t.Fatalf("acceptor: %+v, %v", r.p, r.err)
			}
		})
	}
}

func TestDialerRefusesAnotherName(t *testing.T) {
	d, a := pipe(t)
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		acceptHandshake(ctx, a, peer{"lab-x", id(5)}, "lab-a", secretOf)
		a.Close()
	}()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_, _, err := dialHandshake(ctx, d, dialerPeer, "lab-b", keyAB)
	if err == nil || err.Error() != "expected lab-b, got lab-x" {
		t.Fatalf("err = %v", err)
	}
}

func TestProofBindsEveryField(t *testing.T) {
	ekm := bytes.Repeat([]byte{1}, 32)
	base := proof(keyAB, roleDialer, dialerPeer, acceptorPeer, ekm)
	variants := map[string][]byte{
		"role":     proof(keyAB, roleAcceptor, dialerPeer, acceptorPeer, ekm),
		"secret":   proof(bytes.Repeat([]byte{8}, 32), roleDialer, dialerPeer, acceptorPeer, ekm),
		"dialer":   proof(keyAB, roleDialer, peer{"lab-c", id(1)}, acceptorPeer, ekm),
		"acceptor": proof(keyAB, roleDialer, dialerPeer, peer{"lab-b", id(3)}, ekm),
		"ekm":      proof(keyAB, roleDialer, dialerPeer, acceptorPeer, bytes.Repeat([]byte{2}, 32)),
		// The separator keeps "lab-a"+"b..." apart from "lab-ab"+"...".
		"boundary": proof(keyAB, roleDialer, peer{"lab-a" + id(1)[:1], id(1)[1:]}, acceptorPeer, ekm),
	}
	for name, v := range variants {
		if bytes.Equal(v, base) {
			t.Errorf("changing the %s gives the same proof", name)
		}
	}
	if len(base) != 32 {
		t.Fatalf("proof is %d bytes", len(base))
	}
}

func TestTLSIsVersion13Only(t *testing.T) {
	for _, server := range []bool{true, false} {
		cfg, err := tlsConfig(server)
		if err != nil {
			t.Fatal(err)
		}
		if cfg.MinVersion != tls.VersionTLS13 || cfg.MaxVersion != tls.VersionTLS13 {
			t.Fatalf("server=%v: versions %x-%x", server, cfg.MinVersion, cfg.MaxVersion)
		}
		if server && len(cfg.Certificates) != 1 {
			t.Fatal("server has no certificate")
		}
		if !server && !cfg.InsecureSkipVerify {
			t.Fatal("client checks certificates")
		}
	}
}

func TestBackoff(t *testing.T) {
	want := []time.Duration{1, 2, 4, 8, 16, 32, 60, 60}
	for i, w := range want {
		w *= time.Second
		lo, hi := backoff(i, func() float64 { return 0 }), backoff(i, func() float64 { return 1 })
		min, max := time.Duration(float64(w)*0.8), time.Duration(float64(w)*1.2)
		if lo < min || lo > max || hi < min || hi > max {
			t.Errorf("backoff(%d) = %v..%v, want within %v..%v", i, lo, hi, min, max)
		}
		if lo == hi {
			t.Errorf("backoff(%d) has no jitter", i)
		}
	}
	if d := backoff(1000, func() float64 { return 0.5 }); d != 60*time.Second {
		t.Errorf("backoff(1000) = %v", d)
	}
}
