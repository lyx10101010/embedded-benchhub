package mesh

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/big"
	"net"
	"sync"
	"time"

	"github.com/lyx10101010/embedded-benchhub/internal/config"
)

// The handshake proves to each side that the other has the link's secret.
// It runs inside TLS 1.3, which has no certificate checks: the proof is
// bound to the TLS session by its exporter, so a man in the middle, who
// has a different session on each side, cannot pass a proof on.
const (
	// handshakeTimeout bounds the whole handshake, TLS included.
	handshakeTimeout = 10 * time.Second
	// maxHandshakeLine is the longest handshake message.
	maxHandshakeLine = 1 << 10
	// exporterLabel is the TLS exporter label of the proof.
	exporterLabel = "benchhub mesh v1"
	// roleDialer and roleAcceptor are the side a proof is from, so a
	// proof cannot be sent back to the side that made it.
	roleDialer   = "dialer"
	roleAcceptor = "acceptor"
	// certLifetime is how long a hub's self-signed certificate is valid,
	// and certRenew how old it may get before a new one is made. Nobody
	// checks its dates, only its key; it only has to be a valid
	// certificate.
	certLifetime = 24 * time.Hour
	certRenew    = 12 * time.Hour
)

// peer is one side of a link. ID is the hub ID; in the key-based
// handshake it comes from the certificate, never from a message. The
// rest is what the hub said about itself in its hello or result line.
type peer struct {
	Name, ID string
	WebPort  int
	Proto    int
	Version  string
}

// oldHelloLine is the first message of each side.
type oldHelloLine struct {
	Hub string `json:"hub"`
	ID  string `json:"id"`
}

// proofLine is the second message of each side.
type proofLine struct {
	Proof string `json:"proof"`
}

// errRefused is every refusal of the acceptor, whatever its reason. The
// *refusal that wraps it holds the reason for this hub's log; the dialer
// is told the reason in the result line.
var errRefused = errors.New("mesh handshake refused")

// refusal is the acceptor's reason for a refusal, for this hub's own log.
// It never holds a key, the secret or a proof. pending marks a dialer
// the acceptor answered pending.
type refusal struct {
	why     string
	pending bool
}

// Error returns the refusal with its reason.
func (r *refusal) Error() string { return r.Unwrap().Error() + ": " + r.why }

// Unwrap returns errPending for a pending dialer, else errRefused.
func (r *refusal) Unwrap() error {
	if r.pending {
		return errPending
	}
	return errRefused
}

var oldCert struct {
	mu   sync.Mutex
	tls  tls.Certificate
	made time.Time
}

// oldCertificate returns this process's throwaway certificate, making a new
// one when it is old.
func oldCertificate() (tls.Certificate, error) {
	oldCert.mu.Lock()
	defer oldCert.mu.Unlock()
	if !oldCert.made.IsZero() && time.Since(oldCert.made) < certRenew {
		return oldCert.tls, nil
	}
	pub, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return tls.Certificate{}, err
	}
	serial, err := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 64))
	if err != nil {
		return tls.Certificate{}, err
	}
	now := time.Now()
	tmpl := &x509.Certificate{
		SerialNumber: serial,
		Subject:      pkix.Name{CommonName: "benchhub mesh"},
		NotBefore:    now.Add(-time.Minute),
		NotAfter:     now.Add(certLifetime),
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, pub, key)
	if err != nil {
		return tls.Certificate{}, err
	}
	oldCert.tls = tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key}
	oldCert.made = now
	return oldCert.tls, nil
}

// oldTLSConfig is the TLS 1.3 configuration of the acceptor (server) or the
// dialer. The dialer checks no certificate: the proof authenticates the
// peer.
func oldTLSConfig(server bool) (*tls.Config, error) {
	cfg := &tls.Config{MinVersion: tls.VersionTLS13, MaxVersion: tls.VersionTLS13}
	if server {
		c, err := oldCertificate()
		if err != nil {
			return nil, err
		}
		cfg.Certificates = []tls.Certificate{c}
	} else {
		cfg.InsecureSkipVerify = true
	}
	return cfg, nil
}

// proof is HMAC-SHA256(secret, role ‖ dialer name ‖ dialer ID ‖ acceptor
// name ‖ acceptor ID ‖ ekm), each ‖ one zero byte.
func proof(secret []byte, role string, dialer, acceptor peer, ekm []byte) []byte {
	m := hmac.New(sha256.New, secret)
	for _, s := range []string{role, dialer.Name, dialer.ID, acceptor.Name, acceptor.ID} {
		m.Write([]byte(s))
		m.Write([]byte{0})
	}
	m.Write(ekm)
	return m.Sum(nil)
}

// exporter is the keying material that binds a proof to the TLS session.
func exporter(tc *tls.Conn) ([]byte, error) {
	st := tc.ConnectionState()
	return st.ExportKeyingMaterial(exporterLabel, nil, 32)
}

// readLine reads one line of at most max bytes, without the newline. It
// reads a byte at a time, so nothing after the line is consumed: the
// connection carries yamux once the handshake is done.
func readLine(r io.Reader, max int) ([]byte, error) {
	var line []byte
	b := make([]byte, 1)
	for {
		if _, err := io.ReadFull(r, b); err != nil {
			return nil, err
		}
		if b[0] == '\n' {
			return line, nil
		}
		if len(line) >= max {
			return nil, fmt.Errorf("a message longer than %d bytes", max)
		}
		line = append(line, b[0])
	}
}

// writeLine writes v as one JSON line.
func writeLine(w io.Writer, v any) error {
	b, err := json.Marshal(v)
	if err != nil {
		return err
	}
	_, err = w.Write(append(b, '\n'))
	return err
}

// readJSON reads one handshake line into v.
func readJSON(r io.Reader, v any) error {
	b, err := readLine(r, maxHandshakeLine)
	if err != nil {
		return err
	}
	// Every message is an object: "null" would decode into nothing and
	// leave v as it was.
	if t := bytes.TrimLeft(b, " \t\r"); len(t) == 0 || t[0] != '{' {
		return errors.New("a malformed message")
	}
	if err := json.Unmarshal(b, v); err != nil {
		return errors.New("a malformed message")
	}
	return nil
}

// withDeadline bounds the handshake on raw by ctx and handshakeTimeout.
// The returned function lifts the bound.
func withDeadline(ctx context.Context, raw net.Conn) func() {
	deadline := time.Now().Add(handshakeTimeout)
	if d, ok := ctx.Deadline(); ok && d.Before(deadline) {
		deadline = d
	}
	raw.SetDeadline(deadline)
	stop := context.AfterFunc(ctx, func() { raw.SetDeadline(time.Unix(1, 0)) })
	return func() {
		stop()
		raw.SetDeadline(time.Time{})
	}
}

// oldDialHandshake runs the dialer's side on raw: TLS, then the proofs. self
// is this hub, want the name the link expects the other hub to have, and
// secret the link's secret. On success the TLS connection carries the
// link; on failure the caller closes raw.
func oldDialHandshake(ctx context.Context, raw net.Conn, self peer, want string, secret []byte) (*tls.Conn, peer, error) {
	defer withDeadline(ctx, raw)()
	cfg, err := oldTLSConfig(false)
	if err != nil {
		return nil, peer{}, err
	}
	tc := tls.Client(raw, cfg)
	if err := tc.HandshakeContext(ctx); err != nil {
		return nil, peer{}, fmt.Errorf("mesh handshake: TLS: %w", err)
	}
	if err := writeLine(tc, oldHelloLine{Hub: self.Name, ID: self.ID}); err != nil {
		return nil, peer{}, fmt.Errorf("mesh handshake: %w", err)
	}
	var h oldHelloLine
	if err := readJSON(tc, &h); err != nil {
		return nil, peer{}, fmt.Errorf("mesh handshake: reading the other hub's name: %w", err)
	}
	if h.Hub != want {
		got := h.Hub
		if config.CheckHubName(got) != nil {
			got = fmt.Sprintf("%.40q", got)
		}
		return nil, peer{}, &refusedError{fmt.Sprintf("expected %s, got %s", want, got)}
	}
	if !idPattern.MatchString(h.ID) {
		return nil, peer{}, errors.New("mesh handshake: the other hub sent a malformed ID")
	}
	acceptor := peer{Name: h.Hub, ID: h.ID}
	ekm, err := exporter(tc)
	if err != nil {
		return nil, peer{}, err
	}
	mine := proof(secret, roleDialer, self, acceptor, ekm)
	if err := writeLine(tc, proofLine{Proof: base64.RawURLEncoding.EncodeToString(mine)}); err != nil {
		return nil, peer{}, fmt.Errorf("mesh handshake: %w", err)
	}
	var p proofLine
	if err := readJSON(tc, &p); err != nil {
		return nil, peer{}, fmt.Errorf("mesh handshake: reading the other hub's proof: %w", err)
	}
	theirs, err := base64.RawURLEncoding.DecodeString(p.Proof)
	if err != nil || !hmac.Equal(theirs, proof(secret, roleAcceptor, self, acceptor, ekm)) {
		return nil, peer{}, &refusedError{"the other hub does not have this link's secret"}
	}
	return tc, acceptor, nil
}

// oldAcceptHandshake runs the acceptor's side on raw for a dialer whose
// upgrade request claimed the name claimed. secretFor gives the secret of
// an enabled link to a hub. Every refusal looks the same to the dialer:
// this side always answers the dialer's hello, reads its proof, and then
// sends nothing. The error, a *refusal, says why for this hub's own log.
func oldAcceptHandshake(ctx context.Context, raw net.Conn, self peer, claimed string, secretFor func(hub string) ([]byte, bool)) (*tls.Conn, peer, error) {
	defer withDeadline(ctx, raw)()
	cfg, err := oldTLSConfig(true)
	if err != nil {
		return nil, peer{}, err
	}
	tc := tls.Server(raw, cfg)
	if err := tc.HandshakeContext(ctx); err != nil {
		return nil, peer{}, &refusal{why: "TLS: " + err.Error()}
	}
	var h oldHelloLine
	if err := readJSON(tc, &h); err != nil {
		return nil, peer{}, &refusal{why: "reading its name: " + err.Error()}
	}
	if err := writeLine(tc, oldHelloLine{Hub: self.Name, ID: self.ID}); err != nil {
		return nil, peer{}, &refusal{why: err.Error()}
	}
	var p proofLine
	if err := readJSON(tc, &p); err != nil {
		return nil, peer{}, &refusal{why: "reading its proof: " + err.Error()}
	}
	dialer := peer{Name: h.Hub, ID: h.ID}

	// Every check runs, and the HMAC is computed with a stand-in key
	// when there is no link, so a refusal takes as long whatever its
	// reason.
	var why string
	secret, ok := secretFor(dialer.Name)
	switch {
	case self.Name == "":
		why = "this hub has no mesh name"
	case dialer.Name != claimed:
		why = "its name differs from the one it connected with"
	case config.CheckHubName(dialer.Name) != nil || !idPattern.MatchString(dialer.ID):
		why = "a malformed name or ID"
	case dialer.Name == self.Name:
		why = "it has this hub's name"
	case dialer.ID == self.ID:
		why = "it has this hub's ID"
	case !ok:
		why = "no enabled link to that hub"
	}
	if !ok {
		secret = make([]byte, config.MinLinkSecretBytes)
	}
	ekm, err := exporter(tc)
	if err != nil {
		return nil, peer{}, &refusal{why: err.Error()}
	}
	theirs, derr := base64.RawURLEncoding.DecodeString(p.Proof)
	good := hmac.Equal(theirs, proof(secret, roleDialer, dialer, self, ekm))
	if why == "" && (derr != nil || !good) {
		why = "wrong proof: the secrets differ"
	}
	if why != "" {
		return nil, peer{}, &refusal{why: why}
	}
	mine := proof(secret, roleAcceptor, dialer, self, ekm)
	if err := writeLine(tc, proofLine{Proof: base64.RawURLEncoding.EncodeToString(mine)}); err != nil {
		return nil, peer{}, &refusal{why: err.Error()}
	}
	return tc, dialer, nil
}

// The key-based handshake: each hub is known by its Ed25519 key, and the
// hub ID is a hash of it. Both sides present a self-signed certificate of
// their key over mutual TLS 1.3; TLS proves that each holds its key, so
// the ID needs no further proof and never travels in a message.
const (
	// resultAccepted, resultPending and resultRefused are the acceptor's
	// answers.
	resultAccepted = "accepted"
	resultPending  = "pending"
	resultRefused  = "refused"
	// maxReasonText bounds a refusal's reason in messages and logs.
	maxReasonText = 200
	// maxVersionText bounds a hub's version string.
	maxVersionText = 64
	// maxCachedCerts bounds the certificate cache. A process has one key;
	// only tests use many.
	maxCachedCerts = 16
)

// helloLine is the dialer's message after TLS. It has no ID: the ID is
// the hash of the key in the dialer's certificate.
type helloLine struct {
	Name    string `json:"name"`
	WebPort int    `json:"web_port"`
	Proto   int    `json:"proto"`
	Version string `json:"version"`
}

// resultLine is the acceptor's answer to a hello.
type resultLine struct {
	Result  string `json:"result"`
	Reason  string `json:"reason,omitempty"`
	Name    string `json:"name"`
	WebPort int    `json:"web_port"`
	Proto   int    `json:"proto"`
	Version string `json:"version"`
}

// decision is the acceptor's answer to a dialer: Result is one of
// resultAccepted, resultPending and resultRefused, Reason says why a
// refusal happened.
type decision struct{ Result, Reason string }

// errPending is a link the acceptor knows nothing about yet: it records
// the dialer as a request, and an admin there decides.
var errPending = errors.New("mesh link pending")

// pendingError is the dialer's view of a pending answer. name is the
// acceptor's name when it presented a valid one.
type pendingError struct{ name string }

// Error says who has not accepted this hub yet.
func (e *pendingError) Error() string {
	return orOtherHub(e.name) + " has not accepted this hub yet"
}

// Unwrap returns errPending.
func (e *pendingError) Unwrap() error { return errPending }

// wrongIDError is a hub whose certificate does not have the key the link
// expects: another hub at that address, or a man in the middle. got is
// the ID it has, empty when it has no Ed25519 key at all; problem says
// what is wrong with a certificate chain that is not a hub's.
type wrongIDError struct{ got, problem string }

// Error says that the hub at the address is not the one wanted.
func (e *wrongIDError) Error() string {
	if e.problem != "" {
		return "the hub there presented " + e.problem
	}
	if e.got == "" {
		return "the hub there presented no hub key"
	}
	return fmt.Sprintf("the hub there has another ID (%s)", config.ShortHubID(e.got))
}

// orOtherHub returns name, or "the other hub" when it is empty.
func orOtherHub(name string) string {
	if name == "" {
		return "the other hub"
	}
	return name
}

// dialHandshake runs the dialer's side on raw: mutual TLS with key, which
// fails unless the other hub's key has the ID wantID, then hello and the
// answer. Only an accepted answer gives a connection. A pending answer is
// a *pendingError, a refusal or another protocol a *refusedError, and a
// wrong key a *wrongIDError; after an answer, the peer holds what the
// other hub said about itself. On failure the caller closes raw.
func dialHandshake(ctx context.Context, raw net.Conn, key ed25519.PrivateKey, wantID string, hello helloLine) (*tls.Conn, peer, error) {
	defer withDeadline(ctx, raw)()
	cfg, err := dialerConfig(key, wantID)
	if err != nil {
		return nil, peer{}, err
	}
	tc := tls.Client(raw, cfg)
	if err := tc.HandshakeContext(ctx); err != nil {
		var w *wrongIDError
		if errors.As(err, &w) {
			return nil, peer{}, w
		}
		return nil, peer{}, fmt.Errorf("mesh handshake: TLS: %w", err)
	}
	// The hello goes out only now that TLS has shown the other side holds
	// the key of wantID.
	if err := writeLine(tc, hello); err != nil {
		return nil, peer{}, fmt.Errorf("mesh handshake: %w", err)
	}
	var r resultLine
	if err := readJSON(tc, &r); err != nil {
		return nil, peer{}, fmt.Errorf("mesh handshake: reading the other hub's answer: %w", err)
	}
	// A bad web port only matters for a link that comes up: a pending or
	// refused answer is still told as one, without the port.
	port := r.WebPort
	if !validPort(port) {
		port = 0
	}
	p := peer{Name: validName(r.Name), ID: wantID, WebPort: port, Proto: r.Proto, Version: printable(r.Version, maxVersionText)}
	who := orOtherHub(p.Name)
	switch r.Result {
	case resultAccepted:
		if !validPort(r.WebPort) {
			return nil, p, errors.New("mesh handshake: the other hub sent a malformed answer")
		}
		if r.Proto != hello.Proto {
			return nil, p, &refusedError{fmt.Sprintf("%s speaks mesh protocol %d; this hub speaks protocol %d", who, r.Proto, hello.Proto)}
		}
		if p.Name == "" {
			return nil, p, &refusedError{"the other hub presented a malformed name"}
		}
		return tc, p, nil
	case resultPending:
		return nil, p, &pendingError{name: p.Name}
	case resultRefused:
		msg := who + " refused the link"
		if reason := printable(r.Reason, maxReasonText); reason != "" {
			msg += ": " + reason
		}
		return nil, p, &refusedError{msg}
	}
	return nil, p, fmt.Errorf("mesh handshake: %s gave an unknown answer %q", who, printable(r.Result, 16))
}

// acceptHandshake runs the acceptor's side on raw: mutual TLS with key,
// then it reads the dialer's hello, asks decide, and answers with self.
// decide gets the ID from the dialer's certificate and the rest from its
// hello, the name as sent: decide checks it. Only an accepted dialer gives
// a connection. Otherwise the error is a *refusal, for which
// errors.Is(err, errPending) tells a pending dialer, and the peer holds
// the dialer once its hello was read, with its name only if valid. On
// failure the caller closes raw.
func acceptHandshake(ctx context.Context, raw net.Conn, key ed25519.PrivateKey, self helloLine, decide func(p peer) decision) (*tls.Conn, peer, error) {
	defer withDeadline(ctx, raw)()
	cfg, err := acceptorConfig(key)
	if err != nil {
		return nil, peer{}, err
	}
	tc := tls.Server(raw, cfg)
	if err := tc.HandshakeContext(ctx); err != nil {
		return nil, peer{}, &refusal{why: "TLS: " + err.Error()}
	}
	// The ID is that of the certificate TLS checked the dialer's key
	// against, read from the finished connection rather than kept from
	// the callback.
	var id string
	if pc := tc.ConnectionState().PeerCertificates; len(pc) == 1 {
		if pub, ok := pc[0].PublicKey.(ed25519.PublicKey); ok {
			id = config.HubIDOf(pub)
		}
	}
	if id == "" {
		return nil, peer{}, &refusal{why: "TLS: no hub key"}
	}
	var h helloLine
	if err := readJSON(tc, &h); err != nil {
		return nil, peer{}, &refusal{why: "reading its hello: " + err.Error()}
	}
	if !validPort(h.WebPort) {
		return nil, peer{}, &refusal{why: "reading its hello: a malformed message"}
	}
	p := peer{Name: h.Name, ID: id, WebPort: h.WebPort, Proto: h.Proto, Version: printable(h.Version, maxVersionText)}
	d := decide(p)
	p.Name = validName(p.Name)
	res := resultLine{Result: d.Result, Name: self.Name, WebPort: self.WebPort, Proto: self.Proto, Version: self.Version}
	if d.Result != resultAccepted && d.Result != resultPending {
		res.Result, res.Reason = resultRefused, printable(d.Reason, maxReasonText)
	}
	if err := writeLine(tc, res); err != nil {
		return nil, p, &refusal{why: "answering: " + err.Error()}
	}
	switch res.Result {
	case resultAccepted:
		return tc, p, nil
	case resultPending:
		return nil, p, &refusal{why: "no link to it yet", pending: true}
	}
	return nil, p, &refusal{why: res.Reason}
}

// validName returns name if it is a valid hub name, else "": a name from
// another hub goes into messages and logs only when valid.
func validName(name string) string {
	if config.CheckHubName(name) != nil {
		return ""
	}
	return name
}

// validPort reports whether port is a TCP port, or 0 for none.
func validPort(port int) bool { return port >= 0 && port <= 65535 }

// certs caches the certificate of each key, by its public key.
var certs struct {
	mu    sync.Mutex
	byKey map[string]*keyCert
}

// keyCert is a cached certificate and when it was made.
type keyCert struct {
	tls  tls.Certificate
	made time.Time
}

// certificateOf returns the self-signed certificate of key, making a new
// one when the cached one is past half its life. Nobody checks its
// validity, only its key; it only has to be a valid certificate. Errors
// never include the key.
func certificateOf(key ed25519.PrivateKey) (tls.Certificate, error) {
	if len(key) != ed25519.PrivateKeySize {
		return tls.Certificate{}, errors.New("mesh: the hub key is not an Ed25519 key")
	}
	pub := key.Public().(ed25519.PublicKey)
	certs.mu.Lock()
	defer certs.mu.Unlock()
	if c := certs.byKey[string(pub)]; c != nil && time.Since(c.made) < certRenew {
		return c.tls, nil
	}
	serial, err := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 64))
	if err != nil {
		return tls.Certificate{}, fmt.Errorf("mesh: making the certificate: %w", err)
	}
	now := time.Now()
	tmpl := &x509.Certificate{
		SerialNumber: serial,
		Subject:      pkix.Name{CommonName: "benchhub mesh " + config.HubIDOf(pub)},
		NotBefore:    now.Add(-time.Minute),
		NotAfter:     now.Add(certLifetime),
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth, x509.ExtKeyUsageClientAuth},
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, pub, key)
	if err != nil {
		return tls.Certificate{}, errors.New("mesh: cannot make the certificate of the hub key")
	}
	if certs.byKey == nil || len(certs.byKey) >= maxCachedCerts {
		certs.byKey = make(map[string]*keyCert)
	}
	c := &keyCert{tls: tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key}, made: now}
	certs.byKey[string(pub)] = c
	return c.tls, nil
}

// keyTLS is the TLS 1.3 configuration both sides share. Session tickets
// are off: a resumed session would skip the certificates.
func keyTLS(key ed25519.PrivateKey) (*tls.Config, error) {
	c, err := certificateOf(key)
	if err != nil {
		return nil, err
	}
	return &tls.Config{
		MinVersion:             tls.VersionTLS13,
		MaxVersion:             tls.VersionTLS13,
		Certificates:           []tls.Certificate{c},
		SessionTicketsDisabled: true,
	}, nil
}

// acceptorConfig is the TLS configuration of the acceptor. It requires a
// certificate of one Ed25519 key, and refuses any other during the
// handshake; TLS then checks that the dialer holds the key.
func acceptorConfig(key ed25519.PrivateKey) (*tls.Config, error) {
	cfg, err := keyTLS(key)
	if err != nil {
		return nil, err
	}
	cfg.ClientAuth = tls.RequireAnyClientCert
	cfg.VerifyPeerCertificate = func(raw [][]byte, _ [][]*x509.Certificate) error {
		if _, problem := idOfChain(raw); problem != "" {
			return errors.New(problem)
		}
		return nil
	}
	return cfg, nil
}

// dialerConfig is the TLS configuration of the dialer. There is no
// certificate authority: the only check is that the other hub's key has
// the ID wantID, which fails the handshake with a *wrongIDError before
// the dialer says anything.
func dialerConfig(key ed25519.PrivateKey, wantID string) (*tls.Config, error) {
	cfg, err := keyTLS(key)
	if err != nil {
		return nil, err
	}
	cfg.InsecureSkipVerify = true
	cfg.VerifyConnection = func(cs tls.ConnectionState) error {
		raw := make([][]byte, len(cs.PeerCertificates))
		for i, c := range cs.PeerCertificates {
			raw[i] = c.Raw
		}
		id, problem := idOfChain(raw)
		if problem != "" || id != wantID {
			return &wrongIDError{got: id, problem: problem}
		}
		return nil
	}
	return cfg, nil
}

// idOfChain returns the hub ID of a peer's certificates, which must be
// exactly one, of an Ed25519 key. Otherwise problem says what is wrong,
// and id is the leaf's ID when the leaf has a hub key.
func idOfChain(raw [][]byte) (id, problem string) {
	if len(raw) == 0 {
		return "", "no certificate"
	}
	c, err := x509.ParseCertificate(raw[0])
	if err != nil {
		return "", "a malformed certificate"
	}
	if pub, ok := c.PublicKey.(ed25519.PublicKey); ok {
		id = config.HubIDOf(pub)
	} else {
		return "", "no hub key"
	}
	if len(raw) != 1 {
		return id, fmt.Sprintf("%d certificates instead of one", len(raw))
	}
	return id, ""
}

// decideLink is the acceptor's decision on a dialer p, in this order:
// its ID and name must not be this hub's (self), its name valid, its
// protocol the same, and its ID not ignored. A dialer with no link here
// is pending, so an admin can add it; one whose link is off is refused.
// link reports whether there is a link with an ID, and whether it is off.
func decideLink(self, p peer, ignored func(id string) bool, link func(id string) (off, ok bool)) decision {
	refused := func(why string) decision { return decision{resultRefused, why} }
	switch {
	case p.ID == self.ID:
		return refused("it has this hub's ID")
	case config.CheckHubName(p.Name) != nil:
		return refused("a malformed name")
	case p.Name == self.Name:
		return refused("it has this hub's name")
	case p.Proto != self.Proto:
		return refused(fmt.Sprintf("another mesh protocol (%d)", p.Proto))
	case ignored(p.ID):
		return refused("this hub does not accept links from it")
	}
	off, ok := link(p.ID)
	switch {
	case !ok:
		return decision{Result: resultPending}
	case off:
		return refused("the link is off here")
	}
	return decision{Result: resultAccepted}
}
