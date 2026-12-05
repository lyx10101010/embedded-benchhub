package mesh

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"math/big"
	"net"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/lyx10101010/embedded-benchhub/internal/config"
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

// acceptOn runs oldAcceptHandshake for lab-b on c, which a dialer claiming
// claimed reaches.
func acceptOn(c net.Conn, claimed string) <-chan acceptResult {
	ch := make(chan acceptResult, 1)
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_, p, err := oldAcceptHandshake(ctx, c, acceptorPeer, claimed, secretOf)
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
	cfg, err := oldTLSConfig(false)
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
	b, _ := json.Marshal(oldHelloLine{Hub: dialerPeer.Name, ID: dialerPeer.ID})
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
	var h oldHelloLine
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
	_, got, err := oldDialHandshake(ctx, d, dialerPeer, "lab-b", keyAB)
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
	_, got, err := oldDialHandshake(ctx, d, dialerPeer, "lab-b", bytes.Repeat([]byte{9}, 32))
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
	if _, _, err := oldDialHandshake(ctx, d, dialerPeer, "lab-b", keyAB); err == nil {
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
		scfg, err := oldTLSConfig(true)
		if err != nil {
			return
		}
		ccfg, err := oldTLSConfig(false)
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
	_, got, err := oldDialHandshake(ctx, d, dialerPeer, "lab-b", keyAB)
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
		{"unknown hub", self, peer{Name: "lab-x", ID: id(9)}, "lab-x", keyAB},
		{"own name", self, peer{Name: "lab-b", ID: id(9)}, "lab-b", keyAB},
		{"own id", self, peer{Name: "lab-a", ID: self.ID}, "lab-a", keyAB},
		{"empty own name", peer{Name: "", ID: self.ID}, dialerPeer, "lab-a", keyAB},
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
				_, p, err := oldAcceptHandshake(ctx, a, c.self, c.claimed, lookup)
				a.Close()
				ch <- acceptResult{p, err}
			}()
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			want := c.self.Name
			_, _, derr := oldDialHandshake(ctx, d, c.dialer, want, c.key)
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
		oldAcceptHandshake(ctx, a, peer{Name: "lab-x", ID: id(5)}, "lab-a", secretOf)
		a.Close()
	}()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_, _, err := oldDialHandshake(ctx, d, dialerPeer, "lab-b", keyAB)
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
		"dialer":   proof(keyAB, roleDialer, peer{Name: "lab-c", ID: id(1)}, acceptorPeer, ekm),
		"acceptor": proof(keyAB, roleDialer, dialerPeer, peer{Name: "lab-b", ID: id(3)}, ekm),
		"ekm":      proof(keyAB, roleDialer, dialerPeer, acceptorPeer, bytes.Repeat([]byte{2}, 32)),
		// The separator keeps "lab-a"+"b..." apart from "lab-ab"+"...".
		"boundary": proof(keyAB, roleDialer, peer{Name: "lab-a" + id(1)[:1], ID: id(1)[1:]}, acceptorPeer, ekm),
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
		cfg, err := oldTLSConfig(server)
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

// The key-based handshake.

// connPair returns the two ends of a loopback TCP connection. Unlike
// net.Pipe it buffers, as a link's WebSocket does: with net.Pipe a side
// that gives up in the middle of the other's TLS flight blocks on its
// alert.
func connPair(t *testing.T) (net.Conn, net.Conn) {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	accepted := make(chan net.Conn, 1)
	go func() {
		c, err := l.Accept()
		if err != nil {
			close(accepted)
			return
		}
		accepted <- c
	}()
	d, err := net.Dial("tcp", l.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	a, ok := <-accepted
	if !ok {
		d.Close()
		t.Fatal("no connection accepted")
	}
	t.Cleanup(func() { d.Close(); a.Close() })
	return d, a
}

// meshKey is a fixed hub key for tests.
func meshKey(b byte) ed25519.PrivateKey {
	return ed25519.NewKeyFromSeed(bytes.Repeat([]byte{b}, ed25519.SeedSize))
}

// idOf is the hub ID of key.
func idOf(key ed25519.PrivateKey) string {
	return config.HubIDOf(key.Public().(ed25519.PublicKey))
}

var (
	keyA   = meshKey(1)
	keyB   = meshKey(2)
	helloA = helloLine{Name: "lab-a", WebPort: 7301, Proto: 2, Version: "1.0.0"}
	helloB = helloLine{Name: "lab-b", WebPort: 7302, Proto: 2, Version: "1.0.1"}
)

func answer(d decision) func(peer) decision { return func(peer) decision { return d } }

// keyAcceptor runs acceptHandshake on one end of a pipe and records what
// decide was asked.
type keyAcceptor struct {
	done chan struct{}
	tc   *tls.Conn
	p    peer
	err  error

	mu   sync.Mutex
	seen []peer
}

func startAcceptor(c net.Conn, key ed25519.PrivateKey, self helloLine, decide func(peer) decision) *keyAcceptor {
	a := &keyAcceptor{done: make(chan struct{})}
	go func() {
		defer close(a.done)
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		a.tc, a.p, a.err = acceptHandshake(ctx, c, key, self, func(p peer) decision {
			a.mu.Lock()
			a.seen = append(a.seen, p)
			a.mu.Unlock()
			return decide(p)
		})
		if a.err != nil {
			c.Close()
		}
	}()
	return a
}

func (a *keyAcceptor) wait(t *testing.T) {
	t.Helper()
	select {
	case <-a.done:
	case <-time.After(5 * time.Second):
		t.Fatal("the acceptor did not finish")
	}
}

func (a *keyAcceptor) asked() []peer {
	a.mu.Lock()
	defer a.mu.Unlock()
	return append([]peer(nil), a.seen...)
}

// failedBeforeHello checks that the acceptor gave up during TLS: no
// connection, and decide never asked.
func (a *keyAcceptor) failedBeforeHello(t *testing.T) {
	t.Helper()
	a.wait(t)
	if a.err == nil || a.tc != nil {
		t.Fatalf("acceptor: conn %v, err %v", a.tc, a.err)
	}
	if got := a.asked(); len(got) != 0 {
		t.Fatalf("decide was asked about %+v", got)
	}
	var rf *refusal
	if !errors.As(a.err, &rf) || !strings.HasPrefix(rf.why, "TLS: ") {
		t.Fatalf("acceptor failed after TLS: %v", a.err)
	}
}

func dialAs(c net.Conn, key ed25519.PrivateKey, wantID string) (*tls.Conn, peer, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	return dialHandshake(ctx, c, key, wantID, helloA)
}

// rawClient runs TLS as a dialer would, with cfg, and returns the
// connection for the test to write to.
func rawClient(t *testing.T, c net.Conn, cfg *tls.Config) (*tls.Conn, error) {
	t.Helper()
	c.SetDeadline(time.Now().Add(5 * time.Second))
	tc := tls.Client(c, cfg)
	return tc, tc.Handshake()
}

// ecdsaCert is a self-signed certificate of a P-256 key.
func ecdsaCert(t *testing.T) tls.Certificate {
	t.Helper()
	k, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(1),
		NotBefore:    time.Now().Add(-time.Minute),
		NotAfter:     time.Now().Add(time.Hour),
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &k.PublicKey, k)
	if err != nil {
		t.Fatal(err)
	}
	return tls.Certificate{Certificate: [][]byte{der}, PrivateKey: k}
}

func mustCert(t *testing.T, key ed25519.PrivateKey) tls.Certificate {
	t.Helper()
	c, err := certificateOf(key)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func TestHandshakeAccepted(t *testing.T) {
	d, a := connPair(t)
	acc := startAcceptor(a, keyB, helloB, answer(decision{Result: resultAccepted}))
	tc, got, err := dialAs(d, keyA, idOf(keyB))
	if err != nil {
		t.Fatal(err)
	}
	want := peer{Name: "lab-b", ID: idOf(keyB), WebPort: 7302, Proto: 2, Version: "1.0.1"}
	if got != want {
		t.Fatalf("dialer got %+v, want %+v", got, want)
	}
	acc.wait(t)
	want = peer{Name: "lab-a", ID: idOf(keyA), WebPort: 7301, Proto: 2, Version: "1.0.0"}
	if acc.err != nil || acc.tc == nil || acc.p != want {
		t.Fatalf("acceptor got %+v, %v; want %+v", acc.p, acc.err, want)
	}
	if asked := acc.asked(); len(asked) != 1 || asked[0] != want {
		t.Fatalf("decide was asked about %+v", asked)
	}
	// Nothing after the lines was consumed: the connection goes on.
	go tc.Write([]byte("yamux"))
	buf := make([]byte, 5)
	if _, err := io.ReadFull(acc.tc, buf); err != nil || string(buf) != "yamux" {
		t.Fatalf("after the handshake: %q, %v", buf, err)
	}
}

func TestHandshakeWrongIDAtAddress(t *testing.T) {
	d, a := connPair(t)
	other := meshKey(3)
	acc := startAcceptor(a, other, helloB, answer(decision{Result: resultAccepted}))
	tc, got, err := dialAs(d, keyA, idOf(keyB))
	var w *wrongIDError
	if !errors.As(err, &w) || w.got != idOf(other) || tc != nil || got != (peer{}) {
		t.Fatalf("dialer: %v, %v, %+v", tc, err, got)
	}
	if !strings.Contains(err.Error(), config.ShortHubID(idOf(other))) {
		t.Errorf("error %q does not name the ID found", err)
	}
	// The dialer stopped inside TLS, so the acceptor never read a hello.
	acc.failedBeforeHello(t)
}

func TestHandshakeMITM(t *testing.T) {
	d, r1 := connPair(t)
	r2, a := connPair(t)
	acc := startAcceptor(a, keyB, helloB, func(p peer) decision {
		if p.ID == idOf(keyA) {
			return decision{Result: resultAccepted}
		}
		return decision{Result: resultPending}
	})

	// The relay has its own key and terminates TLS toward each side. It
	// passes on anything the dialer says, and says it is lab-a.
	relay := meshKey(9)
	go func() {
		defer r1.Close()
		cfg, err := acceptorConfig(relay)
		if err != nil {
			return
		}
		toDialer := tls.Server(r1, cfg)
		toDialer.Handshake()
		readLine(toDialer, maxHandshakeLine)
	}()
	go func() {
		defer r2.Close()
		cfg, err := dialerConfig(relay, idOf(keyB))
		if err != nil {
			return
		}
		toAcceptor := tls.Client(r2, cfg)
		if toAcceptor.Handshake() != nil {
			return
		}
		writeLine(toAcceptor, helloA)
		readLine(toAcceptor, maxHandshakeLine)
	}()

	tc, _, err := dialAs(d, keyA, idOf(keyB))
	var w *wrongIDError
	if !errors.As(err, &w) || w.got != idOf(relay) || tc != nil {
		t.Fatalf("dialer through the relay: %v, %v", tc, err)
	}
	acc.wait(t)
	if acc.err == nil || acc.tc != nil {
		t.Fatalf("acceptor through the relay: %v, %v", acc.tc, acc.err)
	}
	// The relay did reach decide, as itself: the check is not vacuous.
	asked := acc.asked()
	if len(asked) != 1 {
		t.Fatalf("decide was asked %d times: %+v", len(asked), asked)
	}
	if asked[0].ID != idOf(relay) {
		t.Fatalf("decide saw %+v: the relay passed on another ID", asked[0])
	}
}

func TestHandshakeNoClientCert(t *testing.T) {
	d, a := connPair(t)
	acc := startAcceptor(a, keyB, helloB, answer(decision{Result: resultAccepted}))
	cfg := &tls.Config{MinVersion: tls.VersionTLS13, MaxVersion: tls.VersionTLS13, InsecureSkipVerify: true}
	if tc, err := rawClient(t, d, cfg); err == nil {
		// TLS 1.3 lets the client finish first; the server's refusal
		// arrives on the next read.
		go writeLine(tc, helloA)
		if line, err := readLine(tc, maxHandshakeLine); err == nil {
			t.Fatalf("a dialer without a certificate got %s", line)
		}
	}
	acc.failedBeforeHello(t)
}

func TestHandshakeNonEd25519ClientCert(t *testing.T) {
	t.Run("dialer with a P-256 key", func(t *testing.T) {
		d, a := connPair(t)
		acc := startAcceptor(a, keyB, helloB, answer(decision{Result: resultAccepted}))
		cfg := &tls.Config{
			MinVersion: tls.VersionTLS13, MaxVersion: tls.VersionTLS13,
			InsecureSkipVerify: true, Certificates: []tls.Certificate{ecdsaCert(t)},
		}
		if tc, err := rawClient(t, d, cfg); err == nil {
			go writeLine(tc, helloA)
			readLine(tc, maxHandshakeLine)
		}
		acc.failedBeforeHello(t)
	})
	t.Run("dialer with two certificates", func(t *testing.T) {
		d, a := connPair(t)
		acc := startAcceptor(a, keyB, helloB, answer(decision{Result: resultAccepted}))
		c := mustCert(t, keyA)
		c.Certificate = append(c.Certificate, mustCert(t, meshKey(4)).Certificate[0])
		cfg := &tls.Config{
			MinVersion: tls.VersionTLS13, MaxVersion: tls.VersionTLS13,
			InsecureSkipVerify: true, Certificates: []tls.Certificate{c},
		}
		if tc, err := rawClient(t, d, cfg); err == nil {
			go writeLine(tc, helloA)
			readLine(tc, maxHandshakeLine)
		}
		acc.failedBeforeHello(t)
	})
	t.Run("acceptor with a P-256 key", func(t *testing.T) {
		d, a := connPair(t)
		go func() {
			defer a.Close()
			a.SetDeadline(time.Now().Add(5 * time.Second))
			tls.Server(a, &tls.Config{
				MinVersion: tls.VersionTLS13, MaxVersion: tls.VersionTLS13,
				Certificates: []tls.Certificate{ecdsaCert(t)}, ClientAuth: tls.RequireAnyClientCert,
			}).Handshake()
		}()
		tc, _, err := dialAs(d, keyA, idOf(keyB))
		var w *wrongIDError
		if !errors.As(err, &w) || w.got != "" || tc != nil {
			t.Fatalf("dialer: %v, %v", tc, err)
		}
	})
	t.Run("acceptor with the right key and a second certificate", func(t *testing.T) {
		d, a := connPair(t)
		c := mustCert(t, keyB)
		c.Certificate = append(c.Certificate, mustCert(t, meshKey(4)).Certificate[0])
		go func() {
			defer a.Close()
			a.SetDeadline(time.Now().Add(5 * time.Second))
			tls.Server(a, &tls.Config{
				MinVersion: tls.VersionTLS13, MaxVersion: tls.VersionTLS13,
				Certificates: []tls.Certificate{c}, ClientAuth: tls.RequireAnyClientCert,
			}).Handshake()
		}()
		tc, _, err := dialAs(d, keyA, idOf(keyB))
		var w *wrongIDError
		if !errors.As(err, &w) || tc != nil {
			t.Fatalf("dialer: %v, %v", tc, err)
		}
		if msg := err.Error(); strings.Contains(msg, "no hub key") || !strings.Contains(msg, "2 certificates") {
			t.Fatalf("error %q", msg)
		}
	})
}

func TestHandshakeTLS12Refused(t *testing.T) {
	for _, cfg := range []func() (*tls.Config, error){
		func() (*tls.Config, error) { return dialerConfig(keyA, idOf(keyB)) },
		func() (*tls.Config, error) { return acceptorConfig(keyB) },
	} {
		c, err := cfg()
		if err != nil {
			t.Fatal(err)
		}
		if c.MinVersion != tls.VersionTLS13 || c.MaxVersion != tls.VersionTLS13 || len(c.Certificates) != 1 {
			t.Fatalf("versions %x-%x, %d certificates", c.MinVersion, c.MaxVersion, len(c.Certificates))
		}
	}
	t.Run("dialer offers TLS 1.2", func(t *testing.T) {
		d, a := connPair(t)
		acc := startAcceptor(a, keyB, helloB, answer(decision{Result: resultAccepted}))
		cfg := &tls.Config{
			MinVersion: tls.VersionTLS12, MaxVersion: tls.VersionTLS12,
			InsecureSkipVerify: true, Certificates: []tls.Certificate{mustCert(t, keyA)},
		}
		if _, err := rawClient(t, d, cfg); err == nil {
			t.Fatal("TLS 1.2 handshake succeeded")
		}
		acc.failedBeforeHello(t)
	})
	t.Run("acceptor offers TLS 1.2", func(t *testing.T) {
		d, a := connPair(t)
		go func() {
			defer a.Close()
			a.SetDeadline(time.Now().Add(5 * time.Second))
			tls.Server(a, &tls.Config{
				MinVersion: tls.VersionTLS12, MaxVersion: tls.VersionTLS12,
				Certificates: []tls.Certificate{mustCert(t, keyB)}, ClientAuth: tls.RequireAnyClientCert,
			}).Handshake()
		}()
		if tc, _, err := dialAs(d, keyA, idOf(keyB)); err == nil || tc != nil {
			t.Fatalf("dialer: %v, %v", tc, err)
		}
	})
}

// helloClient is a dialer with keyA that has finished TLS toward lab-b.
func helloClient(t *testing.T, d net.Conn) *tls.Conn {
	t.Helper()
	cfg, err := dialerConfig(keyA, idOf(keyB))
	if err != nil {
		t.Fatal(err)
	}
	tc, err := rawClient(t, d, cfg)
	if err != nil {
		t.Fatal(err)
	}
	return tc
}

func TestHandshakeOversizeHello(t *testing.T) {
	// A hello of exactly the limit is read.
	d, a := connPair(t)
	acc := startAcceptor(a, keyB, helloB, answer(decision{Result: resultPending}))
	tc := helloClient(t, d)
	b, _ := json.Marshal(helloA)
	line := append(b, bytes.Repeat([]byte(" "), maxHandshakeLine-len(b))...)
	go tc.Write(append(line, '\n'))
	readLine(tc, maxHandshakeLine)
	acc.wait(t)
	if len(acc.asked()) != 1 || !errors.Is(acc.err, errPending) {
		t.Fatalf("a hello of %d bytes: asked %+v, %v", len(line), acc.asked(), acc.err)
	}

	// One byte more is not.
	d, a = connPair(t)
	acc = startAcceptor(a, keyB, helloB, answer(decision{Result: resultAccepted}))
	tc = helloClient(t, d)
	go tc.Write(append(line, ' ', '\n'))
	if got, err := readLine(tc, maxHandshakeLine); err == nil {
		t.Fatalf("an oversize hello got %s", got)
	}
	acc.wait(t)
	if acc.err == nil || acc.tc != nil || len(acc.asked()) != 0 {
		t.Fatalf("an oversize hello: %v, %v, asked %+v", acc.tc, acc.err, acc.asked())
	}
}

func TestHandshakeMalformedHello(t *testing.T) {
	for _, line := range []string{
		"not json",
		`["lab-a"]`,
		`{"name":5}`,
		`{"name":"lab-a"} {}`,
		`{"name":"lab-a","web_port":70000}`,
		`{"name":"lab-a","web_port":-1}`,
		"null",
		` null`,
		`"lab-a"`,
	} {
		t.Run(line, func(t *testing.T) {
			d, a := connPair(t)
			acc := startAcceptor(a, keyB, helloB, answer(decision{Result: resultAccepted}))
			tc := helloClient(t, d)
			go tc.Write([]byte(line + "\n"))
			if got, err := readLine(tc, maxHandshakeLine); err == nil {
				t.Fatalf("got %s", got)
			}
			acc.wait(t)
			if acc.err == nil || acc.tc != nil || len(acc.asked()) != 0 {
				t.Fatalf("%v, %v, asked %+v", acc.tc, acc.err, acc.asked())
			}
		})
	}
}

func TestHandshakeNewerHelloReachesDecide(t *testing.T) {
	// A hub of a later protocol may send more fields; it must still be
	// told why it is refused.
	d, a := connPair(t)
	acc := startAcceptor(a, keyB, helloB, answer(decision{Result: resultRefused, Reason: "another mesh protocol (3)"}))
	tc := helloClient(t, d)
	go tc.Write([]byte(`{"name":"lab-a","proto":3,"web_port":7301,"features":["x"]}` + "\n"))
	b, err := readLine(tc, maxHandshakeLine)
	if err != nil {
		t.Fatal(err)
	}
	var r resultLine
	if err := json.Unmarshal(b, &r); err != nil || r.Result != resultRefused || r.Reason != "another mesh protocol (3)" {
		t.Fatalf("answer %s, %v", b, err)
	}
	acc.wait(t)
	if asked := acc.asked(); len(asked) != 1 || asked[0].Proto != 3 {
		t.Fatalf("decide was asked about %+v", asked)
	}
}

func TestHandshakePending(t *testing.T) {
	d, a := connPair(t)
	acc := startAcceptor(a, keyB, helloB, answer(decision{Result: resultPending}))
	tc, got, err := dialAs(d, keyA, idOf(keyB))
	var pe *pendingError
	if !errors.As(err, &pe) || !errors.Is(err, errPending) || tc != nil {
		t.Fatalf("dialer: %v, %v", tc, err)
	}
	if got.Name != "lab-b" || got.ID != idOf(keyB) || !strings.Contains(err.Error(), "lab-b") {
		t.Fatalf("dialer: %+v, %v", got, err)
	}
	var re *refusedError
	if errors.As(err, &re) {
		t.Fatal("pending is a refusal")
	}
	acc.wait(t)
	if acc.tc != nil || !errors.Is(acc.err, errPending) || errors.Is(acc.err, errRefused) {
		t.Fatalf("acceptor: %v, %v", acc.tc, acc.err)
	}
	asked := acc.asked()
	if len(asked) != 1 || asked[0].ID != idOf(keyA) || asked[0].Name != "lab-a" || asked[0].WebPort != 7301 || asked[0].Proto != 2 {
		t.Fatalf("decide was asked about %+v", asked)
	}
	if acc.p.ID != idOf(keyA) {
		t.Fatalf("acceptor returned %+v", acc.p)
	}
}

func TestHandshakeBadPortKeepsTheAnswer(t *testing.T) {
	// A malformed web port matters only for a link that comes up: a
	// pending or refused answer is still told as such.
	for _, d := range []decision{{Result: resultPending}, {Result: resultRefused, Reason: "the link is off here"}} {
		t.Run(d.Result, func(t *testing.T) {
			dc, a := connPair(t)
			self := helloB
			self.WebPort = 70000
			acc := startAcceptor(a, keyB, self, answer(d))
			tc, got, err := dialAs(dc, keyA, idOf(keyB))
			var pe *pendingError
			var re *refusedError
			switch {
			case tc != nil:
				t.Fatal("a connection")
			case d.Result == resultPending && !errors.As(err, &pe):
				t.Fatalf("want pending: %v", err)
			case d.Result == resultRefused && (!errors.As(err, &re) || !strings.Contains(err.Error(), "the link is off here")):
				t.Fatalf("want refused with the reason: %v", err)
			}
			if got.WebPort != 0 || got.Name != "lab-b" {
				t.Fatalf("peer %+v", got)
			}
			acc.wait(t)
		})
	}
	// An accepted answer with one is refused.
	dc, a := connPair(t)
	self := helloB
	self.WebPort = -1
	startAcceptor(a, keyB, self, answer(decision{Result: resultAccepted}))
	if tc, _, err := dialAs(dc, keyA, idOf(keyB)); err == nil || tc != nil {
		t.Fatalf("accepted with a bad port: %v, %v", tc, err)
	}
}

func TestHandshakeAcceptorClearsInvalidName(t *testing.T) {
	d, a := connPair(t)
	acc := startAcceptor(a, keyB, helloB, answer(decision{Result: resultRefused, Reason: "a malformed name"}))
	tc := helloClient(t, d)
	go writeLine(tc, helloLine{Name: "Lab A\x1b", WebPort: 7301, Proto: 2})
	readLine(tc, maxHandshakeLine)
	acc.wait(t)
	if asked := acc.asked(); len(asked) != 1 || asked[0].Name != "Lab A\x1b" {
		t.Fatalf("decide was asked about %+v", asked)
	}
	if acc.p.Name != "" || acc.p.ID != idOf(keyA) {
		t.Fatalf("returned peer %+v", acc.p)
	}
}

func TestHandshakeRefusedReasonClipped(t *testing.T) {
	d, a := connPair(t)
	reason := "\x1b[2Jbecause " + strings.Repeat("x", 500)
	self := helloB
	self.Name = "lab-b\x1b]0;owned\x07"
	acc := startAcceptor(a, keyB, self, answer(decision{Result: resultRefused, Reason: reason}))
	tc, _, err := dialAs(d, keyA, idOf(keyB))
	var re *refusedError
	if !errors.As(err, &re) || tc != nil || errors.Is(err, errPending) {
		t.Fatalf("dialer: %v, %v", tc, err)
	}
	msg := err.Error()
	if strings.ContainsAny(msg, "\x1b\x07") || strings.Contains(msg, "owned") {
		t.Errorf("unclipped: %q", msg)
	}
	if !strings.Contains(msg, "because xxx") || len([]rune(msg)) > maxReasonText+60 {
		t.Errorf("reason not kept or not clipped (%d runes): %q", len([]rune(msg)), msg)
	}
	acc.wait(t)
	var rf *refusal
	if acc.tc != nil || !errors.As(acc.err, &rf) || errors.Is(acc.err, errPending) {
		t.Fatalf("acceptor: %v, %v", acc.tc, acc.err)
	}
}

func TestHandshakeDialerRefusesOtherProto(t *testing.T) {
	d, a := connPair(t)
	self := helloB
	self.Proto = 3
	acc := startAcceptor(a, keyB, self, answer(decision{Result: resultAccepted}))
	tc, _, err := dialAs(d, keyA, idOf(keyB))
	var re *refusedError
	if !errors.As(err, &re) || tc != nil || !strings.Contains(err.Error(), "3") {
		t.Fatalf("dialer: %v, %v", tc, err)
	}
	acc.wait(t)
}

func TestHandshakeCertificateCachedPerKey(t *testing.T) {
	c1, c2 := mustCert(t, keyA), mustCert(t, keyA)
	if !bytes.Equal(c1.Certificate[0], c2.Certificate[0]) {
		t.Fatal("a second certificate for the same key")
	}
	other := mustCert(t, keyB)
	if bytes.Equal(c1.Certificate[0], other.Certificate[0]) {
		t.Fatal("two keys share a certificate")
	}
	x, err := x509.ParseCertificate(c1.Certificate[0])
	if err != nil {
		t.Fatal(err)
	}
	if pub, ok := x.PublicKey.(ed25519.PublicKey); !ok || !pub.Equal(keyA.Public()) {
		t.Fatalf("certificate key %T", x.PublicKey)
	}
	if life := x.NotAfter.Sub(x.NotBefore); life < certLifetime || life > certLifetime+2*time.Minute {
		t.Fatalf("lifetime %v", life)
	}
	if bytes.Contains(c1.Certificate[0], keyA.Seed()) {
		t.Fatal("the certificate holds the seed")
	}

	// Past half its life it is renewed.
	certs.mu.Lock()
	certs.byKey[string(keyA.Public().(ed25519.PublicKey))].made = time.Now().Add(-certRenew - time.Second)
	certs.mu.Unlock()
	if c3 := mustCert(t, keyA); bytes.Equal(c1.Certificate[0], c3.Certificate[0]) {
		t.Fatal("an old certificate was not renewed")
	}
}

func TestHandshakeDecision(t *testing.T) {
	self := peer{Name: "lab-b", ID: id(2), Proto: 2}
	linked := map[string]bool{id(1): false, id(3): true} // ID → off
	ignored := map[string]bool{id(4): true}
	link := func(id string) (bool, bool) { off, ok := linked[id]; return off, ok }
	isIgnored := func(id string) bool { return ignored[id] }
	cases := []struct {
		p    peer
		want decision
	}{
		// Each case also fails every check below its own, so the order
		// shows.
		{peer{Name: "lab-b!", ID: id(2), Proto: 3}, decision{resultRefused, "it has this hub's ID"}},
		{peer{Name: "Lab-A", ID: id(4), Proto: 3}, decision{resultRefused, "a malformed name"}},
		{peer{Name: "", ID: id(1), Proto: 2}, decision{resultRefused, "a malformed name"}},
		{peer{Name: "lab-b", ID: id(4), Proto: 3}, decision{resultRefused, "it has this hub's name"}},
		{peer{Name: "lab-a", ID: id(4), Proto: 3}, decision{resultRefused, "another mesh protocol (3)"}},
		{peer{Name: "lab-a", ID: id(4), Proto: 2}, decision{resultRefused, "this hub does not accept links from it"}},
		{peer{Name: "lab-x", ID: id(9), Proto: 2}, decision{Result: resultPending}},
		{peer{Name: "lab-c", ID: id(3), Proto: 2}, decision{resultRefused, "the link is off here"}},
		{peer{Name: "lab-a", ID: id(1), Proto: 2}, decision{Result: resultAccepted}},
	}
	for _, c := range cases {
		if got := decideLink(self, c.p, isIgnored, link); got != c.want {
			t.Errorf("%+v: %+v, want %+v", c.p, got, c.want)
		}
	}
}
