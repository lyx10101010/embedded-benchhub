package mcpserver

import (
	"context"
	"net/http"
	"net/http/httptest"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func TestLongCallsReportProgress(t *testing.T) {
	old := progressEvery
	progressEvery = 20 * time.Millisecond
	t.Cleanup(func() { progressEvery = old })

	s := mcp.NewServer(&mcp.Implementation{Name: "test", Version: "0"}, nil)
	s.AddReceivingMiddleware(keepWaiting)
	type sleepIn struct {
		MS int `json:"ms"`
	}
	mcp.AddTool(s, &mcp.Tool{Name: "sleep"}, func(ctx context.Context, _ *mcp.CallToolRequest, in sleepIn) (*mcp.CallToolResult, any, error) {
		time.Sleep(time.Duration(in.MS) * time.Millisecond)
		return text("done"), nil, nil
	})
	srv := httptest.NewServer(mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return s },
		&mcp.StreamableHTTPOptions{Stateless: true}))
	t.Cleanup(srv.Close)

	var (
		mu  sync.Mutex
		got []float64
	)
	client := mcp.NewClient(&mcp.Implementation{Name: "client", Version: "0"}, &mcp.ClientOptions{
		ProgressNotificationHandler: func(_ context.Context, req *mcp.ProgressNotificationClientRequest) {
			mu.Lock()
			got = append(got, req.Params.Progress)
			mu.Unlock()
		},
	})
	cs, err := client.Connect(context.Background(), &mcp.StreamableClientTransport{Endpoint: srv.URL, MaxRetries: -1}, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cs.Close() })

	for _, tc := range []struct {
		name  string
		ms    int
		token any
		want  bool
	}{
		{"long call", 200, "long", true},
		{"short call", 0, "short", false},
		{"no progress token", 200, nil, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			mu.Lock()
			got = nil
			mu.Unlock()
			params := &mcp.CallToolParams{Name: "sleep", Arguments: map[string]any{"ms": tc.ms}}
			if tc.token != nil {
				params.SetProgressToken(tc.token)
			}
			res, err := cs.CallTool(context.Background(), params)
			if err != nil {
				t.Fatal(err)
			}
			if tc, ok := res.Content[0].(*mcp.TextContent); !ok || tc.Text != "done" {
				t.Fatalf("result = %+v", res.Content)
			}
			mu.Lock()
			defer mu.Unlock()
			if (len(got) > 0) != tc.want {
				t.Fatalf("progress notifications %v, want some: %v", got, tc.want)
			}
			if !slices.IsSorted(got) {
				t.Fatalf("progress went back: %v", got)
			}
		})
	}
}
