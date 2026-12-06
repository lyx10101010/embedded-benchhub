package app

import (
	"sync"

	"golang.org/x/crypto/bcrypt"

	"github.com/lyx10101010/embedded-benchhub/internal/config"
)

// The tokens of the harness: the owner alice's, and those of the agents
// claude and watcher.
const (
	humanSecret  = "human-secret-0123456789"
	agentSecret  = "agent-secret-0123456789"
	viewerSecret = "viewer-secret-0123456789"
	// adminSecret is the owner's token too: the owner manages the hub.
	adminSecret = humanSecret
)

// The agents' IDs.
const (
	claudeID  = "c1a0dec1a0dec1a0dec1a0dec1a0dec1"
	watcherID = "3a7c43a7c43a7c43a7c43a7c43a7c43a"
)

// The bench's owner: a person with a password, who signs in like the page
// does.
const (
	adminName     = "alice"
	adminPassword = "alice-password"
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

// benchOwner is the owner of every bench that is already set up.
func benchOwner() config.Owner {
	return config.Owner{Name: adminName, PasswordHash: adminHash(), Token: humanSecret}
}

// benchAgents are the agents of every test bench: claude and watcher.
// What they may do is the board's: watcher only watches on a board whose
// agents may only view (watchOnly).
func benchAgents() []config.Agent {
	return []config.Agent{
		{ID: claudeID, Name: "claude", Token: agentSecret},
		{ID: watcherID, Name: "watcher", Token: viewerSecret},
	}
}

// withPeople gives cfg the harness's owner and agents.
func withPeople(cfg *config.Config) {
	cfg.Owner = benchOwner()
	cfg.Agents = benchAgents()
}

// watchOnly lets the agents of the bench only watch its boards.
func watchOnly(cfg *config.Config) {
	for i := range cfg.Targets {
		cfg.Targets[i].Agents = "view"
	}
}
