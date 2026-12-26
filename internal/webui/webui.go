// Package webui embeds the browser terminal served at "/".
package webui

import (
	"embed"
	"io/fs"
	"net/http"
	"strings"
)

//go:embed static
var files embed.FS

// csp allows only same-origin scripts. xterm.js sets inline styles, hence
// 'unsafe-inline' for styles.
const csp = "default-src 'self'; script-src 'self'; style-src 'self' 'unsafe-inline'; " +
	"connect-src 'self'; img-src 'self' data:; frame-ancestors 'none'; base-uri 'none'"

// Handler serves the embedded web UI.
func Handler() http.Handler {
	sub, err := fs.Sub(files, "static")
	if err != nil {
		panic(err)
	}
	fileServer := http.FileServerFS(sub)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Security-Policy", csp)
		w.Header().Set("Cache-Control", "no-cache")
		if strings.HasSuffix(r.URL.Path, ".woff2") {
			// The page itself must be current after an update. The font
			// hardly ever changes and is larger than all the rest.
			w.Header().Set("Cache-Control", "max-age=604800")
		}
		fileServer.ServeHTTP(w, r)
	})
}
