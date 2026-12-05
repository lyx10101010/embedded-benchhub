package client

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/coder/websocket"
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

// A board of another hub keeps its name in one path segment, and its
// listing says which hub it is on and how it is reached.
func TestClientRemoteTarget(t *testing.T) {
	var path string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		path = r.URL.EscapedPath()
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"name":"lab-c/board","connected":true,"hub":"lab-c","path":["lab-b","lab-c"],
			"control":{"state":"human","holder":{"kind":"human","name":"alice","origin":"lab-a"}},"consoles":[]}`)
	}))
	defer srv.Close()
	cl := &Client{URL: srv.URL}
	tg, err := cl.Target(context.Background(), "lab-c/board")
	if err != nil {
		t.Fatal(err)
	}
	if path != "/api/v1/targets/lab-c%2Fboard" {
		t.Fatalf("path: %s", path)
	}
	if tg.Name != "lab-c/board" || tg.Hub != "lab-c" || len(tg.Path) != 2 || tg.Path[0] != "lab-b" || tg.Path[1] != "lab-c" {
		t.Fatalf("target: %+v", tg)
	}
	if h := tg.Control.Holder; h == nil || h.Origin != "lab-a" {
		t.Fatalf("holder: %+v", tg.Control.Holder)
	}
}

// Attach keeps a board of another hub in one path segment of the WebSocket
// URL, escaped once, as REST requests do.
func TestClientAttachRemoteTarget(t *testing.T) {
	var path string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/v1/ws-ticket" {
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"ticket":"t"}`)
			return
		}
		path = r.URL.EscapedPath()
		c, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		_ = c.Close(websocket.StatusNormalClosure, "")
	}))
	defer srv.Close()
	cl := &Client{URL: srv.URL}
	s, err := cl.Attach(context.Background(), "lab-b/imx", "a/b")
	if err != nil {
		t.Fatalf("attach: %v (path %s)", err, path)
	}
	defer s.conn.CloseNow()
	if path != "/ws/targets/lab-b%2Fimx/consoles/a%2Fb" {
		t.Fatalf("path: %s", path)
	}
}
