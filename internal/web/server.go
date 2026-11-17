// SPDX-License-Identifier: AGPL-3.0-or-later

// Package web serves súðr's pages.
package web

import (
	"bytes"
	"context"
	"html/template"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"sync"

	"github.com/nemesis398/sudr/internal/archive"
	"github.com/nemesis398/sudr/internal/auth"
	"github.com/nemesis398/sudr/internal/config"
	"github.com/nemesis398/sudr/internal/queue"
	"github.com/nemesis398/sudr/internal/say"
	"github.com/nemesis398/sudr/internal/store"
	webassets "github.com/nemesis398/sudr/web"
)

// Deps holds what the server needs from the rest of the program.
type Deps struct {
	// Store holds the recordings and their transcripts.
	Store *store.Store
	// Queue works the recordings through the engines.
	Queue *queue.Queue
	// Mover moves the recordings off the server, once their transcript is
	// saved.
	Mover *archive.Mover
	// Hub tells the open pages that something changed.
	Hub *Hub
	// Sessions sign the session cookie and check it.
	Sessions auth.Sessions
	// OIDC is the sign-in through the identity provider. Without one the
	// accounts of the house have their own passwords (spec §3.2).
	OIDC *auth.OIDC
	// Lockout counts the wrong tries of the sign-in. Without one the
	// server makes one.
	Lockout *auth.Lockout
	// Token is the secret every write has to carry (spec §8).
	Token string
	// StateDir is where the uploads and the transcripts live.
	StateDir string
	// Limits are the limits of an upload (spec §5.3).
	Limits Limits
}

// Server holds the templates, the token and the sign-in.
type Server struct {
	cfg  config.Config
	deps Deps
	tpl  *template.Template
	// gate asks for a session before the pages. It is a field, so that a
	// test can put a person into the context itself (auth.WithPerson) and
	// use the same routes.
	gate func(http.Handler) http.Handler
	// mu guards the answers of the last check of the engines.
	mu sync.Mutex
	// engines are the answers of the last check, so that the page shows
	// them after the button was pressed.
	engines []engineRow
}

// New builds the server. The templates are embedded, so a parse error is a
// bug in the binary and panics at the start.
//
// A server without a session key has no pages: the health check and the
// static files answer, everything else is not there. The session key is made
// by the program itself, so this is the case of a test that wants a server
// and nothing else.
func New(cfg config.Config, deps Deps) *Server {
	if deps.Limits.Free == nil {
		deps.Limits.Free = DefaultLimits().Free
	}
	if deps.Lockout == nil {
		deps.Lockout = auth.NewLockout()
	}
	// The pages and the sign-in are behind the same sessions, unless the
	// service says otherwise: the cookie that the sign-in writes has to be
	// one that the pages accept.
	if len(deps.Sessions.Key) == 0 && deps.OIDC != nil {
		deps.Sessions = deps.OIDC.Sessions
	}
	s := &Server{
		cfg:  cfg,
		deps: deps,
		tpl:  template.Must(template.ParseFS(webassets.Assets, "templates/*.html")),
	}
	s.gate = s.session
	if deps.Hub != nil {
		deps.Hub.SetRender(s.fragments)
	}
	return s
}

// Handler returns the routes behind the request guard.
//
// The health check and the static files answer without a session. Every
// other page and every write asks for one, and the sign-out does too.
func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	s.routes(mux)
	return Guard(staticFirst(mux), s.cfg.PublicHost(), s.cfg.PublicOrigin(), s.deps.Token)
}

// routes registers the paths of the service.
//
// The pages and the writes ask for a session in the gate; the sign-in and
// the health check do not.
func (s *Server) routes(mux *http.ServeMux) {
	mux.HandleFunc("GET /healthz", s.health)

	// The sign-in needs a session key: without one there is nobody to
	// sign in, and a server without a key is one that was not started
	// properly.
	if len(s.deps.Sessions.Key) > 0 {
		// The sign-in is not behind the gate: the reader has no session
		// yet.
		mux.HandleFunc("GET /login", s.signInPage)
		mux.HandleFunc("POST /signin", s.signInWithPassword)
		mux.HandleFunc("POST /signin/first", s.signInFirst)
		mux.HandleFunc("GET /login/provider", s.signInWithProvider)
		mux.HandleFunc("GET /auth/callback", s.providerCallback)
		// The link of the house's sign-in belongs to the account that is
		// signed in, so it asks for a session.
		mux.Handle("GET /profile/link", s.gate(http.HandlerFunc(s.startLink)))
		mux.Handle("POST /logout", s.gate(http.HandlerFunc(s.signOut)))
	}

	mux.Handle("GET /{$}", s.gate(s.page("overview")))
	mux.Handle("GET /transcripts", s.gate(s.page("transcripts")))
	mux.Handle("GET /vocabulary", s.gate(s.page("vocabulary")))
	mux.Handle("GET /profile", s.gate(s.page("profile")))
	// The settings page is the profile page now (spec §4). The old address
	// leads there, so that a bookmark of it still works.
	mux.HandleFunc("GET /settings", func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "/profile", http.StatusSeeOther)
	})
	mux.Handle("GET /events", s.gate(http.HandlerFunc(s.events)))

	mux.Handle("GET /transcript/{id}", s.gate(http.HandlerFunc(s.transcript)))
	mux.Handle("GET /transcript/{id}/data", s.gate(http.HandlerFunc(s.transcriptData)))
	mux.Handle("GET /transcript/{id}/export/{format}", s.gate(http.HandlerFunc(s.transcriptExport)))
	mux.Handle("POST /transcript/{id}/share", s.gate(http.HandlerFunc(s.share)))

	mux.Handle("POST /jobs", s.gate(http.HandlerFunc(s.upload)))
	mux.Handle("POST /jobs/reorder", s.gate(http.HandlerFunc(s.reorder)))
	mux.Handle("POST /jobs/{id}/{action}", s.gate(http.HandlerFunc(s.action)))
	mux.Handle("POST /vocabulary", s.gate(http.HandlerFunc(s.saveVocabulary)))
	mux.Handle("POST /profile/name", s.gate(http.HandlerFunc(s.profileName)))
	mux.Handle("POST /profile/password", s.gate(http.HandlerFunc(s.profilePassword)))
	mux.Handle("POST /profile/link/remove", s.gate(http.HandlerFunc(s.profileLinkRemove)))
	mux.Handle("POST /profile/delete", s.gate(http.HandlerFunc(s.profileDelete)))
	mux.Handle("POST /profile/archive", s.gate(http.HandlerFunc(s.saveArchive)))
	mux.Handle("POST /profile/archive/remove", s.gate(http.HandlerFunc(s.removeArchive)))

	// The panel of the admin is for the admins, and a person who is not one
	// gets a refusal and not a page (spec §6).
	mux.Handle("GET /admin", s.gate(s.admin(s.page("admin"))))
	mux.Handle("POST /admin/account", s.gate(s.admin(http.HandlerFunc(s.adminAccount))))
	mux.Handle("POST /admin/account/password", s.gate(s.admin(http.HandlerFunc(s.adminPassword))))
	mux.Handle("POST /admin/account/{username}/{action}", s.gate(s.admin(http.HandlerFunc(s.adminChange))))
	mux.Handle("POST /admin/housekeeping", s.gate(s.admin(http.HandlerFunc(s.housekeeping))))
	mux.Handle("POST /admin/engines", s.gate(s.admin(http.HandlerFunc(s.checkEngines))))
}

// session asks for a session before the pages.
//
// A server without a session key has no pages: the health check and the
// static files answer, everything else is not there.
func (s *Server) session(next http.Handler) http.Handler {
	if len(s.deps.Sessions.Key) == 0 {
		return http.NotFoundHandler()
	}
	return s.deps.Sessions.Require(next, s.current)
}

// current tells whether a signed session is still good: its account is
// there, is not switched off, and has not ended its sessions since the
// cookie was signed.
//
// The account is read on every request, so that switching it off or a
// sign-out on another device ends the session at once and not when the
// cookie runs out. An account that cannot be read lets nobody in.
func (s *Server) current(ctx context.Context, person string, epoch int64) bool {
	account, ok, err := s.account(ctx, person)
	if err != nil {
		slog.Error("the account of the session could not be read", "error", err)
		return false
	}
	return ok && !account.IsDisabled && account.SessionEpoch == epoch
}

// health answers the health check. It carries no data.
func (s *Server) health(w http.ResponseWriter, r *http.Request) {
	w.Write([]byte("ok"))
}

// pageData is what the layout template draws.
type pageData struct {
	Token string
	Page  string
	// DisplayName is the name the bar shows: the display name of the
	// account of the reader.
	DisplayName string
	Tabs        []tab
	Search      string
	// Query is what the reader searched for. The search field of the bar
	// keeps it.
	Query string
	// Keep is the label of the button that closes the dialog.
	Keep string
	// Uploading, Lost, Unsure and Copy are the sentences the browser writes
	// itself. They come from say, so that they are written in one place.
	Uploading string
	Lost      string
	Unsure    string
	Copy      string
	// View is what the pieces of the page draw.
	View view
	// Transcript is what the transcript page draws. It is nil on the other
	// pages.
	Transcript *transcriptView
	// Transcripts is what the transcripts page draws.
	Transcripts transcripts
	// Vocabulary, Profile and Admin are what the three pages of the
	// household show. The other pages leave them empty.
	Vocabulary vocabularyView
	Profile    profileView
	Admin      adminView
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
}

// page answers one of the bar's pages with the layout. The pages carry the
// bar and the footer; what stands between them comes with the tasks that
// fill them.
func (s *Server) page(key string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		ctx := r.Context()
		person := auth.FromContext(ctx)
		// The overview shows the queue and the last transcripts; the other
		// pages show the counter and the footer only (spec §7).
		var v view
		if key == "overview" {
			v = s.viewOf(ctx, person)
		} else {
			v = s.barOf(ctx, person)
		}
		data := s.barData(key, r, person)
		// The pages that are not the overview show their own thing.
		switch key {
		case "vocabulary":
			data.Vocabulary = s.vocabularyOf(person)
		case "profile":
			data.Profile = s.profileOf(ctx, person)
		case "admin":
			data.Admin = s.adminOf(ctx)
		case "transcripts":
			data.Transcripts = s.transcriptsOf(ctx, person, data.Query)
		}
		data.View = v
		s.draw(w, data)
	}
}

// barData is what every page carries in the bar and in the footer.
//
// The person is read from the request once, and the page and the pieces of
// the event stream need the same one.
func (s *Server) barData(key string, r *http.Request, person string) pageData {
	return pageData{
		Token:       s.deps.Token,
		Page:        key,
		DisplayName: s.displayName(r.Context(), person),
		Tabs:        tabs,
		Search:      say.SearchPlaceholder,
		Keep:        say.KeepIt,
		Uploading:   uploadingPattern,
		Lost:        say.FootLost,
		Unsure:      say.Unsure,
		Copy:        say.ErrCopy,
		Query:       r.URL.Query().Get("q"),
	}
}

// displayName is the name the bar shows: the display name of the account of
// the reader, and the username when the account cannot be read.
//
// The bar shows the name of the person: the household is one view now, and
// the switch of the space is gone (spec §5).
func (s *Server) displayName(ctx context.Context, person string) string {
	if s.deps.Store == nil {
		return person
	}
	account, ok, err := s.deps.Store.Account(ctx, person)
	if err != nil {
		slog.Error("the account could not be read", "error", err)
		return person
	}
	if !ok || account.DisplayName == "" {
		return person
	}
	return account.DisplayName
}

// draw writes the page: the bar and the footer around what the page shows.
//
// The transcript page brings its own view; the other pages bring the view of
// the pieces the event stream swaps.
func (s *Server) draw(w http.ResponseWriter, data pageData) {
	s.drawTemplate(w, http.StatusOK, "layout.html", data)
}

// drawTemplate writes one template as the whole answer.
func (s *Server) drawTemplate(w http.ResponseWriter, status int, name string, data any) {
	buf := pageBuffers.Get().(*bytes.Buffer)
	buf.Reset()
	// The buffer goes back into the pool when the page is written, so that a
	// page does not allocate one every time: the overview is about 15 KB, and
	// the collector would run every few pages over them (spec §7).
	defer pageBuffers.Put(buf)
	if err := s.tpl.ExecuteTemplate(buf, name, data); err != nil {
		// The error says which template and which field: a page that
		// cannot be drawn is a bug in the binary, and the reader only
		// sees that something went wrong.
		slog.Error("the page could not be drawn", "template", name, "error", err)
		http.Error(w, say.ErrPageFailed, http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(status)
	w.Write(buf.Bytes())
}

// pageBuffers are the buffers the pages are drawn in.
var pageBuffers = sync.Pool{
	New: func() any { return new(bytes.Buffer) },
}

// refuse answers with a sentence and nothing else. The body is text, so
// that the browser can write it into the footer as it is.
func refuse(w http.ResponseWriter, code int, text string) {
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.WriteHeader(code)
	w.Write([]byte(text))
}

// answer writes a sentence as the whole answer. It is the same as a
// refusal, but with the status of a success.
func answer(w http.ResponseWriter, text string) {
	refuse(w, http.StatusOK, text)
}

// answerHTML writes a piece of a page as the whole answer.
//
// The answer of a write is a piece of the page and not a sentence: the
// browser puts it in place of the piece it replaces.
func answerHTML(w http.ResponseWriter, status int, html []byte) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(status)
	w.Write(html)
}

// uploadingPattern is the pattern of the footer while a file is on its way.
//
// The browser fills the placeholders itself, so the escaped percent of the
// Go format string is one percent here. It never changes, so it is made once.
var uploadingPattern = strings.ReplaceAll(say.FootUploading, "%%", "%")

// jobID reads a recording number: digits only, with no sign and no space,
// above 0 and within int64. It is the one reading of a number, for the
// routes and for the guard, so that "+5" is not the recording 5 and no part
// of the service finds a page at a number the router does not.
func jobID(raw string) (int64, bool) {
	if raw == "" {
		return 0, false
	}
	for _, r := range raw {
		if r < '0' || r > '9' {
			return 0, false
		}
	}
	id, err := strconv.ParseInt(raw, 10, 64)
	if err != nil || id <= 0 {
		return 0, false
	}
	return id, true
}
