// SPDX-License-Identifier: AGPL-3.0-or-later

// Package fakeidp is an identity provider for the tests.
//
// It knows one client, one secret and one person, and it speaks the part of
// the OpenID Connect dance that súðr's sign-in uses: the discovery document,
// the authorization, the token and the userinfo.
package fakeidp

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/url"
	"strings"
	"sync"
)

// New gives the provider for the issuer, with the client it knows and the
// person who signs in.
//
// The person has a username, which is the identity, and a name, which is the
// display name. A name that is empty is not sent, so that the provider of a
// test can be one that sends no name claim.
//
// The provider answers the discovery document at
// <issuer>/.well-known/openid-configuration, sends the browser from
// <issuer>/authorize to the redirect it was given, exchanges a code at
// <issuer>/token and names the person at <issuer>/userinfo.
func New(issuer, clientID, clientSecret, username, name string) http.Handler {
	f := &fake{
		issuer:       strings.TrimSuffix(issuer, "/"),
		clientID:     clientID,
		clientSecret: clientSecret,
		username:     username,
		name:         name,
		codes:        map[string]code{},
		tokens:       map[string]bool{},
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /.well-known/openid-configuration", f.discovery)
	mux.HandleFunc("GET /authorize", f.authorize)
	mux.HandleFunc("POST /token", f.token)
	mux.HandleFunc("GET /userinfo", f.userinfo)
	return mux
}

// fake is the provider.
type fake struct {
	issuer       string
	clientID     string
	clientSecret string
	username     string
	name         string

	mu     sync.Mutex
	codes  map[string]code
	tokens map[string]bool
}

// code is one authorization that waits for its exchange.
type code struct {
	challenge   string
	redirectURI string
}

// discovery tells where the endpoints of the provider are.
func (f *fake) discovery(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, map[string]any{
		"issuer":                                f.issuer,
		"authorization_endpoint":                f.issuer + "/authorize",
		"token_endpoint":                        f.issuer + "/token",
		"userinfo_endpoint":                     f.issuer + "/userinfo",
		"response_types_supported":              []string{"code"},
		"subject_types_supported":               []string{"public"},
		"id_token_signing_alg_values_supported": []string{"RS256"},
		"code_challenge_methods_supported":      []string{"S256"},
	})
}

// authorize sends the browser back to where it came from, with a code.
func (f *fake) authorize(w http.ResponseWriter, r *http.Request) {
	query := r.URL.Query()
	if query.Get("client_id") != f.clientID {
		http.Error(w, "unknown client", http.StatusBadRequest)
		return
	}
	if query.Get("response_type") != "code" {
		http.Error(w, "only the code flow", http.StatusBadRequest)
		return
	}
	if query.Get("code_challenge_method") != "S256" {
		http.Error(w, "only S256", http.StatusBadRequest)
		return
	}
	redirect := query.Get("redirect_uri")
	if redirect == "" {
		http.Error(w, "no redirect_uri", http.StatusBadRequest)
		return
	}
	c, err := randomString()
	if err != nil {
		http.Error(w, "no randomness", http.StatusInternalServerError)
		return
	}
	f.mu.Lock()
	f.codes[c] = code{challenge: query.Get("code_challenge"), redirectURI: redirect}
	f.mu.Unlock()

	address, err := url.Parse(redirect)
	if err != nil {
		http.Error(w, "no redirect_uri", http.StatusBadRequest)
		return
	}
	values := address.Query()
	values.Set("code", c)
	if state := query.Get("state"); state != "" {
		values.Set("state", state)
	}
	address.RawQuery = values.Encode()
	http.Redirect(w, r, address.String(), http.StatusFound)
}

// token exchanges a code for a token. The client proves itself with a header
// and the verifier with its hash.
func (f *fake) token(w http.ResponseWriter, r *http.Request) {
	id, secret, ok := r.BasicAuth()
	if !ok || id != f.clientID || secret != f.clientSecret {
		w.Header().Set("WWW-Authenticate", `Basic realm="fake"`)
		http.Error(w, "unknown client", http.StatusUnauthorized)
		return
	}
	if err := r.ParseForm(); err != nil {
		http.Error(w, "no form", http.StatusBadRequest)
		return
	}
	c := r.PostFormValue("code")
	f.mu.Lock()
	entry, known := f.codes[c]
	f.mu.Unlock()
	if !known {
		http.Error(w, "unknown code", http.StatusBadRequest)
		return
	}
	if entry.redirectURI != r.PostFormValue("redirect_uri") {
		http.Error(w, "another redirect_uri", http.StatusBadRequest)
		return
	}
	if challenge(r.PostFormValue("code_verifier")) != entry.challenge {
		http.Error(w, "another verifier", http.StatusBadRequest)
		return
	}
	token, err := randomString()
	if err != nil {
		http.Error(w, "no randomness", http.StatusInternalServerError)
		return
	}
	f.mu.Lock()
	f.tokens[token] = true
	f.mu.Unlock()
	writeJSON(w, map[string]any{
		"access_token": token,
		"token_type":   "Bearer",
		"expires_in":   3600,
	})
}

// userinfo names the person the token belongs to.
func (f *fake) userinfo(w http.ResponseWriter, r *http.Request) {
	token := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
	f.mu.Lock()
	known := f.tokens[token]
	f.mu.Unlock()
	if !known {
		http.Error(w, "unknown token", http.StatusUnauthorized)
		return
	}
	claims := map[string]any{
		"sub":                f.username,
		"preferred_username": f.username,
	}
	if f.name != "" {
		claims["name"] = f.name
	}
	writeJSON(w, claims)
}

// writeJSON answers with a JSON document.
func writeJSON(w http.ResponseWriter, document map[string]any) {
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(document)
}

// challenge is the PKCE challenge of a verifier.
func challenge(verifier string) string {
	sum := sha256.Sum256([]byte(verifier))
	return base64.RawURLEncoding.EncodeToString(sum[:])
}

// randomString is a string of random bytes.
func randomString() (string, error) {
	data := make([]byte, 32)
	if _, err := rand.Read(data); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(data), nil
}
