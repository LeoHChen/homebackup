// Package web serves the browser dashboard: a single page that talks to the
// API with the same device tokens as the apps.
package web

import (
	"embed"
	"io/fs"
	"net/http"
	"net/url"
	"strings"
)

//go:embed static
var static embed.FS

// Handler serves the dashboard at "/", its assets under /static/, the page
// behind a share link at /s/<id> with its assets under /s/_static/, and 404
// for everything else (API paths are matched before it).
//
// The pages name their script and style sheet with the server's version
// ("app.js?v=1.2.3"). A page is never served from a cache, so after an
// update the browser is told a new address for the script and cannot go on
// running the old one, whatever it or something between it and the server
// has kept.
func Handler(version string) http.Handler {
	sub, err := fs.Sub(static, "static")
	if err != nil {
		panic(err)
	}
	page := func(name string) []byte {
		b, err := fs.ReadFile(sub, name)
		if err != nil {
			panic(err)
		}
		s := string(b)
		v := "?v=" + url.QueryEscape(version)
		for _, asset := range []string{"/static/appearance.js", "/s/_static/appearance.js", "/static/app.js", "/static/style.css", "/s/_static/share.js", "/s/_static/style.css"} {
			s = strings.ReplaceAll(s, `"`+asset+`"`, `"`+asset+v+`"`)
		}
		// The script compares this with the version the server reports, to
		// say when a page left open has become old.
		s = strings.Replace(s, "<head>", "<head>\n<meta name=\"hb-version\" content=\""+strings.NewReplacer(`"`, "", "<", "", ">", "", "&", "").Replace(version)+"\">", 1)
		return []byte(s)
	}
	index, share := page("index.html"), page("share.html")
	html := func(w http.ResponseWriter, b []byte) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = w.Write(b)
	}
	files := http.StripPrefix("/static/", http.FileServer(http.FS(sub)))
	shareFiles := http.StripPrefix("/s/_static/", http.FileServer(http.FS(sub)))
	// An asset asked for by this version's address never changes; any other
	// request for it is answered afresh.
	assetCache := func(w http.ResponseWriter, r *http.Request) {
		if version != "" && r.URL.Query().Get("v") == version {
			w.Header().Set("Cache-Control", "private, max-age=31536000, immutable")
		} else {
			w.Header().Set("Cache-Control", "no-store")
		}
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/":
			w.Header().Set("Cache-Control", "no-store")
			html(w, index)
		case r.URL.Path == "/favicon.ico":
			w.Header().Set("Content-Type", "image/svg+xml")
			http.ServeFileFS(w, r, sub, "icon.svg")
		case strings.HasPrefix(r.URL.Path, "/static/"):
			assetCache(w, r)
			files.ServeHTTP(w, r)
		case strings.HasPrefix(r.URL.Path, "/s/_static/"):
			// The same assets under /s/, so that a share page needs nothing
			// outside the one path that is opened to guests.
			assetCache(w, r)
			shareFiles.ServeHTTP(w, r)
		case strings.HasPrefix(r.URL.Path, "/s/") && !strings.Contains(strings.TrimPrefix(r.URL.Path, "/s/"), "/") && len(r.URL.Path) > len("/s/"):
			// A share link. The page asks the API whether the link is good.
			w.Header().Set("Cache-Control", "no-store")
			w.Header().Set("X-Robots-Tag", "noindex, nofollow")
			w.Header().Set("Referrer-Policy", "no-referrer")
			html(w, share)
		default:
			http.NotFound(w, r)
		}
	})
}
