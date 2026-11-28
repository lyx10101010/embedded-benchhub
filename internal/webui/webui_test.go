package webui

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// TestThemeScriptServed checks that the page loads theme.js from <head>,
// before the stylesheet, and that the embedded file is served. The theme has
// to be set before the first paint, and the CSP forbids inline scripts, so a
// missing theme.js would show every page in the wrong theme for a moment.
func TestThemeScriptServed(t *testing.T) {
	srv := httptest.NewServer(Handler())
	defer srv.Close()

	get := func(path string) (*http.Response, string) {
		t.Helper()
		resp, err := http.Get(srv.URL + path)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		body, err := io.ReadAll(resp.Body)
		if err != nil {
			t.Fatal(err)
		}
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("GET %s: status %d", path, resp.StatusCode)
		}
		return resp, string(body)
	}

	resp, page := get("/")
	if !strings.Contains(resp.Header.Get("Content-Security-Policy"), "script-src 'self'") {
		t.Errorf("page served without the CSP")
	}
	head, _, ok := strings.Cut(page, "</head>")
	if !ok {
		t.Fatal("index.html has no </head>")
	}
	script := strings.Index(head, `<script src="theme.js"></script>`)
	style := strings.Index(head, `href="app.css"`)
	if script < 0 || style < 0 || script > style {
		t.Errorf("theme.js must be loaded in <head> before app.css")
	}

	resp, js := get("/theme.js")
	if ct := resp.Header.Get("Content-Type"); !strings.Contains(ct, "javascript") {
		t.Errorf("theme.js served as %q", ct)
	}
	if !strings.Contains(js, "benchhub.theme") {
		t.Errorf("theme.js does not use the benchhub.theme storage key")
	}
}
