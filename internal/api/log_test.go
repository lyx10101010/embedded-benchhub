package api

import (
	"strings"
	"testing"

	"github.com/lyx10101010/embedded-benchhub/internal/audit"
	"github.com/lyx10101010/embedded-benchhub/internal/stream"
	"github.com/lyx10101010/embedded-benchhub/internal/target"
)

// The session log names who holds which console, so a reader who may not
// watch a console does not see its control change hands there either.
func TestLogHidesControlOfUnwatchableConsoles(t *testing.T) {
	var specs []target.ConsoleSpec
	for _, name := range []string{"uart", "shell"} {
		specs = append(specs, target.ConsoleSpec{Console: stream.NewConsole(stream.ConsoleOptions{Name: name})})
	}
	tg := target.New("board", "", specs, target.NewEventLog(0))
	tg.SetAccess(target.Access{Default: target.LevelView, Grants: []target.Grant{
		{User: "x", Level: target.LevelOperate},
		{User: "eve", Level: target.LevelNone, Consoles: []string{"shell"}},
	}})
	l, err := audit.Open(t.TempDir(), "board")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	l.Attach(tg)
	x := target.Actor{Kind: target.KindAgent, Name: "x"}
	for _, consoles := range [][]string{{"shell"}, {"uart"}, nil} {
		if _, err := tg.Acquire(x, consoles); err != nil {
			t.Fatal(err)
		}
		tg.Release(x, nil)
	}
	read := func(a target.Actor) []string {
		t.Helper()
		entries, err := ReadLog(l, tg, a, audit.Query{})
		if err != nil {
			t.Fatal(err)
		}
		var out []string
		for _, e := range entries {
			out = append(out, e.Data)
		}
		return out
	}
	if got := read(target.Actor{Kind: target.KindHuman, Name: "alice"}); len(got) != 6 {
		t.Errorf("alice reads %q", got)
	}
	eve := read(target.Actor{Kind: target.KindHuman, Name: "eve"})
	if strings.Join(eve, "|") != "acquired control of uart|released control of uart" {
		t.Errorf("eve reads %q", eve)
	}
}
