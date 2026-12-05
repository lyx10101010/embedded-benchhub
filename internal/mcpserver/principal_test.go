package mcpserver

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/lyx10101010/embedded-benchhub/internal/auth"
	"github.com/lyx10101010/embedded-benchhub/internal/target"
)

// The whole caller reaches the tools, not only name and kind: an
// administrator sees a board hidden from everyone else.
func TestToolsSeeTheWholePrincipal(t *testing.T) {
	hidden := target.New("hidden", "", nil, target.NewEventLog(0))
	hidden.SetAccess(target.Access{Default: target.LevelNone})
	srv := httptest.NewServer(Handler(Options{
		Registry: target.NewRegistry(hidden),
		Auth: auth.New([]auth.User{
			{Name: "root", Kind: target.KindHuman, Admin: true, Token: "root-token-0123456789"},
			{Name: "bob", Kind: target.KindHuman, Token: "bob-token-0123456789"},
		}),
		Version: "test",
	}))
	t.Cleanup(srv.Close)
	list := func(token string) string {
		t.Helper()
		code, reply := rpc(t, srv.URL, token, ForwardProtocol, "tools/call", map[string]any{"name": "list_targets", "arguments": map[string]any{}})
		b, _ := json.Marshal(reply)
		if code != http.StatusOK {
			t.Fatalf("list_targets: %d %s", code, b)
		}
		return string(b)
	}
	if out := list("root-token-0123456789"); !strings.Contains(out, `\"name\": \"hidden\"`) || !strings.Contains(out, `\"your_level\": \"manage\"`) {
		t.Fatalf("root's list: %s", out)
	}
	if out := list("bob-token-0123456789"); strings.Contains(out, "hidden") {
		t.Fatalf("bob's list: %s", out)
	}
}

func TestPrincipalFromNeedsTheVerifiedCaller(t *testing.T) {
	for name, req := range map[string]*mcp.CallToolRequest{
		"no request":   nil,
		"no extra":     {},
		"no principal": {Extra: &mcp.RequestExtra{}},
	} {
		if _, err := principalFrom(req); err == nil {
			t.Errorf("%s: a caller was found", name)
		}
	}
}
