package mcpserver

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/lyx10101010/embedded-benchhub/internal/auth"
	"github.com/lyx10101010/embedded-benchhub/internal/target"
)

// rpc posts one JSON-RPC request the way a client of the given protocol
// version does, and returns the HTTP status and the decoded reply.
func rpc(t *testing.T, url, token, version, method string, params map[string]any) (int, map[string]any) {
	t.Helper()
	code, _, out := rpcHeader(t, url, token, version, method, params)
	return code, out
}

// rpcHeader is rpc that also returns the reply's headers.
func rpcHeader(t *testing.T, url, token, version, method string, params map[string]any) (int, http.Header, map[string]any) {
	t.Helper()
	if params == nil {
		params = map[string]any{}
	}
	if version == ForwardProtocol {
		// The 2026-07-28 protocol has no handshake: every request says who
		// is asking and which version it speaks.
		params["_meta"] = map[string]any{
			"io.modelcontextprotocol/protocolVersion":    ForwardProtocol,
			"io.modelcontextprotocol/clientInfo":         map[string]any{"name": "test", "version": "0"},
			"io.modelcontextprotocol/clientCapabilities": map[string]any{},
		}
	}
	body, err := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": 1, "method": method, "params": params})
	if err != nil {
		t.Fatal(err)
	}
	req, err := http.NewRequest(http.MethodPost, url, bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	if version != "" {
		req.Header.Set("Mcp-Protocol-Version", version)
	}
	if version == ForwardProtocol {
		req.Header.Set("Mcp-Method", method)
		if name, ok := params["name"].(string); ok {
			req.Header.Set("Mcp-Name", name)
		}
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	raw, err := io.ReadAll(res.Body)
	if err != nil {
		t.Fatal(err)
	}
	// A reply may come as one server-sent event.
	text := string(raw)
	if strings.HasPrefix(res.Header.Get("Content-Type"), "text/event-stream") {
		for _, line := range strings.Split(text, "\n") {
			if rest, ok := strings.CutPrefix(line, "data:"); ok {
				text = strings.TrimSpace(rest)
			}
		}
	}
	var out map[string]any
	if err := json.Unmarshal([]byte(text), &out); err != nil {
		return res.StatusCode, res.Header, map[string]any{"raw": string(raw)}
	}
	return res.StatusCode, res.Header, out
}

func toolNames(t *testing.T, reply map[string]any) []string {
	t.Helper()
	result, _ := reply["result"].(map[string]any)
	list, _ := result["tools"].([]any)
	var names []string
	for _, item := range list {
		names = append(names, item.(map[string]any)["name"].(string))
	}
	if len(names) == 0 {
		t.Fatalf("no tools in %v", reply)
	}
	return names
}

// An agent that speaks the 2026-07-28 protocol asks without a handshake;
// one that speaks an older version still starts with initialize.
func TestProtocolVersions(t *testing.T) {
	srv := httptest.NewServer(Handler(Options{
		Registry: target.NewRegistry(),
		Auth:     auth.New(auth.Owner{}, []auth.Agent{{ID: "a9e47a9e47a9e47a9e47a9e47a9e47a9", Name: "agent", Token: "s3cret"}}),
		Version:  "test",
	}))
	t.Cleanup(srv.Close)

	t.Run("modern discover", func(t *testing.T) {
		code, reply := rpc(t, srv.URL, "s3cret", ForwardProtocol, "server/discover", nil)
		result, _ := reply["result"].(map[string]any)
		var versions []string
		for _, v := range result["supportedVersions"].([]any) {
			versions = append(versions, v.(string))
		}
		if code != http.StatusOK || !slices.Contains(versions, ForwardProtocol) || !slices.Contains(versions, "2025-06-18") {
			t.Fatalf("status %d, versions %v", code, versions)
		}
	})
	t.Run("modern list and call without initialize", func(t *testing.T) {
		code, reply := rpc(t, srv.URL, "s3cret", ForwardProtocol, "tools/list", nil)
		if names := toolNames(t, reply); code != http.StatusOK || !slices.Contains(names, "list_targets") {
			t.Fatalf("status %d, tools %v", code, names)
		}
		code, reply = rpc(t, srv.URL, "s3cret", ForwardProtocol, "tools/call", map[string]any{"name": "list_targets", "arguments": map[string]any{}})
		result, _ := reply["result"].(map[string]any)
		if code != http.StatusOK || result == nil || result["isError"] == true {
			t.Fatalf("status %d, reply %v", code, reply)
		}
	})
	t.Run("older handshake", func(t *testing.T) {
		code, reply := rpc(t, srv.URL, "s3cret", "", "initialize", map[string]any{
			"protocolVersion": "2025-06-18",
			"capabilities":    map[string]any{},
			"clientInfo":      map[string]any{"name": "test", "version": "0"},
		})
		result, _ := reply["result"].(map[string]any)
		if code != http.StatusOK || result["protocolVersion"] != "2025-06-18" {
			t.Fatalf("status %d, reply %v", code, reply)
		}
		code, reply = rpc(t, srv.URL, "s3cret", "2025-06-18", "tools/list", nil)
		if names := toolNames(t, reply); code != http.StatusOK || !slices.Contains(names, "list_targets") {
			t.Fatalf("status %d, tools %v", code, names)
		}
	})
	t.Run("no token", func(t *testing.T) {
		for _, token := range []string{"", "wrong"} {
			for _, method := range []string{"server/discover", "tools/list"} {
				if code, reply := rpc(t, srv.URL, token, ForwardProtocol, method, nil); code != http.StatusUnauthorized {
					t.Fatalf("%s with token %q: status %d, reply %v", method, token, code, reply)
				}
			}
		}
	})
}
