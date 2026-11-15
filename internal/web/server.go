// SPDX-License-Identifier: AGPL-3.0-or-later

// Package web serves súðr's pages.
package web

import (
	"bytes"
	"html/template"
	"net/http"

	"github.com/nemesis398/sudr/internal/config"
	"github.com/nemesis398/sudr/internal/say"
	webassets "github.com/nemesis398/sudr/web"
)

// Deps holds what the server needs from the rest of the program.
type Deps struct {
	// Token is the secret every write has to carry (spec §8).
	Token string
}

// Server holds the templates and the token.
type Server struct {
	cfg  config.Config
	deps Deps
	tpl  *template.Template
}

// New builds the server. The templates are embedded, so a parse error is a
// bug in the binary and panics at the start.
func New(cfg config.Config, deps Deps) *Server {
	return &Server{
		cfg:  cfg,
		deps: deps,
		tpl:  template.Must(template.ParseFS(webassets.Assets, "templates/*.html")),
	}
}

// Handler returns the routes behind the request guard.
func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", s.health)
	mux.HandleFunc("GET /{$}", s.page("overview"))
	mux.HandleFunc("GET /transcripts", s.page("transcripts"))
	mux.HandleFunc("GET /transcript/{id}", s.page("transcript"))
	mux.HandleFunc("GET /vocabulary", s.page("vocabulary"))
	mux.HandleFunc("GET /settings", s.page("settings"))
	mux.HandleFunc("GET /login", s.page("login"))
	mux.HandleFunc("GET /auth/callback", s.page("callback"))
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
