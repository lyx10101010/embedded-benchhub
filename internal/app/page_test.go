package app

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/lyx10101010/embedded-benchhub/internal/auth"
)

func TestPageWatch(t *testing.T) {
	p := newPageWatch()
	h := p.wrap(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	seen := func() bool {
		select {
		case <-p.seen:
			return true
		default:
			return false
		}
	}
	req := func(remote, host string, browser bool) {
		r := httptest.NewRequest("GET", "/api/v1/targets", nil)
		r.RemoteAddr, r.Host = remote, host
		if browser {
			r.Header.Set("Sec-Fetch-Site", "same-origin")
		}
		// The old header of the bench browser makes no difference.
		r.Header.Set(auth.LocalHeader, "1")
		h.ServeHTTP(httptest.NewRecorder(), r)
	}
	// Not a page on this machine: another computer, an agent or script
	// here (no browser), or a page reached under another name.
	req("192.0.2.7:5000", "localhost:7300", true)
	req("127.0.0.1:5000", "localhost:7300", false)
	req("127.0.0.1:5000", "bench.example:7300", true)
	if seen() {
		t.Fatal("a request that is not from a local page counted as one")
	}
	req("127.0.0.1:5000", "localhost:7300", true)
	req("127.0.0.1:5001", "localhost:7300", true) // a second one must not panic
	if !seen() {
		t.Fatal("the local page was not noticed")
	}
}
