package mesh

import (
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
	// certLifetime is how long the throwaway certificate is valid, and
	// certRenew how old it may get before a new one is made. Nobody
	// checks it; it only has to be a valid certificate.
	certLifetime = 24 * time.Hour
	certRenew    = 12 * time.Hour
)

// peer is one side of a link: its hub name and ID.
type peer struct{ Name, ID string }

// helloLine is the first message of each side.
type helloLine struct {
	Hub string `json:"hub"`
	ID  string `json:"id"`
}

// proofLine is the second message of each side.
type proofLine struct {
	Proof string `json:"proof"`
}

// errRefused is every refusal of the acceptor, whatever its reason: the
// other side learns nothing from it.
var errRefused = errors.New("mesh handshake refused")

// refusal is the acceptor's reason for a refusal, for this hub's own log.
// It never holds the secret or a proof.
type refusal struct{ why string }

// Error returns the refusal with its reason.
func (r *refusal) Error() string { return errRefused.Error() + ": " + r.why }

// Unwrap returns errRefused.
func (r *refusal) Unwrap() error { return errRefused }

var cert struct {
	mu   sync.Mutex
	tls  tls.Certificate
	made time.Time
}

// certificate returns this process's throwaway certificate, making a new
// one when it is old.
func certificate() (tls.Certificate, error) {
	cert.mu.Lock()
	defer cert.mu.Unlock()
	if !cert.made.IsZero() && time.Since(cert.made) < certRenew {
		return cert.tls, nil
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
	cert.tls = tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key}
	cert.made = now
	return cert.tls, nil
}

// tlsConfig is the TLS 1.3 configuration of the acceptor (server) or the
// dialer. The dialer checks no certificate: the proof authenticates the
// peer.
func tlsConfig(server bool) (*tls.Config, error) {
	cfg := &tls.Config{MinVersion: tls.VersionTLS13, MaxVersion: tls.VersionTLS13}
	if server {
		c, err := certificate()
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

// dialHandshake runs the dialer's side on raw: TLS, then the proofs. self
// is this hub, want the name the link expects the other hub to have, and
// secret the link's secret. On success the TLS connection carries the
// link; on failure the caller closes raw.
func dialHandshake(ctx context.Context, raw net.Conn, self peer, want string, secret []byte) (*tls.Conn, peer, error) {
	defer withDeadline(ctx, raw)()
	cfg, err := tlsConfig(false)
	if err != nil {
		return nil, peer{}, err
	}
	tc := tls.Client(raw, cfg)
	if err := tc.HandshakeContext(ctx); err != nil {
		return nil, peer{}, fmt.Errorf("mesh handshake: TLS: %w", err)
	}
	if err := writeLine(tc, helloLine{Hub: self.Name, ID: self.ID}); err != nil {
		return nil, peer{}, fmt.Errorf("mesh handshake: %w", err)
	}
	var h helloLine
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

// acceptHandshake runs the acceptor's side on raw for a dialer whose
// upgrade request claimed the name claimed. secretFor gives the secret of
// an enabled link to a hub. Every refusal looks the same to the dialer:
// this side always answers the dialer's hello, reads its proof, and then
// sends nothing. The error, a *refusal, says why for this hub's own log.
func acceptHandshake(ctx context.Context, raw net.Conn, self peer, claimed string, secretFor func(hub string) ([]byte, bool)) (*tls.Conn, peer, error) {
	defer withDeadline(ctx, raw)()
	cfg, err := tlsConfig(true)
	if err != nil {
		return nil, peer{}, err
	}
	tc := tls.Server(raw, cfg)
	if err := tc.HandshakeContext(ctx); err != nil {
		return nil, peer{}, &refusal{"TLS: " + err.Error()}
	}
	var h helloLine
	if err := readJSON(tc, &h); err != nil {
		return nil, peer{}, &refusal{"reading its name: " + err.Error()}
	}
	if err := writeLine(tc, helloLine{Hub: self.Name, ID: self.ID}); err != nil {
		return nil, peer{}, &refusal{err.Error()}
	}
	var p proofLine
	if err := readJSON(tc, &p); err != nil {
		return nil, peer{}, &refusal{"reading its proof: " + err.Error()}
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
		return nil, peer{}, &refusal{err.Error()}
	}
	theirs, derr := base64.RawURLEncoding.DecodeString(p.Proof)
	good := hmac.Equal(theirs, proof(secret, roleDialer, dialer, self, ekm))
	if why == "" && (derr != nil || !good) {
		why = "wrong proof: the secrets differ"
	}
	if why != "" {
		return nil, peer{}, &refusal{why}
	}
	mine := proof(secret, roleAcceptor, dialer, self, ekm)
	if err := writeLine(tc, proofLine{Proof: base64.RawURLEncoding.EncodeToString(mine)}); err != nil {
		return nil, peer{}, &refusal{err.Error()}
	}
	return tc, dialer, nil
}
