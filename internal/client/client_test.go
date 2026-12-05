package client

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
)

// Acquire and Release send the consoles they are given, and nothing when
// they are given none, which the server takes as the whole board.
func TestClientAcquireConsoles(t *testing.T) {
	var path, body string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		path, body = r.Method+" "+r.URL.Path, string(b)
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"state":"partial","consoles":[
			{"name":"uart","state":"free"},
			{"name":"shell","state":"agent","holder":{"kind":"agent","name":"x"},"since":"2026-12-05T10:00:00Z"}]}`)
	}))
	defer srv.Close()
	cl := &Client{URL: srv.URL}
	ctx := context.Background()

	c, err := cl.Acquire(ctx, "dev", "shell")
	if err != nil {
		t.Fatal(err)
	}
	if path != "POST /api/v1/targets/dev/control/acquire" || body != `{"consoles":["shell"]}` {
		t.Fatalf("request: %s %q", path, body)
	}
	if c.State != "partial" || len(c.Consoles) != 2 || c.Consoles[0].Holder != nil {
		t.Fatalf("control: %+v", c)
	}
	if sh := c.Consoles[1]; sh.Name != "shell" || sh.State != "agent" || sh.Holder == nil || sh.Holder.Name != "x" || sh.Since.Year() != 2026 {
		t.Fatalf("shell: %+v", sh)
	}

	if _, err := cl.Acquire(ctx, "dev"); err != nil {
		t.Fatal(err)
	}
	if body != "" {
		t.Fatalf("the whole board sent a body: %q", body)
	}

	if _, err := cl.Release(ctx, "dev", "uart", "shell"); err != nil {
		t.Fatal(err)
	}
	if path != "POST /api/v1/targets/dev/control/release" || body != `{"consoles":["uart","shell"]}` {
		t.Fatalf("release: %s %q", path, body)
	}
	if _, err := cl.Release(ctx, "dev"); err != nil || body != "" {
		t.Fatalf("release everything: %v %q", err, body)
	}
}
