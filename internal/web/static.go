// SPDX-License-Identifier: AGPL-3.0-or-later

package web

import (
	"io/fs"
	"net/http"
	"strings"

	webassets "github.com/nemesis398/sudr/web"
)

// staticPrefix is where the static files are mounted.
const staticPrefix = "/static/"

// Static serves the static files of the tree. It answers a path under
// /static/ with the file it names and every other path with a 404, so it can
// stand in front of the router: the router answers a path with dot segments,
// such as /static/../go.mod, with a redirect to the cleaned path, and a
// probe of the tree should see a 404.
func Static() http.Handler {
	files, err := fs.Sub(webassets.Assets, "static")
	if err != nil {
		// The tree is embedded, so this cannot happen.
		panic(err)
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		name, ok := staticName(r.URL.Path)
		if !ok {
			http.NotFound(w, r)
			return
		}
		content, err := fs.ReadFile(files, name)
		if err != nil {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", contentType(name))
		w.Write(content)
	})
}

// staticFirst serves the static files before the router, and passes every
// other request on.
func staticFirst(next http.Handler) http.Handler {
	static := Static()
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, staticPrefix) {
			static.ServeHTTP(w, r)
			return
		}
		next.ServeHTTP(w, r)
	})
}

// staticName gives the name of the file a path under /static/ names. It
// refuses a path that names no file, a directory, or a file outside the tree.
func staticName(urlPath string) (string, bool) {
	if !strings.HasPrefix(urlPath, staticPrefix) {
		return "", false
	}
	name := urlPath[len(staticPrefix):]
	if name == "" || strings.HasSuffix(name, "/") || !fs.ValidPath(name) {
		return "", false
	}
	return name, true
}

// contentType is the type the browser expects of a static file. The types are
// named here and not looked up, because the lookup reads the mime.types of
// the machine, which may answer without the charset.
func contentType(name string) string {
	switch {
	case strings.HasSuffix(name, ".css"):
		return "text/css; charset=utf-8"
	case strings.HasSuffix(name, ".mjs"):
		return "text/javascript; charset=utf-8"
	}
	return "application/octet-stream"
}
