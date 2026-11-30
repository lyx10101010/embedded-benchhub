// Package updatetest serves a fake benchhub release the way GitHub does,
// for tests of the updater.
package updatetest

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"runtime"
	"strings"
	"sync"
	"testing"

	"github.com/lyx10101010/embedded-benchhub/internal/update"
)

// Server answers the releases API and serves the archives and SHA256SUMS
// of one release. It has archives for windows/amd64, linux/amd64 and the
// platform the test runs on.
type Server struct {
	mu       sync.Mutex
	tag      string
	files    map[string][]byte
	sums     string
	noLatest bool
	asked    int
	srv      *httptest.Server
}

// New serves release tag, whose archives hold program.
func New(t testing.TB, tag string, program []byte) *Server {
	t.Helper()
	s := &Server{tag: tag, files: map[string][]byte{}}
	for _, p := range [][2]string{{"windows", "amd64"}, {"linux", "amd64"}, {runtime.GOOS, runtime.GOARCH}} {
		if p[0] == "windows" {
			s.files[update.AssetName(tag, p[0], p[1])] = Zip(t, "benchhub.exe", program)
		} else {
			s.files[update.AssetName(tag, p[0], p[1])] = TarGz(t, "benchhub", program)
		}
	}
	s.srv = httptest.NewServer(http.HandlerFunc(s.serve))
	t.Cleanup(s.srv.Close)
	return s
}

// URL is the base of the fake API, for update.Client.API.
func (s *Server) URL() string { return s.srv.URL }

// Client returns a client of the fake.
func (s *Server) Client() *update.Client {
	return &update.Client{API: s.srv.URL, HTTP: s.srv.Client()}
}

// Asked counts the requests for the latest release.
func (s *Server) Asked() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.asked
}

// SetSums replaces SHA256SUMS with text.
func (s *Server) SetSums(text string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.sums = text
}

// SetNoRelease makes the API answer as for a repository without releases.
func (s *Server) SetNoRelease(none bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.noLatest = none
}

func (s *Server) serve(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	defer s.mu.Unlock()
	switch {
	case r.URL.Path == "/repos/"+update.Repo+"/releases/latest":
		s.asked++
		if s.noLatest {
			http.Error(w, `{"message":"Not Found"}`, http.StatusNotFound)
			return
		}
		type asset struct {
			Name string `json:"name"`
			URL  string `json:"browser_download_url"`
		}
		var assets []asset
		for name := range s.files {
			assets = append(assets, asset{name, s.srv.URL + "/download/" + name})
		}
		assets = append(assets, asset{"SHA256SUMS", s.srv.URL + "/download/SHA256SUMS"})
		_ = json.NewEncoder(w).Encode(map[string]any{
			"tag_name": s.tag, "html_url": "https://example.invalid/releases/" + s.tag,
			"published_at": "2026-12-01T10:00:00Z", "assets": assets,
		})
	case r.URL.Path == "/download/SHA256SUMS":
		if s.sums != "" {
			_, _ = w.Write([]byte(s.sums))
			return
		}
		for name, b := range s.files {
			sum := sha256.Sum256(b)
			fmt.Fprintf(w, "%s  %s\n", hex.EncodeToString(sum[:]), name)
		}
	case strings.HasPrefix(r.URL.Path, "/download/"):
		b, ok := s.files[strings.TrimPrefix(r.URL.Path, "/download/")]
		if !ok {
			http.NotFound(w, r)
			return
		}
		_, _ = w.Write(b)
	default:
		http.NotFound(w, r)
	}
}

// Zip packs a LICENSE and the program name as a release zip does.
func Zip(t testing.TB, name string, program []byte) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for _, f := range []struct {
		name string
		data []byte
	}{{"LICENSE", []byte("MIT")}, {name, program}} {
		w, err := zw.Create(f.name)
		if err != nil {
			t.Fatal(err)
		}
		_, _ = w.Write(f.data)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

// TarGz packs a LICENSE and the program name as a release tar.gz does.
func TarGz(t testing.TB, name string, program []byte) []byte {
	t.Helper()
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	for _, f := range []struct {
		name string
		data []byte
	}{{"LICENSE", []byte("MIT")}, {name, program}} {
		if err := tw.WriteHeader(&tar.Header{Name: f.name, Mode: 0o755, Size: int64(len(f.data)), Typeflag: tar.TypeReg}); err != nil {
			t.Fatal(err)
		}
		_, _ = tw.Write(f.data)
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}
