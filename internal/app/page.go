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
// makes: those come from this machine, addressed to it by a loopback name,
// and from benchhub's own page in a browser, which says where a request
// comes from in Sec-Fetch-Site: same-origin for the page's own requests,
// none for an address typed in. Agents and command-line clients send no
// such header, and a request another site's page starts (cross-site, or
// same-site from another port) must not stop the launcher from opening a
// tab. Whether the page is signed in does not matter: noticing grants
// nothing.
func (p *pageWatch) wrap(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		site := r.Header.Get("Sec-Fetch-Site")
		if (site == "same-origin" || site == "none") && auth.IsLocal(r) {
			p.once.Do(func() { close(p.seen) })
		}
		next.ServeHTTP(w, r)
	})
}

// PageSeen is closed once a web page open in a browser on this machine has
// talked to benchhub. A page left open by an earlier run does so within
// seconds of a restart, which tells the caller not to open another one.
func (a *App) PageSeen() <-chan struct{} { return a.page.seen }
