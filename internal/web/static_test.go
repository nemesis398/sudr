// SPDX-License-Identifier: AGPL-3.0-or-later

package web

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	webassets "github.com/nemesis398/sudr/web"
)

// The static files are served as they are, with the type the browser expects,
// and nothing else of the tree is.
func TestStatic(t *testing.T) {
	h := testServer(t).Handler()
	for _, tc := range []struct {
		path, wantType string
		want           int
	}{
		{"/static/sudr.css", "text/css; charset=utf-8", 200},
		{"/static/script.mjs", "text/javascript; charset=utf-8", 200},
		{"/static/", "", 404},
		{"/static/script_test.mjs", "", 404},
		{"/static/../go.mod", "", 404},
	} {
		t.Run(tc.path, func(t *testing.T) {
			rec := do(h, "GET", tc.path, testHost, nil)
			if rec.Code != tc.want {
				t.Fatalf("status %d, want %d", rec.Code, tc.want)
			}
			if tc.wantType == "" {
				return
			}
			if got := rec.Header().Get("Content-Type"); got != tc.wantType {
				t.Errorf("Content-Type %q, want %q", got, tc.wantType)
			}
			if rec.Body.Len() == 0 {
				t.Error("the file is empty")
			}
		})
	}
}

// The static files are the ones the tree holds, and the guard covers them
// like every other answer.
func TestStaticIsGuarded(t *testing.T) {
	h := testServer(t).Handler()
	rec := do(h, "GET", "/static/sudr.css", "evil.example", nil)
	if rec.Code != 403 {
		t.Errorf("status %d, want 403", rec.Code)
	}
	if got := rec.Header().Get("X-Frame-Options"); got != "DENY" {
		t.Errorf("X-Frame-Options %q, want DENY", got)
	}
}

// The handler answers a path that names no file with a 404, and it does not
// read anything outside the tree.
func TestStaticRefusesWhatItDoesNotHave(t *testing.T) {
	files := Static()
	for _, path := range []string{"/static/", "/static/script_test.mjs", "/static/../go.mod", "/static/../../etc/passwd", "/other/sudr.css"} {
		req := httptest.NewRequest("GET", path, nil)
		rec := httptest.NewRecorder()
		files.ServeHTTP(rec, req)
		if rec.Code != http.StatusNotFound {
			t.Errorf("GET %s: status %d, want 404", path, rec.Code)
		}
	}
}

// The files that go into the binary hold no marker of a merge and no brace
// left open.
//
// A marker left in a stylesheet is not a comment: the browser reads the rest
// of the file as one rule with a broken name, throws the rule away and loses
// every rule that followed it. The sheet looked whole in the diff and was
// missing its one breakpoint in the browser.
func TestTheEmbeddedFilesAreWhole(t *testing.T) {
	for _, dir := range []string{"static", "templates"} {
		entries, err := webassets.Assets.ReadDir(dir)
		if err != nil {
			t.Fatalf("the %s: %v", dir, err)
		}
		for _, e := range entries {
			if e.IsDir() {
				continue
			}
			body, err := webassets.Assets.ReadFile(dir + "/" + e.Name())
			if err != nil {
				t.Fatalf("%s/%s: %v", dir, e.Name(), err)
			}
			text := string(body)
			if strings.Contains(text, "<<<<<<<") || strings.Contains(text, ">>>>>>>") {
				t.Errorf("%s/%s holds a marker of a merge", dir, e.Name())
			}
			if open, closed := strings.Count(text, "{"), strings.Count(text, "}"); open != closed {
				t.Errorf("%s/%s has %d braces open and %d closed", dir, e.Name(), open, closed)
			}
		}
	}
}

// The one breakpoint of the sheet is there, with its rules.
//
// The sheet is the whole interface on a phone, so a breakpoint that is lost
// takes the whole layout with it. The rules have to stand inside the
// breakpoint: a rule outside it holds on every screen.
func TestTheStylesheetKeepsItsBreakpoint(t *testing.T) {
	body, err := webassets.Assets.ReadFile("static/sudr.css")
	if err != nil {
		t.Fatalf("the stylesheet: %v", err)
	}
	small := theBlock(t, string(body), "@media (max-width: 760px)")
	for _, want := range []string{
		// the clock in the bar is gone
		".bar .clock { display:none; }",
		// the timestamp of a transcript stands above its text
		".script .line { display:block; }",
		".script .time { display:block; width:auto; }",
		// the queue is one column
		"table.q thead { display:none; }",
		"table.q td.jn { flex:1 1 100%;",
		"table.q td.ja { flex-basis:100%; }",
	} {
		if !strings.Contains(small, want) {
			t.Errorf("the breakpoint has no %q", want)
		}
	}
}

// The factor of the realtime gets a fixed width: the value changes with every
// recording, and the word behind it must not move (spec §4.3).
func TestTheRealtimeFactorHasAFixedWidth(t *testing.T) {
	body, err := webassets.Assets.ReadFile("static/sudr.css")
	if err != nil {
		t.Fatalf("the stylesheet: %v", err)
	}
	rule := theBlock(t, string(body), ".tr-rt .n")
	if !strings.Contains(rule, "width:7ch") {
		t.Errorf("the factor of the realtime has no fixed width: %s", rule)
	}

	// The factor is in a box of its own, and the word follows it.
	tpl, err := webassets.Assets.ReadFile("templates/transcript.html")
	if err != nil {
		t.Fatalf("the template: %v", err)
	}
	if !strings.Contains(string(tpl), `<span class="n">{{.Realtime}}</span> {{.RealtimeWord}}`) {
		t.Error("the factor of the realtime does not stand in a box of its own")
	}
}

// theBlock is the text of a rule of the sheet, from its head to the brace
// that closes it.
func theBlock(t *testing.T, css, head string) string {
	t.Helper()
	i := strings.Index(css, head)
	if i < 0 {
		t.Fatalf("the stylesheet has no %q", head)
	}
	depth := 0
	for j := i + len(head) - 1; j < len(css); j++ {
		switch css[j] {
		case '{':
			depth++
		case '}':
			depth--
			if depth == 0 {
				return css[i : j+1]
			}
		}
	}
	t.Fatalf("the rule %q is never closed", head)
	return ""
}
