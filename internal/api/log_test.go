package api

import (
	"errors"
	"testing"

	"github.com/lyx10101010/embedded-benchhub/internal/audit"
	"github.com/lyx10101010/embedded-benchhub/internal/stream"
	"github.com/lyx10101010/embedded-benchhub/internal/target"
)

// The session log is for those who may view the board: the owner, the
// agents when the board lets them view it, and the hubs it is shared
// with. Anyone else reads nothing of it.
func TestLogNeedsViewOfTheBoard(t *testing.T) {
	var specs []target.ConsoleSpec
	for _, name := range []string{"uart", "shell"} {
		specs = append(specs, target.ConsoleSpec{Console: stream.NewConsole(stream.ConsoleOptions{Name: name})})
	}
	tg := target.New("board", "", specs, target.NewEventLog(0))
	tg.SetAccess(target.Access{Agents: target.LevelOperate, Hubs: map[string]target.Level{hubA: target.LevelView}})
	l, err := audit.Open(t.TempDir(), "board")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	l.Attach(tg)
	x := target.Actor{Kind: target.KindAgent, ID: watcherID, Name: "x"}
	for _, consoles := range [][]string{{"shell"}, {"uart"}, nil} {
		if _, err := tg.Acquire(x, consoles); err != nil {
			t.Fatal(err)
		}
		tg.Release(x, nil)
	}
	read := func(a target.Actor, console string) ([]audit.Entry, error) {
		t.Helper()
		return ReadLog(l, tg, a, audit.Query{Console: console})
	}
	for _, a := range []target.Actor{
		{Kind: target.KindHuman, Name: "alice"},
		x,
		{Kind: target.KindHuman, Name: "bob", OriginID: hubA, Origin: "lab-a"},
	} {
		if got, err := read(a, ""); err != nil || len(got) != 6 {
			t.Errorf("%s reads %d entries, %v", a, len(got), err)
		}
	}
	eve := target.Actor{Kind: target.KindHuman, Name: "eve", OriginID: "e0e0e0e0e0e0e0e0e0e0e0e0e0e0e0e0", Origin: "lab-e"}
	if got, err := read(eve, ""); err != nil || len(got) != 0 {
		t.Errorf("a hub the board is not shared with reads %d entries, %v", len(got), err)
	}
	if _, err := read(eve, "uart"); !errors.Is(err, target.ErrForbidden) && !errors.Is(err, target.ErrUnknown) {
		t.Errorf("a hub the board is not shared with reads uart: %v", err)
	}
}
