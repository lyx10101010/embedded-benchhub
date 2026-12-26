package app

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/lyx10101010/embedded-benchhub/internal/api"
	"github.com/lyx10101010/embedded-benchhub/internal/audit"
	"github.com/lyx10101010/embedded-benchhub/internal/config"
	"github.com/lyx10101010/embedded-benchhub/internal/folder"
)

// recheckFolders is how soon Health looks again at folders it has reason
// to doubt. Folders in order are checked at the start only.
var recheckFolders = 5 * time.Second

// ownFolder is a folder benchhub keeps its files in, and what is lost
// while it cannot write there.
type ownFolder struct{ dir, loses string }

// folderHealth is what the last check of benchhub's own folders found.
type folderHealth struct {
	problems []api.FolderProblem
	checked  time.Time
	// saveErr is why the configuration could not be saved last time.
	saveErr error
}

// saveLocked writes the configuration next. A failure has Health check the
// folders. a.mu must be held.
func (a *App) saveLocked(next *config.Config) error {
	err := next.Save()
	a.health.saveErr = err
	return err
}

// checkFolders writes a test file to each of benchhub's own folders and
// logs those that fail.
func (a *App) checkFolders() {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.checkFoldersLocked()
	for _, p := range a.health.problems {
		a.logger.Warn("benchhub cannot write to its own folder", "folder", p.Path, "not saved", strings.Join(p.Loses, ", "), "error", p.Error)
	}
}

func (a *App) checkFoldersLocked() {
	var own []ownFolder
	if a.cfg.Path != "" {
		own = append(own, ownFolder{filepath.Dir(a.cfg.Path), api.LosesSettings})
	}
	own = append(own, ownFolder{a.cfg.ResolvedLogDir(), api.LosesLogs}, ownFolder{a.cfg.ResolvedUploadDir(), api.LosesUploads})
	a.health.problems = nil
	for _, o := range own {
		if err := folder.Check(o.dir); err != nil {
			a.health.problems = addProblem(a.health.problems, o, err)
		}
	}
	a.health.checked = time.Now()
}

// Health implements api.Manager. It checks the folders again while one is
// known to fail or something could not be saved, so a problem shows soon
// and goes away once it is fixed.
func (a *App) Health() api.Health {
	a.mu.Lock()
	defer a.mu.Unlock()
	logs := []*audit.Log{a.bleLog, a.meshLog}
	for _, l := range a.logs {
		logs = append(logs, l)
	}
	var logErrs []error
	for _, l := range logs {
		if l == nil {
			continue
		}
		if err := l.Err(); err != nil {
			logErrs = append(logErrs, err)
		}
	}
	doubt := len(a.health.problems) > 0 || a.health.saveErr != nil || a.uploads.Err() != nil || len(logErrs) > 0
	if doubt && time.Since(a.health.checked) >= recheckFolders {
		a.checkFoldersLocked()
	}
	out := append([]api.FolderProblem{}, a.health.problems...)
	// A log can fail in a folder that takes a small file: a full disk, or
	// a folder of one board that belongs to another account.
	for _, err := range logErrs {
		var fe *folder.Error
		if errors.As(err, &fe) {
			out = addProblem(out, ownFolder{fe.Dir, api.LosesLogs}, err)
		}
	}
	return api.Health{Folders: out}
}

// addProblem adds the failure err of o to problems. A folder inside one
// that fails already is the same problem: benchhub's folders usually are
// in one place, and moving that fixes them all.
func addProblem(problems []api.FolderProblem, o ownFolder, err error) []api.FolderProblem {
	dir := o.dir
	if abs, e := filepath.Abs(dir); e == nil {
		dir = abs
	}
	for i, p := range problems {
		rel, e := filepath.Rel(p.Path, dir)
		if e != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
			continue
		}
		for _, l := range p.Loses {
			if l == o.loses {
				return problems
			}
		}
		problems[i].Loses = append(p.Loses[:len(p.Loses):len(p.Loses)], o.loses)
		return problems
	}
	return append(problems, api.FolderProblem{Path: dir, Loses: []string{o.loses}, Error: systemError(err)})
}

// systemError is what the system said, without the name of the file that
// happened to be written.
func systemError(err error) string {
	var pe *fs.PathError
	var le *os.LinkError
	switch {
	case errors.As(err, &pe):
		return pe.Err.Error()
	case errors.As(err, &le):
		return le.Err.Error()
	}
	return err.Error()
}
