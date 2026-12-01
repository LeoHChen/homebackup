// Package web serves the browser dashboard: a single page that talks to the
// API with the same device tokens as the apps.
package web

import (
	"embed"
	"io/fs"
	"net/http"
	"strings"
)

//go:embed static
var static embed.FS

// Handler serves the dashboard at "/", its assets under /static/, the page
// behind a share link at /s/<id> with its assets under /s/_static/, and 404
// for everything else (API paths are matched before it).
func Handler() http.Handler {
	sub, err := fs.Sub(static, "static")
	if err != nil {
		panic(err)
	}
	files := http.StripPrefix("/static/", http.FileServer(http.FS(sub)))
	shareFiles := http.StripPrefix("/s/_static/", http.FileServer(http.FS(sub)))
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/":
			w.Header().Set("Cache-Control", "no-cache")
			http.ServeFileFS(w, r, sub, "index.html")
		case r.URL.Path == "/favicon.ico":
			w.Header().Set("Content-Type", "image/svg+xml")
			http.ServeFileFS(w, r, sub, "icon.svg")
		case strings.HasPrefix(r.URL.Path, "/static/"):
			w.Header().Set("Cache-Control", "no-cache")
			files.ServeHTTP(w, r)
		case strings.HasPrefix(r.URL.Path, "/s/_static/"):
			// The same assets under /s/, so that a share page needs nothing
			// outside the one path that is opened to guests.
			w.Header().Set("Cache-Control", "no-cache")
			shareFiles.ServeHTTP(w, r)
		case strings.HasPrefix(r.URL.Path, "/s/") && !strings.Contains(strings.TrimPrefix(r.URL.Path, "/s/"), "/") && len(r.URL.Path) > len("/s/"):
			// A share link. The page asks the API whether the link is good.
			w.Header().Set("Cache-Control", "no-store")
			w.Header().Set("X-Robots-Tag", "noindex, nofollow")
			w.Header().Set("Referrer-Policy", "no-referrer")
			http.ServeFileFS(w, r, sub, "share.html")
		default:
			http.NotFound(w, r)
		}
	})
}
