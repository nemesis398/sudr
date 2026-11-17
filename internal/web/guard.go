// SPDX-License-Identifier: AGPL-3.0-or-later

package web

import (
	"crypto/subtle"
	"net/http"
	"strings"
)

// contentSecurityPolicy lets a page load its own scripts, styles and images
// and nothing else: no plugin, no base URL, no form target, and no framing.
const contentSecurityPolicy = "default-src 'none'; script-src 'self'; style-src 'self'; img-src 'self'; connect-src 'self'; form-action 'self'; frame-ancestors 'none'; base-uri 'none'"

// Guard protects next from other web pages and from DNS rebinding.
//
// Every request must carry the Host of the site, which stops a hostile name
// that resolves to the service from reading the page. One path is exempt:
// GET /healthz answers ok to any host, because it carries no data and the
// health checker sends the address of the container. A HEAD is exempt with
// it, because the route answers that too.
//
// Every request that is not a GET or a HEAD must be a POST, and it must carry
// the token in the header X-Sudr-Token and an Origin that is absent or equal
// to the site's own origin; an empty token lets no write through, since an
// empty header would match it.
//
// The sign-in and the first-run page are the two writes that carry no token:
// they are written without a session, and the token reaches the browser only
// through the layout of a page that has one. Handing the token out on the
// sign-in page would make it public and take away its protection of every
// other write, so the guard exempts these two paths by name and keeps the
// other rules for them (spec §3.5).
//
// A request that the browser marks as coming from another site
// (Sec-Fetch-Site of cross-site or same-site) is refused unless it is a
// top-level navigation to one of the pages (a document load, not a frame), so
// another site can link to a tab but cannot read the transcript, the profile
// or the event stream, and cannot frame a page.
//
// Every answer, the refusals included, carries the security headers.
func Guard(next http.Handler, publicHost, publicOrigin, token string) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("Content-Security-Policy", contentSecurityPolicy)
		h.Set("X-Frame-Options", "DENY")
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("Referrer-Policy", "same-origin")

		if (r.Method == http.MethodGet || r.Method == http.MethodHead) && r.URL.Path == "/healthz" {
			next.ServeHTTP(w, r)
			return
		}
		if r.Host != publicHost {
			http.Error(w, "Forbidden: unexpected host.", http.StatusForbidden)
			return
		}
		if crossSite(r) && !pageNavigation(r) {
			http.Error(w, "Forbidden: another site may link to súðr's pages but not read from it.", http.StatusForbidden)
			return
		}
		switch r.Method {
		case http.MethodGet, http.MethodHead:
		case http.MethodPost:
			if o := r.Header.Get("Origin"); o != "" && o != publicOrigin {
				http.Error(w, "Forbidden: unexpected origin.", http.StatusForbidden)
				return
			}
			if !openWrite(r.URL.Path) {
				got := r.Header.Get("X-Sudr-Token")
				if token == "" || subtle.ConstantTimeCompare([]byte(got), []byte(token)) != 1 {
					http.Error(w, "Forbidden: missing or wrong token. Reload the page.", http.StatusForbidden)
					return
				}
			}
		default:
			http.Error(w, "Method not allowed.", http.StatusMethodNotAllowed)
			return
		}
		next.ServeHTTP(w, r)
	})
}

// openWrite tells whether a path is one of the writes that carry no token.
//
// The list is short and named: the sign-in and the first-run page. Every
// other write needs the token of the session.
func openWrite(path string) bool {
	switch path {
	case "/signin", "/signin/first":
		return true
	}
	return false
}

// crossSite reports whether the browser says the request comes from another
// site.
func crossSite(r *http.Request) bool {
	site := r.Header.Get("Sec-Fetch-Site")
	return site == "cross-site" || site == "same-site"
}

// pages are the paths another site may navigate to: a link to a tab is
// allowed, a fetch of its data is not.
var pages = map[string]bool{
	"/":              true,
	"/transcripts":   true,
	"/vocabulary":    true,
	"/profile":       true,
	"/login":         true,
	"/auth/callback": true,
}

// pageNavigation reports whether r opens one of the pages as a document of
// its own: a link followed, not a frame, a fetch or a form post.
func pageNavigation(r *http.Request) bool {
	return r.Method == http.MethodGet &&
		r.Header.Get("Sec-Fetch-Mode") == "navigate" &&
		r.Header.Get("Sec-Fetch-Dest") == "document" &&
		pagePath(r.URL.Path)
}

// pagePath tells whether a path is one of the pages. The transcript page is a
// page with its number, but not with a path below it.
func pagePath(path string) bool {
	if pages[path] {
		return true
	}
	rest, ok := strings.CutPrefix(path, "/transcript/")
	if !ok {
		return false
	}
	// The rest has to be a recording number as the router reads it, so that
	// the two cannot disagree about a path such as /transcript/0.
	_, ok = jobID(rest)
	return ok
}
