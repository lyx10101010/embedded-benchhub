package app

import (
	"net/http"
	"sync"

	"github.com/lyx10101010/embedded-benchhub/internal/auth"
)

// pageWatch notices the first request of a web page that is open in a
// browser on this machine.
type pageWatch struct {
	once sync.Once
	seen chan struct{}
}

func newPageWatch() *pageWatch { return &pageWatch{seen: make(chan struct{})} }

// wrap passes every request on to next and notes the ones a local page
// makes: those carry the header only a page served by benchhub can set, and
// come from this machine. Agents and command-line clients use tokens.
func (p *pageWatch) wrap(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get(auth.LocalHeader) != "" && auth.IsLocal(r) {
			p.once.Do(func() { close(p.seen) })
		}
		next.ServeHTTP(w, r)
	})
}

// PageSeen is closed once a web page open in a browser on this machine has
// talked to benchhub. A page left open by an earlier run does so within
// seconds of a restart, which tells the caller not to open another one.
func (a *App) PageSeen() <-chan struct{} { return a.page.seen }
