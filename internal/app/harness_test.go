package app

import (
	"sync"

	"golang.org/x/crypto/bcrypt"

	"github.com/lyx10101010/embedded-benchhub/internal/config"
)

// The tokens of the harness users.
const (
	humanSecret  = "human-secret-0123456789"
	agentSecret  = "agent-secret-0123456789"
	viewerSecret = "viewer-secret-0123456789"
	adminSecret  = "admin-secret-0123456789"
)

// The bench's administrator: a person with a password, who signs in like
// anyone else. The benches send adminSecret where a test acts as the
// administrator.
const (
	adminName     = "ada"
	adminPassword = "ada-password"
)

// adminHash is adminPassword hashed once at the lowest bcrypt cost: every
// bench needs it, and the default cost would slow the suite down.
var adminHash = sync.OnceValue(func() string {
	h, err := bcrypt.GenerateFromPassword([]byte(adminPassword), bcrypt.MinCost)
	if err != nil {
		panic(err)
	}
	return string(h)
})

// benchUsers are harnessUsers and the administrator ada, the users of
// every bench that is already set up.
func benchUsers() []config.User {
	return append(harnessUsers(), config.User{
		Name: adminName, Kind: config.KindHuman, Admin: true, PasswordHash: adminHash(), Token: adminSecret,
	})
}

// harnessUsers are the users of every test bench: alice, a person who is
// not an administrator; claude, an agent; and watcher, a person without a
// grant, who only watches.
func harnessUsers() []config.User {
	return []config.User{
		{Name: "alice", Kind: config.KindHuman, Token: humanSecret},
		{Name: "claude", Kind: config.KindAgent, Token: agentSecret},
		{Name: "watcher", Kind: config.KindHuman, Token: viewerSecret},
	}
}

// harnessAccess is the access of the harness's boards: alice manages
// them, claude operates them, watcher and everyone else watch.
func harnessAccess() *config.Access {
	return &config.Access{Default: "view", Grants: []config.Grant{
		{User: "alice", Level: "manage"},
		{User: "claude", Level: "operate"},
	}}
}

// benchAccess is harnessAccess as the admin API takes it, for devices
// added through it.
var benchAccess = map[string]any{"default": "view", "grants": []map[string]any{
	{"user": "alice", "level": "manage"},
	{"user": "claude", "level": "operate"},
}}
