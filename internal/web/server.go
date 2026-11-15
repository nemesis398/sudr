// SPDX-License-Identifier: AGPL-3.0-or-later

// Package web serves súðr's pages.
package web

import (
	"bytes"
	"html/template"
	"net/http"

	"github.com/nemesis398/sudr/internal/auth"
	"github.com/nemesis398/sudr/internal/config"
	"github.com/nemesis398/sudr/internal/say"
	webassets "github.com/nemesis398/sudr/web"
)

// Deps holds what the server needs from the rest of the program.
type Deps struct {
	// Token is the secret every write has to carry (spec §8).
	Token string
	// OIDC is the sign-in: the login, the callback and the logout, and the
	// sessions that stand in front of the pages (spec §8).
	OIDC *auth.OIDC
}

// Server holds the templates, the token and the sign-in.
type Server struct {
	cfg  config.Config
	deps Deps
	tpl  *template.Template
}

// New builds the server. The templates are embedded, so a parse error is a
// bug in the binary and panics at the start.
//
// A server without a sign-in has no pages: the health check and the static
// files answer, everything else is not there. The sign-in is built by the
// program itself, so this is the case of a test that wants a server and
// nothing else.
func New(cfg config.Config, deps Deps) *Server {
	return &Server{
		cfg:  cfg,
		deps: deps,
		tpl:  template.Must(template.ParseFS(webassets.Assets, "templates/*.html")),
	}
}

// Handler returns the routes behind the request guard.
//
// The health check and the two steps of the sign-in answer without a
// session. Every other page asks for one, and the sign-out does too.
func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", s.health)

	if s.deps.OIDC != nil {
		require := s.deps.OIDC.Sessions.Require
		mux.HandleFunc("GET /login", s.deps.OIDC.Login)
		mux.HandleFunc("GET /auth/callback", s.deps.OIDC.Callback)
		mux.Handle("POST /logout", require(http.HandlerFunc(s.deps.OIDC.Logout)))
		mux.Handle("GET /{$}", require(s.page("overview")))
		mux.Handle("GET /transcripts", require(s.page("transcripts")))
		mux.Handle("GET /transcript/{id}", require(s.page("transcript")))
		mux.Handle("GET /vocabulary", require(s.page("vocabulary")))
		mux.Handle("GET /settings", require(s.page("settings")))
	}

	return Guard(staticFirst(mux), s.cfg.PublicHost(), s.cfg.PublicOrigin(), s.deps.Token)
}

// health answers the health check. It carries no data.
func (s *Server) health(w http.ResponseWriter, r *http.Request) {
	w.Write([]byte("ok"))
}

// pageData is what the layout template draws.
type pageData struct {
	Token string
	Page  string
	// Person is the name of the reader. It comes with the session.
	Person string
	Space  string
	Tabs   []tab
	Search string
	House  string
}

// tab is one of the bar's pages.
type tab struct {
	Key   string
	Label string
	Href  string
}

// tabs are the bar's pages in the order the bar shows them. The labels come
// from say, so that the wording is written in one place.
var tabs = []tab{
	{Key: "overview", Label: say.TabOverview, Href: "/"},
	{Key: "transcripts", Label: say.TabTranscripts, Href: "/transcripts"},
	{Key: "vocabulary", Label: say.TabVocabulary, Href: "/vocabulary"},
	{Key: "settings", Label: say.TabSettings, Href: "/settings"},
}

// page answers one of the bar's pages with the layout. The pages carry the
// bar and the footer; what stands between them comes with the tasks that
// fill them.
func (s *Server) page(key string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		var buf bytes.Buffer
		data := pageData{
			Token:  s.deps.Token,
			Page:   key,
			Person: auth.FromContext(r.Context()),
			Space:  space(r),
			Tabs:   tabs,
			Search: say.SearchPlaceholder,
			House:  say.SpaceHousehold,
		}
		if err := s.tpl.ExecuteTemplate(&buf, "layout.html", data); err != nil {
			http.Error(w, "the page could not be drawn", http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Write(buf.Bytes())
	}
}

// space is the view the reader asked for: their own or the household's.
func space(r *http.Request) string {
	if r.URL.Query().Get("space") == "household" {
		return "household"
	}
	return "own"
}
