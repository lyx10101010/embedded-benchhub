package app

import (
	"context"
	"fmt"
	"runtime"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/lyx10101010/embedded-benchhub/internal/api"
	"github.com/lyx10101010/embedded-benchhub/internal/auth"
	"github.com/lyx10101010/embedded-benchhub/internal/target"
	"github.com/lyx10101010/embedded-benchhub/internal/update"
)

// restartDelay leaves the answer to an install time to reach the browser
// before benchhub closes its ports.
const restartDelay = 300 * time.Millisecond

// selfUpdate keeps what the last look at GitHub's releases found.
type selfUpdate struct {
	client *update.Client
	// first is the wait before the first background check, every the
	// wait between later ones.
	first, every time.Duration

	mu sync.Mutex
	// exe is the program file to replace and restart restarts benchhub
	// from it; both are set by EnableSelfUpdate.
	exe        string
	restart    func(reconnect []string)
	latest     update.Release
	checked    time.Time
	err        string
	installing bool
	// holdFlashes keeps new flashes off from just before the check that
	// none runs until the install fails or benchhub restarts: the
	// restart would stop a flash halfway. The targets read it under
	// their own locks (flashGate), so it is not under mu.
	holdFlashes atomic.Bool
}

func newSelfUpdate(version string) *selfUpdate {
	return &selfUpdate{
		client: &update.Client{UserAgent: "benchhub/" + version},
		first:  time.Minute,
		every:  24 * time.Hour,
	}
}

// EnableSelfUpdate lets benchhub replace exe, the program file it was
// started from, with a newer release. restart is called after that, with
// the devices that were connected, to start the new program; it should
// shut benchhub down as Quit does and run exe again. Without it, updates
// are shown but not installed.
func (a *App) EnableSelfUpdate(exe string, restart func(reconnect []string)) {
	a.upd.mu.Lock()
	defer a.upd.mu.Unlock()
	a.upd.exe, a.upd.restart = exe, restart
}

// SetUpdateAPI points the updater at another server that answers like
// GitHub's REST API, for trying an update without publishing a release.
func (a *App) SetUpdateAPI(base string) {
	a.upd.mu.Lock()
	defer a.upd.mu.Unlock()
	c := *a.upd.client
	c.API = base
	a.upd.client = &c
}

// UpdateStatus implements api.Updater.
func (a *App) UpdateStatus() api.UpdateStatus {
	a.mu.Lock()
	daily := a.cfg.DailyUpdateCheck()
	a.mu.Unlock()
	s := a.upd
	s.mu.Lock()
	defer s.mu.Unlock()
	st := api.UpdateStatus{Version: a.version, Error: s.err, Daily: daily, Installing: s.installing}
	if !s.checked.IsZero() {
		t := s.checked
		st.Checked = &t
	}
	if s.latest.Version != "" {
		st.Latest, st.ReleaseURL = s.latest.Version, s.latest.URL
		st.Newer = update.Newer(s.latest.Version, a.version)
		if !s.latest.Published.IsZero() {
			p := s.latest.Published
			st.Published = &p
		}
	}
	if st.Latest != "" && st.Latest != a.version {
		st.WhyNot = a.whyNotLocked()
	}
	st.CanInstall = st.Newer && st.WhyNot == "" && !s.installing
	return st
}

// whyNotLocked says why this benchhub cannot replace itself, or "".
func (a *App) whyNotLocked() string {
	switch {
	case !update.FromRelease(a.version):
		return fmt.Sprintf("this is a development build (%s); download a release from GitHub to update it", a.version)
	case a.upd.exe == "" || a.upd.restart == nil:
		return "this benchhub was not started in a way that lets it restart itself"
	}
	return ""
}

// CheckUpdate implements api.Updater.
func (a *App) CheckUpdate(ctx context.Context) api.UpdateStatus {
	s := a.upd
	s.mu.Lock()
	client := s.client
	s.mu.Unlock()
	rel, err := client.Latest(ctx)
	s.mu.Lock()
	s.checked = time.Now()
	if err != nil {
		s.err = err.Error()
	} else {
		s.err, s.latest = "", rel
	}
	s.mu.Unlock()
	if err != nil {
		a.logger.Info("checking for a newer release failed", "error", err)
	} else if update.Newer(rel.Version, a.version) {
		a.logger.Info("a newer release is available", "version", rel.Version, "running", a.version)
	}
	return a.UpdateStatus()
}

// InstallUpdate implements api.Updater.
func (a *App) InstallUpdate(ctx context.Context) (api.UpdateStatus, error) {
	s := a.upd
	s.mu.Lock()
	switch {
	case s.installing:
		s.mu.Unlock()
		return api.UpdateStatus{}, fmt.Errorf("%w: an update is already being installed", api.ErrCannotUpdate)
	case s.latest.Version == "" || !update.Newer(s.latest.Version, a.version):
		s.mu.Unlock()
		return api.UpdateStatus{}, fmt.Errorf("%w: no newer release was found; check for updates first", api.ErrCannotUpdate)
	}
	if why := a.whyNotLocked(); why != "" {
		s.mu.Unlock()
		return api.UpdateStatus{}, fmt.Errorf("%w: %s", api.ErrCannotUpdate, why)
	}
	// The restart would stop the flash and leave the chip half-written.
	// New flashes are held off first, so none starts after the check.
	s.holdFlashes.Store(true)
	if dev, what := a.flashing(); dev != "" {
		s.holdFlashes.Store(false)
		s.mu.Unlock()
		return api.UpdateStatus{}, fmt.Errorf("%w: device %s is being flashed (%s); install the update when it is done", api.ErrCannotUpdate, dev, what)
	}
	s.installing = true
	rel, exe, restart, client := s.latest, s.exe, s.restart, s.client
	s.mu.Unlock()

	fail := func(err error) (api.UpdateStatus, error) {
		s.mu.Lock()
		s.installing = false
		s.holdFlashes.Store(false)
		s.mu.Unlock()
		a.logger.Warn("update failed", "version", rel.Version, "error", err)
		return api.UpdateStatus{}, fmt.Errorf("%w: %v", api.ErrUpdateFailed, err)
	}
	next := exe + ".new"
	if err := client.Download(ctx, rel, runtime.GOOS, runtime.GOARCH, next); err != nil {
		return fail(err)
	}
	if err := update.Replace(exe, next); err != nil {
		return fail(err)
	}
	reconnect := a.connectedNames()
	a.logger.Info("updated; restarting", "from", a.version, "to", rel.Version, "reconnect", reconnect)
	time.AfterFunc(restartDelay, func() { restart(reconnect) })
	return a.UpdateStatus(), nil
}

// flashGate refuses a new flash while an update installs.
func (a *App) flashGate() error {
	if a.upd.holdFlashes.Load() {
		return target.ErrUpdating
	}
	return nil
}

// flashing names a device whose chip is being flashed, and the flash.
func (a *App) flashing() (device, what string) {
	for _, t := range a.Registry.All() {
		if what, _ := t.Flashing(); what != "" {
			return t.Name, what
		}
	}
	return "", ""
}

// connectedNames lists the devices whose ports are open.
func (a *App) connectedNames() []string {
	a.mu.Lock()
	defer a.mu.Unlock()
	names := make([]string, 0, len(a.runners))
	for n := range a.runners {
		names = append(names, n)
	}
	slices.Sort(names)
	return names
}

// ConnectAgain connects the named devices, those that were connected when
// benchhub restarted after an update. Devices removed meanwhile, or whose
// ports another device now uses, are left alone.
func (a *App) ConnectAgain(names []string) {
	by := target.Actor{Kind: target.KindHuman, Name: auth.SystemName, Admin: true}
	for _, n := range names {
		if err := a.connect(n, by, false); err != nil {
			a.logger.Info("not connecting again after the update", "device", n, "error", err)
		}
	}
}

// updateLoop asks GitHub for a newer release a minute after the start and
// then once a day, while the configuration allows it. It only looks:
// installing is the administrator's decision.
func (a *App) updateLoop(ctx context.Context) {
	a.upd.mu.Lock()
	wait := a.upd.first
	a.upd.mu.Unlock()
	for {
		select {
		case <-ctx.Done():
			return
		case <-time.After(wait):
		}
		a.upd.mu.Lock()
		wait = a.upd.every
		a.upd.mu.Unlock()
		a.mu.Lock()
		on := a.cfg.DailyUpdateCheck()
		a.mu.Unlock()
		if on {
			a.CheckUpdate(ctx)
		}
	}
}
