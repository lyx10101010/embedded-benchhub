//go:build !windows

package app

import (
	"net/http"
	"testing"

	"github.com/lyx10101010/embedded-benchhub/internal/config"
	"github.com/lyx10101010/embedded-benchhub/internal/fakedev"
	"github.com/lyx10101010/embedded-benchhub/internal/target"
)

// A user of another hub claimed as an agent, whom a person of the same
// name here made a person, holds control as that person. When the person
// here is removed, the holder is the claimed agent again: control taken
// as a person does not stay with it, and it is no longer at manage.
func TestRemoteHolderFallsBackToClaimedKind(t *testing.T) {
	b := newDisconnectedBench(t, func(cfg *config.Config, _ *fakedev.Device) {
		cfg.Users = append(cfg.Users, config.User{Name: "carl", Kind: config.KindHuman, Token: "carl-token-0123456789"})
		cfg.Targets[0].Access.Mesh = "manage"
	})
	p, err := b.app.Auth.Remote("carl", "agent", "lab-a")
	if err != nil {
		t.Fatal(err)
	}
	tg, _ := b.app.Registry.Get("board-01")
	if p.Kind != target.KindHuman || tg.Level(p.Actor, "") != target.LevelManage {
		t.Fatalf("carl from lab-a while a human carl is here: %+v at %v", p, tg.Level(p.Actor, ""))
	}
	if _, err := tg.Acquire(p.Actor, nil); err != nil {
		t.Fatal(err)
	}
	if code, body := b.local("DELETE", "/api/v1/admin/users/carl", nil); code != http.StatusNoContent {
		t.Fatalf("delete carl: %d %v", code, body)
	}
	if c := tg.Control(); c.State != "free" {
		t.Fatalf("control after the human carl was removed: %+v", c)
	}
	now, ok := b.app.Auth.Current(p)
	if !ok || now.Kind != target.KindAgent || tg.Level(now.Actor, "") != target.LevelOperate {
		t.Fatalf("carl from lab-a now: %+v, %v at %v; want an agent at operate", now, ok, tg.Level(now.Actor, ""))
	}
}

// refreshHolders on its own decides a remote holder's kind from what its
// hub claimed: without the human carl here, the holder that acquired as
// that person is the claimed agent, which is not who holds the board, so
// the hold goes. RemoveUser releases carl's control by name as well; this
// checks refreshHolders without it, as any other change of the users
// runs it.
func TestRefreshHoldersUsesTheClaimedKind(t *testing.T) {
	b := newDisconnectedBench(t, func(cfg *config.Config, _ *fakedev.Device) {
		cfg.Users = append(cfg.Users, config.User{Name: "carl", Kind: config.KindHuman, Token: "carl-token-0123456789"})
		cfg.Targets[0].Access.Mesh = "manage"
	})
	p, err := b.app.Auth.Remote("carl", "agent", "lab-a")
	if err != nil {
		t.Fatal(err)
	}
	tg, _ := b.app.Registry.Get("board-01")
	if _, err := tg.Acquire(p.Actor, nil); err != nil {
		t.Fatal(err)
	}
	b.app.Auth.SetUsers(usersOf(&config.Config{Users: harnessUsers()}))
	b.app.refreshHolders()
	if c := tg.Control(); c.State != "free" {
		t.Fatalf("control after the human carl went: %+v", c)
	}
	if tg.Holds(target.Actor{Kind: target.KindHuman, Name: "carl", Origin: "lab-a"}, "") {
		t.Fatal("carl from lab-a still holds the board as a person")
	}
}
