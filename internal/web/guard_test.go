// SPDX-License-Identifier: AGPL-3.0-or-later

package web

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/nemesis398/sudr/internal/auth"
	"github.com/nemesis398/sudr/internal/config"
	"github.com/nemesis398/sudr/internal/say"
	"github.com/nemesis398/sudr/internal/store"
)

const (
	testHost   = "transcribe.example.com"
	testOrigin = "https://transcribe.example.com"
	testToken  = "t0k"
)

// guarded is the guard around a handler that answers 200 ok.
func guarded(token string) http.Handler {
	ok := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte("ok"))
	})
	return Guard(ok, testHost, testOrigin, token)
}

// do sends a request to h and gives the answer back.
func do(h http.Handler, method, path, host string, hdr map[string]string, cookies ...*http.Cookie) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, path, nil)
	req.Host = host
	for name, value := range hdr {
		req.Header.Set(name, value)
	}
	for _, c := range cookies {
		req.AddCookie(c)
	}
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	return rec
}

// testSessions are the sessions of the test server.
func testSessions() auth.Sessions {
	return auth.Sessions{Key: []byte("the key of the web tests, 32 bytes!"), Now: time.Now}
}

// testServer is a server with the site's configuration and a store that
// holds the account of the reader and one recording of theirs, so that the
// session is good and the page of a transcript is there.
func testServer(t *testing.T) *Server {
	t.Helper()
	st, err := store.Open(t.TempDir(), nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	if _, err := st.MakeAccount(context.Background(), store.Account{Username: "alice", DisplayName: "alice"}); err != nil {
		t.Fatal(err)
	}
	if _, err := st.CreateJob(context.Background(), store.NewJob{
		Owner:    "alice",
		Name:     "interview.wav",
		Language: "auto",
	}); err != nil {
		t.Fatal(err)
	}
	return New(testConfig(t, config.Config{
		Listen:    "192.0.2.10:8090",
		PublicURL: "https://transcribe.example.com",
		StateDir:  "/var/lib/sudr",
		Instances: []string{"http://127.0.0.1:8081"},
	}), Deps{
		Store: st,
		Queue: idleQueue(st),
		Token: testToken,
		OIDC: &auth.OIDC{
			Issuer:       "http://127.0.0.1:18400",
			ClientID:     "dev",
			ClientSecret: "dev-secret",
			Sessions:     testSessions(),
		},
	})
}

// sessionCookie signs a session for the test server, so that the pages behind
// the session answer.
func sessionCookie(t *testing.T) *http.Cookie {
	t.Helper()
	rec := httptest.NewRecorder()
	testSessions().Issue(rec, "alice", 0)
	for _, c := range rec.Result().Cookies() {
		if c.Name == "sudr" {
			return c
		}
	}
	t.Fatal("the session was not signed")
	return nil
}

// The guard lets the site's own pages through and refuses the rest.
func TestGuard(t *testing.T) {
	tok := map[string]string{"X-Sudr-Token": testToken}
	for _, tc := range []struct {
		name, method, path, host string
		hdr                      map[string]string
		want                     int
	}{
		{"a page from the site", "GET", "/", testHost, nil, 200},
		{"a page from another name", "GET", "/", "evil.example", nil, 403},
		{"the health check from the container", "GET", "/healthz", "192.0.2.10:8090", nil, 200},
		{"the health check with a HEAD from the container", "HEAD", "/healthz", "192.0.2.10:8090", nil, 200},
		{"a write without the token", "POST", "/x", testHost, nil, 403},
		{"a write with a wrong token", "POST", "/x", testHost, map[string]string{"X-Sudr-Token": "nope"}, 403},
		{"a write from another origin", "POST", "/x", testHost, map[string]string{"X-Sudr-Token": testToken, "Origin": "https://evil.example"}, 403},
		{"a write without an origin", "POST", "/x", testHost, tok, 200},
		{"a write from the site's origin", "POST", "/x", testHost, map[string]string{"X-Sudr-Token": testToken, "Origin": testOrigin}, 200},
		{"a method that is not a write", "PUT", "/x", testHost, tok, 405},
		{"a transcript read from another site", "GET", "/transcript/1/data", testHost, map[string]string{"Sec-Fetch-Site": "cross-site"}, 403},
		{"a link to the transcripts from another site", "GET", "/transcripts", testHost, map[string]string{"Sec-Fetch-Site": "cross-site", "Sec-Fetch-Mode": "navigate", "Sec-Fetch-Dest": "document"}, 200},
		{"the sign-in's redirect from another site", "GET", "/auth/callback?code=x", testHost, map[string]string{"Sec-Fetch-Site": "same-site", "Sec-Fetch-Mode": "navigate", "Sec-Fetch-Dest": "document"}, 200},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rec := do(guarded(testToken), tc.method, tc.path, tc.host, tc.hdr)
			if rec.Code != tc.want {
				t.Errorf("status %d, want %d", rec.Code, tc.want)
			}
		})
	}
}

// A page another site loads into a frame is no link followed: the site
// refuses it even though the browser marks the request as a navigation.
func TestAFramedPageFromAnotherSiteIsRefused(t *testing.T) {
	hdr := map[string]string{"Sec-Fetch-Site": "cross-site", "Sec-Fetch-Mode": "navigate", "Sec-Fetch-Dest": "iframe"}
	if rec := do(guarded(testToken), "GET", "/transcripts", testHost, hdr); rec.Code != 403 {
		t.Errorf("a framed page from another site: status %d, want 403", rec.Code)
	}
}

// ZeroIsNoPage checks that the guard and the router agree on what a
// recording number is: there is no recording 0, so another site may not
// navigate to its page either, and neither to one with a sign.
func TestZeroIsNoPage(t *testing.T) {
	nav := map[string]string{"Sec-Fetch-Site": "cross-site", "Sec-Fetch-Mode": "navigate", "Sec-Fetch-Dest": "document"}
	for path, want := range map[string]int{
		"/transcript/1":                   200,
		"/transcript/0":                   403,
		"/transcript/00":                  403,
		"/transcript/+1":                  403,
		"/transcript/-1":                  403,
		"/transcript/1/x":                 403,
		"/transcript/9223372036854775808": 403,
	} {
		if rec := do(guarded(testToken), "GET", path, testHost, nav); rec.Code != want {
			t.Errorf("a link from another site to %s: status %d, want %d", path, rec.Code, want)
		}
	}
}

// The health check answers ok to any host: it carries no data, and the
// checker sends the address of the container.
func TestGuardHealthCheckAnswersAnyHost(t *testing.T) {
	rec := do(guarded(testToken), "GET", "/healthz", "192.0.2.10:8090", nil)
	if rec.Code != 200 {
		t.Fatalf("status %d, want 200", rec.Code)
	}
	if got := rec.Body.String(); got != "ok" {
		t.Errorf("body %q, want ok", got)
	}
}

// The health check is answered with a HEAD as well, because the route is
// answered with one too and a checker may send it.
func TestGuardHealthCheckAnswersAHead(t *testing.T) {
	rec := do(guarded(testToken), "HEAD", "/healthz", "192.0.2.10:8090", nil)
	if rec.Code != 200 {
		t.Errorf("status %d, want 200", rec.Code)
	}
}

// Every answer carries the security headers, the refusals included.
func TestGuardSetsTheSecurityHeaders(t *testing.T) {
	const wantCSP = "default-src 'none'; script-src 'self'; style-src 'self'; img-src 'self'; connect-src 'self'; form-action 'self'; frame-ancestors 'none'; base-uri 'none'"
	for _, tc := range []struct {
		name, method, host string
		hdr                map[string]string
	}{
		{"a page", "GET", testHost, nil},
		{"a refusal for the host", "GET", "evil.example", nil},
		{"a refusal for the token", "POST", testHost, nil},
		{"a refusal for another site", "GET", testHost, map[string]string{"Sec-Fetch-Site": "cross-site"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rec := do(guarded(testToken), tc.method, "/x", tc.host, tc.hdr)
			for name, want := range map[string]string{
				"Content-Security-Policy": wantCSP,
				"X-Frame-Options":         "DENY",
				"X-Content-Type-Options":  "nosniff",
				"Referrer-Policy":         "same-origin",
			} {
				if got := rec.Header().Get(name); got != want {
					t.Errorf("%s %q, want %q", name, got, want)
				}
			}
		})
	}
}

// Without a token to compare with, the guard lets no write through: an empty
// header must not match an empty token.
func TestGuardWithoutATokenRefusesEveryWrite(t *testing.T) {
	h := guarded("")
	for _, hdr := range []map[string]string{nil, {"X-Sudr-Token": ""}} {
		if rec := do(h, "POST", "/x", testHost, hdr); rec.Code != 403 {
			t.Errorf("POST with %v: status %d, want 403", hdr, rec.Code)
		}
	}
	if rec := do(h, "GET", "/x", testHost, nil); rec.Code != 200 {
		t.Errorf("GET: status %d, want 200", rec.Code)
	}
}

// The token is a secret, so the comparison takes the same time whatever it
// compares. The check is in the source, so the test reads the source: the
// block that reads the token and refuses the write, not the whole file.
//
// The source says how the comparison is written, not what it does: the
// behaviour is pinned by the test below it.
func TestGuardComparesTheTokenInConstantTime(t *testing.T) {
	source, err := os.ReadFile("guard.go")
	if err != nil {
		t.Fatal(err)
	}
	text := string(source)
	start := strings.Index(text, `r.Header.Get("X-Sudr-Token")`)
	end := strings.Index(text, "forbidden: missing or wrong token")
	if start < 0 || end < start {
		t.Fatal("the guard does not read the token and refuse a wrong one")
	}
	if !strings.Contains(text[start:end], "subtle.ConstantTimeCompare") {
		t.Error("the token check does not compare with subtle.ConstantTimeCompare")
	}
}

// A write with a token of the right length but the wrong bytes is refused,
// and a write with the right token goes through.
func TestGuardRefusesAWrongTokenOfTheRightLength(t *testing.T) {
	h := guarded(testToken)
	wrong := strings.Repeat("x", len(testToken))
	rec := do(h, "POST", "/x", testHost, map[string]string{"X-Sudr-Token": wrong})
	if rec.Code != 403 {
		t.Errorf("a write with a wrong token of the right length: status %d, want 403", rec.Code)
	}
	rec = do(h, "POST", "/x", testHost, map[string]string{"X-Sudr-Token": testToken})
	if rec.Code != 200 {
		t.Errorf("a write with the right token: status %d, want 200", rec.Code)
	}
}

// The sign-in and the first-run page are written without a session, so they
// carry no token: the token reaches the browser only through the layout of a
// page that has one, and handing it out on the sign-in page would make it
// public and take away its protection of every other write (spec §3.5).
//
// Every other write still needs the token, and a write from another site is
// still refused.
func TestTheSignInNeedsNoToken(t *testing.T) {
	h := guarded(testToken)

	for _, path := range []string{"/signin", "/signin/first"} {
		rec := do(h, "POST", path, testHost, nil)
		if rec.Code != 200 {
			t.Errorf("POST %s without a token: status %d, want 200", path, rec.Code)
		}
	}

	// Every other write still needs it.
	rec := do(h, "POST", "/vocabulary", testHost, nil)
	if rec.Code != 403 {
		t.Errorf("POST /vocabulary without a token: status %d, want 403", rec.Code)
	}
	rec = do(h, "POST", "/vocabulary", testHost, map[string]string{"X-Sudr-Token": testToken})
	if rec.Code != 200 {
		t.Errorf("POST /vocabulary with the token: status %d, want 200", rec.Code)
	}
}

// The sign-in keeps the other two rules of the guard: the Host must be the
// site's own, and a write from another site is refused.
func TestTheSignInKeepsTheOtherRules(t *testing.T) {
	h := guarded(testToken)

	rec := do(h, "POST", "/signin", "elsewhere.example", nil)
	if rec.Code != 403 {
		t.Errorf("the sign-in with a wrong host: status %d, want 403", rec.Code)
	}

	rec = do(h, "POST", "/signin", testHost, map[string]string{"Origin": "https://elsewhere.example"})
	if rec.Code != 403 {
		t.Errorf("the sign-in from another site: status %d, want 403", rec.Code)
	}

	rec = do(h, "POST", "/signin", testHost, map[string]string{"Sec-Fetch-Site": "cross-site"})
	if rec.Code != 403 {
		t.Errorf("the sign-in from another site: status %d, want 403", rec.Code)
	}

	// The site's own origin goes through.
	rec = do(h, "POST", "/signin", testHost, map[string]string{"Origin": testOrigin})
	if rec.Code != 200 {
		t.Errorf("the sign-in from the site itself: status %d, want 200", rec.Code)
	}
}

// The pages are the ones the guard lets another site link to, and the ones
// the bar offers.
func TestServerServesThePages(t *testing.T) {
	h := testServer(t).Handler()
	session := sessionCookie(t)
	for _, path := range []string{"/", "/transcripts", "/transcript/1", "/vocabulary", "/profile"} {
		t.Run(path, func(t *testing.T) {
			rec := do(h, "GET", path, testHost, nil, session)
			if rec.Code != 200 {
				t.Fatalf("status %d, want 200", rec.Code)
			}
			body := rec.Body.String()
			for _, want := range []string{
				"<!doctype html>", "súðr",
				say.TabOverview, say.TabTranscripts, say.TabVocabulary,
				`name="sudr-token"`, `id="need"`, `id="clock"`, `id="foot"`,
				`action="/transcripts"`, `name="q"`, say.SearchPlaceholder,
				"/static/sudr.css", "/static/sudr.mjs",
				"alice",
			} {
				if !strings.Contains(body, want) {
					t.Errorf("the page lacks %q", want)
				}
			}
		})
	}
}

// The health check of the server answers ok.
func TestServerHealthCheck(t *testing.T) {
	rec := do(testServer(t).Handler(), "GET", "/healthz", "192.0.2.10:8090", nil)
	if rec.Code != 200 || rec.Body.String() != "ok" {
		t.Errorf("status %d, body %q", rec.Code, rec.Body.String())
	}
}
