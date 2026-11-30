package mcpserver

import (
	"context"
	"slices"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/lyx10101010/embedded-benchhub/internal/bluetooth"
	"github.com/lyx10101010/embedded-benchhub/internal/fakedev"
	"github.com/lyx10101010/embedded-benchhub/internal/target"
)

func listTools(t *testing.T, groups ...string) []string {
	t.Helper()
	hub := bluetooth.New(fakedev.NewRadio())
	defer hub.Close()
	srv := NewServer(Options{Registry: target.NewRegistry(), Bluetooth: hub}, groups...)
	st, ct := mcp.NewInMemoryTransports()
	ctx := context.Background()
	ss, err := srv.Connect(ctx, st, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer ss.Close()
	cs, err := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "0"}, nil).Connect(ctx, ct, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer cs.Close()
	res, err := cs.ListTools(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, tool := range res.Tools {
		names = append(names, tool.Name)
	}
	return names
}

// The settings page tells the owner which tools a group holds; that list
// must be what the group really adds.
func TestGroupToolsMatchWhatIsRegistered(t *testing.T) {
	base := listTools(t)
	if len(base) != 11 {
		t.Fatalf("%d basic tools: %v", len(base), base)
	}
	all := len(base)
	for _, g := range Groups {
		var added []string
		for _, n := range listTools(t, g) {
			if !slices.Contains(base, n) {
				added = append(added, n)
			}
		}
		want := slices.Clone(GroupTools[g])
		slices.Sort(added)
		slices.Sort(want)
		if !slices.Equal(added, want) {
			t.Errorf("group %s adds %v, GroupTools says %v", g, added, want)
		}
		all += len(added)
	}
	if got := listTools(t, Groups...); len(got) != all {
		t.Errorf("all groups together offer %d tools, want %d", len(got), all)
	}
	if got := listTools(t, "nonsense"); len(got) != len(base) {
		t.Errorf("an unknown group added tools: %v", got)
	}
}
