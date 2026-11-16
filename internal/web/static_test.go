// SPDX-License-Identifier: AGPL-3.0-or-later

package web

import (
	"net/http"
	"net/http/httptest"
	"testing"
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
