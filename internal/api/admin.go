package api

import (
	"context"
	"errors"
	"net/http"
	"time"

	"github.com/lyx10101010/embedded-benchhub/internal/auth"
	"github.com/lyx10101010/embedded-benchhub/internal/config"
)

// Manager changes devices, the owner, agents and settings at runtime.
// internal/app implements it; every change is saved to the configuration
// file. Only this hub's owner may use it.
type Manager interface {
	// Owner returns this hub's owner, with the owner's token.
	Owner() OwnerInfo
	// UpdateOwner changes the owner's name, password or SSH keys. A new
	// password ends every browser session; the answer then carries a new
	// one for the caller.
	UpdateOwner(u OwnerUpdate) (OwnerInfo, error)
	// NewOwnerToken gives the owner a new token; the old one stops
	// working at once.
	NewOwnerToken() (OwnerInfo, error)
	// Agents lists the agents, without their tokens.
	Agents() []AgentInfo
	// AddAgent creates an agent with a new ID and token, and returns it
	// with the token: the only time the token is shown.
	AddAgent(name string) (AgentInfo, error)
	// RenameAgent renames the agent id. Its ID, token and the control it
	// holds stay.
	RenameAgent(id, name string) (AgentInfo, error)
	// NewAgentToken gives the agent id a new token and returns it with the
	// token. Connections that signed in with the old one end at once.
	NewAgentToken(id string) (AgentInfo, error)
	// RemoveAgent deletes the agent id: its token stops working, its
	// connections end and the control it holds is released.
	RemoveAgent(id string) error
	// TargetConfig returns the saved configuration of a device.
	TargetConfig(name string) (config.Target, error)
	// AddTarget creates and starts a device.
	AddTarget(t config.Target) (config.Target, error)
	// UpdateTarget reconfigures a device; it may also rename it.
	UpdateTarget(name string, t config.Target) (config.Target, error)
	// RemoveTarget stops and deletes a device.
	RemoveTarget(name string) error
	// Settings describes how to reach this bench.
	Settings() Settings
	// UpdateSettings changes settings that apply without a restart.
	UpdateSettings(u SettingsUpdate) (Settings, error)
	// Health says what keeps benchhub from working as it should.
	Health() Health
}

// Updater checks GitHub for a newer release of benchhub and installs it.
// internal/app implements it. Only the owner may use it:
// an update replaces the program and restarts it.
type Updater interface {
	// UpdateStatus returns what the last check found, without asking.
	UpdateStatus() UpdateStatus
	// CheckUpdate asks GitHub now. A failed check is reported in the
	// status, not as an error.
	CheckUpdate(ctx context.Context) UpdateStatus
	// InstallUpdate downloads the newer release found by the last check,
	// replaces the program and restarts benchhub soon after returning.
	InstallUpdate(ctx context.Context) (UpdateStatus, error)
}

var (
	// ErrCannotUpdate means there is nothing to install, or this benchhub
	// cannot replace itself (a development build, for example).
	ErrCannotUpdate = errors.New("cannot update")
	// ErrUpdateFailed means downloading, checking or putting the new
	// program in place failed; the running program is unchanged.
	ErrUpdateFailed = errors.New("the update failed")
)

// UpdateStatus says whether a newer release exists and whether this
// benchhub can install it.
type UpdateStatus struct {
	// Version is the running version.
	Version string `json:"version"`
	// Latest is the newest release the last check found.
	Latest string `json:"latest,omitempty"`
	// Newer says Latest is later than Version.
	Newer bool `json:"newer"`
	// ReleaseURL is the page of Latest, with its release notes.
	ReleaseURL string     `json:"release_url,omitempty"`
	Published  *time.Time `json:"published,omitempty"`
	// Checked is when GitHub was last asked; nil before the first check.
	Checked *time.Time `json:"checked,omitempty"`
	// Error says why the last check failed.
	Error string `json:"error,omitempty"`
	// CanInstall says InstallUpdate would install Latest now; WhyNot says
	// why not when a newer release exists but cannot be installed.
	CanInstall bool   `json:"can_install"`
	WhyNot     string `json:"why_not,omitempty"`
	// Daily says benchhub checks once a day by itself.
	Daily bool `json:"daily"`
	// Installing is set from a successful install until the restart.
	Installing bool `json:"installing,omitempty"`
}

// Settings is what the owner sees in the web UI.
type Settings struct {
	Version    string `json:"version"`
	ConfigPath string `json:"config_path"`
	// Listen is the address of the web page, REST and MCP.
	Listen string `json:"listen"`
	// Port is the port of Listen.
	Port int `json:"port"`
	// Host is the address of Listen: "0.0.0.0" for every network,
	// "127.0.0.1" for this machine only, or one of its LAN addresses. On a
	// LAN address benchhub also listens on 127.0.0.1, for this machine's
	// browser.
	Host string `json:"host"`
	// LANAddresses are this machine's LAN addresses, which Host may be.
	LANAddresses []LANAddress `json:"lan_addresses"`
	// LocalOnly is true when benchhub only listens on loopback.
	LocalOnly bool `json:"local_only"`
	// Addresses are base URLs other machines can use, one per LAN address.
	Addresses []Address `json:"addresses"`
	// SSH tells whether the SSH server for people's own terminals is on.
	SSH bool `json:"ssh"`
	// SSHPort is the port the SSH server listens on, or would use when on.
	SSHPort int `json:"ssh_port"`
	// SSHError says why the SSH server is not running although it is on,
	// for example a port another program uses.
	SSHError string `json:"ssh_error,omitempty"`
	// IdleRelease is how long a human may hold control without activity,
	// as a Go duration; "0s" means never.
	IdleRelease string `json:"idle_release"`
	// AgentIdleRelease is IdleRelease for agents.
	AgentIdleRelease string `json:"agent_idle_release"`
	// MCPTools are the groups of tools agents may be offered.
	MCPTools []ToolGroup `json:"mcp_tools"`
	// UpdateCheck says benchhub asks GitHub once a day for a newer release.
	UpdateCheck bool `json:"update_check"`
}

// Health is what keeps this benchhub from working as it should, for its
// owner to fix on the bench PC.
type Health struct {
	// Folders are the folders of its own that it cannot write to.
	Folders []FolderProblem `json:"folders"`
}

// What a FolderProblem loses.
const (
	// LosesSettings: changes to devices, people and settings are refused.
	LosesSettings = "settings"
	// LosesLogs: the session logs miss what happens now.
	LosesLogs = "logs"
	// LosesUploads: files to flash or send cannot be uploaded.
	LosesUploads = "uploads"
)

// FolderProblem is a folder that benchhub cannot write to.
type FolderProblem struct {
	Path string `json:"path"`
	// Loses says what is not saved, as the Loses constants.
	Loses []string `json:"loses"`
	// Error is what the system said.
	Error string `json:"error"`
}

// LANAddress is an address of the bench machine on a network.
type LANAddress struct {
	IP        string `json:"ip"`
	Interface string `json:"interface,omitempty"`
}

// ToolGroup is a group of MCP tools that the owner can keep from agents.
type ToolGroup struct {
	Name  string   `json:"name"`
	Tools []string `json:"tools"`
	// On says agents may use the group: the owner has not turned it off
	// or, for a group that is off by default, has turned it on.
	On bool `json:"on"`
	// DefaultOff marks a group that agents get only when the owner
	// turns it on.
	DefaultOff bool `json:"default_off,omitempty"`
	// Available says the bench has the hardware the group is for; Why
	// says what is missing when it has not. Agents are offered a group
	// that is both on and available.
	Available bool   `json:"available"`
	Why       string `json:"why,omitempty"`
}

// Address is one way to reach this bench from the LAN.
type Address struct {
	// Base is the web UI URL, for example http://192.168.1.20:7300.
	Base string `json:"base"`
	// Interface names the network interface, when known.
	Interface string `json:"interface,omitempty"`
	// MCPURL is the MCP endpoint for agents.
	MCPURL string `json:"mcp_url"`
}

// OwnerInfo is this hub's owner as the owner sees it.
type OwnerInfo struct {
	Name string `json:"name"`
	// HasPassword says the owner can sign in to the page; the password
	// itself is never shown.
	HasPassword bool `json:"has_password"`
	// Token is the owner's bearer token, for scripts and the command
	// line.
	Token   string   `json:"token"`
	SSHKeys []string `json:"ssh_keys"`
	// Session is a new browser session, set only after a password change
	// ended every session: the page signs in with it again.
	Session string `json:"session,omitempty"`
}

// OwnerUpdate changes the owner; fields left out stay as they are.
type OwnerUpdate struct {
	Name *string `json:"name,omitempty"`
	// Password sets the owner's password. It cannot be removed: without
	// it nobody could sign in to the page.
	Password *string `json:"password,omitempty"`
	// SSHKeys replaces the owner's public keys, one authorized_keys line
	// each.
	SSHKeys *[]string `json:"ssh_keys,omitempty"`
}

// AgentInfo is one agent of this hub.
type AgentInfo struct {
	// ID never changes; the routes name an agent by it.
	ID   string `json:"id"`
	Name string `json:"name"`
	// Token is set only when the agent was added or got a new token.
	Token string `json:"token,omitempty"`
}

// AgentRequest is the body that adds or renames an agent.
type AgentRequest struct {
	Name string `json:"name"`
}

// SettingsUpdate is a partial settings change.
type SettingsUpdate struct {
	// IdleRelease is a Go duration, or a number of minutes; "0" is never.
	IdleRelease *string `json:"idle_release,omitempty"`
	// AgentIdleRelease is IdleRelease for agents.
	AgentIdleRelease *string `json:"agent_idle_release,omitempty"`
	// Port moves the web page, REST and MCP to another port at once.
	Port *int `json:"port,omitempty"`
	// Host moves them to another address of this machine at once:
	// "0.0.0.0", "127.0.0.1" or a LAN address. The SSH server moves along.
	Host *string `json:"host,omitempty"`
	// SSH turns the SSH server on or off; turning it off ends its sessions.
	SSH *bool `json:"ssh,omitempty"`
	// SSHPort moves the SSH server to another port.
	SSHPort *int `json:"ssh_port,omitempty"`
	// MCPToolsOff replaces the tool groups that agents are not offered.
	MCPToolsOff *[]string `json:"mcp_tools_off,omitempty"`
	// MCPToolsOn replaces the groups, among those that are off by
	// default, that agents are offered.
	MCPToolsOn *[]string `json:"mcp_tools_on,omitempty"`
	// UpdateCheck turns the daily check for a newer release on or off.
	UpdateCheck *bool `json:"update_check,omitempty"`
}

func (s *Server) adminRoutes(mux router) {
	admin := func(pattern string, h http.HandlerFunc) {
		mux.Handle(pattern, auth.RequireOwner(h))
	}
	if s.Updater != nil {
		admin("GET /api/v1/admin/update", func(w http.ResponseWriter, _ *http.Request) {
			writeJSON(w, http.StatusOK, s.Updater.UpdateStatus())
		})
		admin("POST /api/v1/admin/update/check", func(w http.ResponseWriter, r *http.Request) {
			writeJSON(w, http.StatusOK, s.Updater.CheckUpdate(r.Context()))
		})
		admin("POST /api/v1/admin/update/install", func(w http.ResponseWriter, r *http.Request) {
			st, err := s.Updater.InstallUpdate(r.Context())
			if err != nil {
				writeErr(w, err)
				return
			}
			writeJSON(w, http.StatusOK, st)
		})
	}
	admin("GET /api/v1/admin/health", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusOK, s.Manager.Health())
	})
	admin("GET /api/v1/admin/settings", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusOK, s.Manager.Settings())
	})
	admin("PATCH /api/v1/admin/settings", func(w http.ResponseWriter, r *http.Request) {
		var u SettingsUpdate
		if err := decode(r, &u); err != nil {
			writeErr(w, err)
			return
		}
		st, err := s.Manager.UpdateSettings(u)
		if err != nil {
			writeErr(w, err)
			return
		}
		writeJSON(w, http.StatusOK, st)
	})
	admin("GET /api/v1/admin/targets/{target}", func(w http.ResponseWriter, r *http.Request) {
		tc, err := s.Manager.TargetConfig(r.PathValue("target"))
		if err != nil {
			writeErr(w, err)
			return
		}
		writeJSON(w, http.StatusOK, tc)
	})
	admin("POST /api/v1/admin/targets", func(w http.ResponseWriter, r *http.Request) {
		var tc config.Target
		if err := decode(r, &tc); err != nil {
			writeErr(w, err)
			return
		}
		out, err := s.Manager.AddTarget(tc)
		if err != nil {
			writeErr(w, err)
			return
		}
		writeJSON(w, http.StatusCreated, out)
	})
	admin("PUT /api/v1/admin/targets/{target}", func(w http.ResponseWriter, r *http.Request) {
		var tc config.Target
		if err := decode(r, &tc); err != nil {
			writeErr(w, err)
			return
		}
		out, err := s.Manager.UpdateTarget(r.PathValue("target"), tc)
		if err != nil {
			writeErr(w, err)
			return
		}
		writeJSON(w, http.StatusOK, out)
	})
	admin("DELETE /api/v1/admin/targets/{target}", func(w http.ResponseWriter, r *http.Request) {
		if err := s.Manager.RemoveTarget(r.PathValue("target")); err != nil {
			writeErr(w, err)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	})
	s.peopleRoutes(admin)
}

// peopleRoutes administer the owner and the agents.
func (s *Server) peopleRoutes(admin func(string, http.HandlerFunc)) {
	reply := func(w http.ResponseWriter, status int, v any, err error) {
		if err != nil {
			writeErr(w, err)
			return
		}
		writeJSON(w, status, v)
	}
	admin("GET /api/v1/admin/owner", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusOK, s.Manager.Owner())
	})
	admin("PATCH /api/v1/admin/owner", func(w http.ResponseWriter, r *http.Request) {
		var u OwnerUpdate
		if err := decode(r, &u); err != nil {
			writeErr(w, err)
			return
		}
		out, err := s.Manager.UpdateOwner(u)
		reply(w, http.StatusOK, out, err)
	})
	admin("POST /api/v1/admin/owner/token", func(w http.ResponseWriter, _ *http.Request) {
		out, err := s.Manager.NewOwnerToken()
		reply(w, http.StatusOK, out, err)
	})
	admin("GET /api/v1/admin/agents", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusOK, s.Manager.Agents())
	})
	admin("POST /api/v1/admin/agents", func(w http.ResponseWriter, r *http.Request) {
		var req AgentRequest
		if err := decode(r, &req); err != nil {
			writeErr(w, err)
			return
		}
		out, err := s.Manager.AddAgent(req.Name)
		reply(w, http.StatusCreated, out, err)
	})
	admin("PATCH /api/v1/admin/agents/{id}", func(w http.ResponseWriter, r *http.Request) {
		var req AgentRequest
		if err := decode(r, &req); err != nil {
			writeErr(w, err)
			return
		}
		out, err := s.Manager.RenameAgent(r.PathValue("id"), req.Name)
		reply(w, http.StatusOK, out, err)
	})
	admin("POST /api/v1/admin/agents/{id}/token", func(w http.ResponseWriter, r *http.Request) {
		out, err := s.Manager.NewAgentToken(r.PathValue("id"))
		reply(w, http.StatusOK, out, err)
	})
	admin("DELETE /api/v1/admin/agents/{id}", func(w http.ResponseWriter, r *http.Request) {
		if err := s.Manager.RemoveAgent(r.PathValue("id")); err != nil {
			writeErr(w, err)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	})
}
