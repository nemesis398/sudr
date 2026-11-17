// SPDX-License-Identifier: AGPL-3.0-or-later

package web

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/nemesis398/sudr/internal/auth"
	"github.com/nemesis398/sudr/internal/auth/fakeidp"
	"github.com/nemesis398/sudr/internal/config"
	"github.com/nemesis398/sudr/internal/queue"
	"github.com/nemesis398/sudr/internal/store"
)

// testConfig is c as Load gives it back: Load parses the public URL, and
// the guard needs the host and the origin of it.
func testConfig(t *testing.T, c config.Config) config.Config {
	t.Helper()
	body, err := json.Marshal(c)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "sudr.json")
	if err := os.WriteFile(path, body, 0o600); err != nil {
		t.Fatal(err)
	}
	loaded, err := config.Load(path)
	if err != nil {
		t.Fatal(err)
	}
	return loaded
}

// idleQueue is a queue that never runs: a server draws the footer from its
// queue, and these tests send no recording to an engine.
func idleQueue(st *store.Store) *queue.Queue {
	return queue.New(queue.Options{Store: st, Instances: []string{"http://127.0.0.1:8081"}})
}

// serverWithProvider is a server whose sign-in a provider answers, with the
// account of the reader in its store.
func serverWithProvider(t *testing.T) *Server {
	t.Helper()
	var handler atomic.Value
	fake := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		handler.Load().(http.Handler).ServeHTTP(w, r)
	}))
	issuer := "http://" + fake.Listener.Addr().String()
	handler.Store(fakeidp.New(issuer, "dev", "dev-secret", "alice", "Alice Example"))
	fake.Start()
	t.Cleanup(fake.Close)

	st, err := store.Open(t.TempDir(), nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	if _, err := st.MakeAccount(context.Background(), store.Account{Username: "alice", DisplayName: "Alice Example"}); err != nil {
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
			Issuer:       issuer,
			ClientID:     "dev",
			ClientSecret: "dev-secret",
			HTTP:         fake.Client(),
			Sessions:     testSessions(),
		},
	})
}

// A server without a session key has no pages: the health check answers, the
// rest is not there.
func TestServerWithoutASession(t *testing.T) {
	h := New(testConfig(t, config.Config{
		Listen:    "192.0.2.10:8090",
		PublicURL: "https://transcribe.example.com",
		StateDir:  "/var/lib/sudr",
		Instances: []string{"http://127.0.0.1:8081"},
	}), Deps{Token: testToken}).Handler()

	if rec := do(h, "GET", "/healthz", "192.0.2.10:8090", nil); rec.Code != http.StatusOK {
		t.Errorf("the health check answered %d, want 200", rec.Code)
	}
	for _, path := range []string{"/", "/transcripts", "/login"} {
		if rec := do(h, "GET", path, testHost, map[string]string{"Accept": "text/html"}); rec.Code != http.StatusNotFound {
			t.Errorf("%s answered %d, want 404", path, rec.Code)
		}
	}
}

// The pages ask for a session. The health check, the static files and the
// sign-in do not.
func TestServerRoutes(t *testing.T) {
	h := serverWithProvider(t).Handler()
	session := sessionCookie(t)

	t.Run("a page without a session", func(t *testing.T) {
		rec := do(h, "GET", "/", testHost, map[string]string{"Accept": "text/html"})
		if rec.Code != http.StatusSeeOther {
			t.Errorf("status %d, want 303", rec.Code)
		}
		if got := rec.Header().Get("Location"); got != "/login?next=%2F" {
			t.Errorf("Location %q, want the login page with the path to come back to", got)
		}
	})

	t.Run("a page with a session", func(t *testing.T) {
		rec := do(h, "GET", "/", testHost, nil, session)
		if rec.Code != http.StatusOK {
			t.Errorf("status %d, want 200", rec.Code)
		}
	})

	t.Run("the sign-in without a session", func(t *testing.T) {
		rec := do(h, "GET", "/login", testHost, nil)
		if rec.Code != http.StatusOK {
			t.Errorf("status %d, want 200", rec.Code)
		}
		if !strings.Contains(rec.Body.String(), "/login/provider") {
			t.Errorf("the page lacks the door of the provider: %s", rec.Body.String())
		}
	})

	t.Run("the provider's dance", func(t *testing.T) {
		rec := do(h, "GET", "/login/provider", testHost, nil)
		if rec.Code != http.StatusFound {
			t.Errorf("status %d, want 302", rec.Code)
		}
		if got := rec.Header().Get("Location"); !strings.Contains(got, "/authorize") {
			t.Errorf("Location %q, want the provider", got)
		}
	})

	t.Run("the callback without a session", func(t *testing.T) {
		rec := do(h, "GET", "/auth/callback?code=x&state=y", testHost, nil)
		if rec.Code != http.StatusBadRequest {
			t.Errorf("status %d, want 400", rec.Code)
		}
	})

	t.Run("the health check without a session", func(t *testing.T) {
		rec := do(h, "GET", "/healthz", "192.0.2.10:8090", nil)
		if rec.Code != http.StatusOK {
			t.Errorf("status %d, want 200", rec.Code)
		}
	})

	t.Run("a write without a session", func(t *testing.T) {
		rec := do(h, "POST", "/logout", testHost, map[string]string{"X-Sudr-Token": testToken})
		if rec.Code != http.StatusUnauthorized {
			t.Errorf("status %d, want 401", rec.Code)
		}
	})
}
