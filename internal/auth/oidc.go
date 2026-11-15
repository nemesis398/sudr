// SPDX-License-Identifier: AGPL-3.0-or-later

package auth

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"

	"golang.org/x/oauth2"

	"github.com/nemesis398/sudr/internal/say"
)

// loginCookieAge is how long the cookie of a sign-in lives. Ten minutes are
// enough to sign in and are short enough that a sign-in that was left open
// does not sit in the browser.
const loginCookieAge = 600

// OIDC is the sign-in through the identity provider.
//
// The dance is the one of OpenID Connect: the browser goes to the provider,
// the provider sends it back with a code, the code is exchanged for a token,
// and the token asks the provider who the person is. The token comes over
// TLS, which OpenID Connect allows in place of checking the signature of an
// ID token, so no JWT library is needed.
type OIDC struct {
	// Issuer is the provider's address. Its discovery document is fetched
	// from there.
	Issuer string
	// ClientID and ClientSecret are the client's name at the provider.
	ClientID     string
	ClientSecret string
	// RedirectURL is where the provider sends the browser back.
	RedirectURL string
	// HTTP is the client for the provider's answers. Without one the
	// default client is used.
	HTTP *http.Client
	// Sessions sign the session cookie and check it.
	Sessions Sessions
}

// Login sends the browser to the provider.
//
// The state of the sign-in, the PKCE verifier and the path to come back to
// go into a cookie, because the browser comes back with only the state and
// the code, and the verifier has to survive the round trip.
func (o *OIDC) Login(w http.ResponseWriter, r *http.Request) {
	ep, err := o.discover(r.Context())
	if err != nil {
		signInFailed(w)
		return
	}
	state, err := randomString()
	if err != nil {
		signInFailed(w)
		return
	}
	verifier := oauth2.GenerateVerifier()
	payload, err := json.Marshal(login{
		State:    state,
		Verifier: verifier,
		Next:     returnPath(r.URL.Query().Get("next")),
	})
	if err != nil {
		signInFailed(w)
		return
	}
	http.SetCookie(w, &http.Cookie{
		Name:     o.loginCookieName(),
		Value:    sign(o.Sessions.Key, payload),
		Path:     "/",
		HttpOnly: true,
		Secure:   o.Sessions.Secure,
		SameSite: http.SameSiteLaxMode,
		MaxAge:   loginCookieAge,
	})
	cfg := o.config(ep)
	http.Redirect(w, r, cfg.AuthCodeURL(state, oauth2.S256ChallengeOption(verifier)), http.StatusFound)
}

// Callback takes the code of the provider and gives the person a session.
//
// Every way the sign-in can go wrong answers the same sentence and a link to
// the sign-in: the reader learns that the sign-in did not work and not how
// it was broken.
func (o *OIDC) Callback(w http.ResponseWriter, r *http.Request) {
	c, err := r.Cookie(o.loginCookieName())
	if err != nil {
		signInFailed(w)
		return
	}
	payload, ok := unsign(o.Sessions.Key, c.Value)
	if !ok {
		signInFailed(w)
		return
	}
	var l login
	if err := json.Unmarshal(payload, &l); err != nil {
		signInFailed(w)
		return
	}
	query := r.URL.Query()
	if subtle.ConstantTimeCompare([]byte(query.Get("state")), []byte(l.State)) != 1 {
		signInFailed(w)
		return
	}
	code := query.Get("code")
	if code == "" {
		signInFailed(w)
		return
	}
	ep, err := o.discover(r.Context())
	if err != nil {
		signInFailed(w)
		return
	}
	ctx := o.context(r.Context())
	cfg := o.config(ep)
	token, err := cfg.Exchange(ctx, code, oauth2.VerifierOption(l.Verifier))
	if err != nil {
		signInFailed(w)
		return
	}
	username, err := o.userinfo(ctx, cfg, token, ep.userinfoURL)
	if err != nil {
		signInFailed(w)
		return
	}
	person, err := Person(username)
	if err != nil {
		signInFailed(w)
		return
	}
	o.Sessions.Issue(w, person)
	o.clearLoginCookie(w)
	http.Redirect(w, r, returnPath(l.Next), http.StatusSeeOther)
}

// Logout clears the session and tells the reader to sign in again.
func (o *OIDC) Logout(w http.ResponseWriter, r *http.Request) {
	o.Sessions.Clear(w)
	answerWith(w, http.StatusOK, say.SignedOut)
}

// signInFailed tells the reader that the sign-in could not be finished.
func signInFailed(w http.ResponseWriter) {
	answerWith(w, http.StatusBadRequest, say.ErrSignIn)
}

// answerWith answers with a sentence and a link to the sign-in.
func answerWith(w http.ResponseWriter, status int, sentence string) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(status)
	fmt.Fprintf(w, "<!doctype html>\n<p>%s</p>\n<p><a href=\"/login\">%s</a></p>\n", sentence, say.SignInAgain)
}

// clearLoginCookie ends the cookie of the sign-in. It is used once.
func (o *OIDC) clearLoginCookie(w http.ResponseWriter) {
	http.SetCookie(w, &http.Cookie{
		Name:     o.loginCookieName(),
		Value:    "",
		Path:     "/",
		HttpOnly: true,
		Secure:   o.Sessions.Secure,
		SameSite: http.SameSiteLaxMode,
		MaxAge:   -1,
	})
}

// loginCookieName is the name of the cookie that holds the state of a sign-in.
// It follows the name of the session cookie, so that the rule for a cookie
// of a secure site is written in one place.
func (o *OIDC) loginCookieName() string {
	return o.Sessions.CookieName() + "-login"
}

// config is the oauth2 configuration of the sign-in. The client authenticates
// with a header, and the scopes are the ones the person and their name are
// read from.
func (o *OIDC) config(ep endpoints) *oauth2.Config {
	return &oauth2.Config{
		ClientID:     o.ClientID,
		ClientSecret: o.ClientSecret,
		RedirectURL:  o.RedirectURL,
		Scopes:       []string{"openid", "profile"},
		Endpoint: oauth2.Endpoint{
			AuthURL:   ep.authURL,
			TokenURL:  ep.tokenURL,
			AuthStyle: oauth2.AuthStyleInHeader,
		},
	}
}

// userinfo asks the provider who the token belongs to and gives the name.
func (o *OIDC) userinfo(ctx context.Context, cfg *oauth2.Config, token *oauth2.Token, endpoint string) (string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return "", err
	}
	resp, err := cfg.Client(ctx, token).Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("the userinfo answered %d", resp.StatusCode)
	}
	var claims struct {
		PreferredUsername string `json:"preferred_username"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&claims); err != nil {
		return "", err
	}
	if claims.PreferredUsername == "" {
		return "", errors.New("the userinfo names no user")
	}
	return claims.PreferredUsername, nil
}

// context gives the request the client of the provider, so that the exchange
// and the userinfo go out with it.
func (o *OIDC) context(ctx context.Context) context.Context {
	return context.WithValue(ctx, oauth2.HTTPClient, o.httpClient())
}

// httpClient is the client for the provider's answers.
func (o *OIDC) httpClient() *http.Client {
	if o.HTTP != nil {
		return o.HTTP
	}
	return http.DefaultClient
}

// discover asks the provider where its endpoints are.
//
// The answer is kept for the life of the process, so that the provider is
// asked once. A discovery that failed is not kept, so that a provider that
// was down comes back.
func (o *OIDC) discover(ctx context.Context) (endpoints, error) {
	value, _ := providers.LoadOrStore(o.Issuer, &discovery{})
	p := value.(*discovery)
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.endpoints.authURL != "" {
		return p.endpoints, nil
	}
	ep, err := o.fetch(ctx)
	if err != nil {
		return endpoints{}, err
	}
	p.endpoints = ep
	return ep, nil
}

// fetch reads the discovery document of the provider.
func (o *OIDC) fetch(ctx context.Context) (endpoints, error) {
	address := strings.TrimSuffix(o.Issuer, "/") + "/.well-known/openid-configuration"
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, address, nil)
	if err != nil {
		return endpoints{}, err
	}
	resp, err := o.httpClient().Do(req)
	if err != nil {
		return endpoints{}, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return endpoints{}, fmt.Errorf("the provider answered %d for its discovery", resp.StatusCode)
	}
	var document struct {
		AuthorizationEndpoint string `json:"authorization_endpoint"`
		TokenEndpoint         string `json:"token_endpoint"`
		UserInfoEndpoint      string `json:"userinfo_endpoint"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&document); err != nil {
		return endpoints{}, err
	}
	if document.AuthorizationEndpoint == "" || document.TokenEndpoint == "" || document.UserInfoEndpoint == "" {
		return endpoints{}, errors.New("the discovery of the provider names no endpoints")
	}
	return endpoints{
		authURL:     document.AuthorizationEndpoint,
		tokenURL:    document.TokenEndpoint,
		userinfoURL: document.UserInfoEndpoint,
	}, nil
}

// endpoints are the addresses of the provider that the sign-in uses.
type endpoints struct {
	authURL     string
	tokenURL    string
	userinfoURL string
}

// providers holds what every issuer answered, so that the discovery is asked
// once for the life of the process.
var providers sync.Map

// discovery is the discovery of one issuer.
type discovery struct {
	mu        sync.Mutex
	endpoints endpoints
}

// login is what the cookie of a sign-in holds: the state of the sign-in, the
// PKCE verifier and the path to come back to.
type login struct {
	State    string `json:"state"`
	Verifier string `json:"verifier"`
	Next     string `json:"next"`
}

// returnPath is the path to come back to after the sign-in. Only a path of
// the site is kept: a path that starts with // would send the browser to
// another site, and a backslash is a slash in a browser, so it would too.
func returnPath(next string) string {
	if next == "" || !strings.HasPrefix(next, "/") || strings.HasPrefix(next, "//") {
		return "/"
	}
	for _, c := range next {
		if c == '\\' || c < 0x20 || c == 0x7f {
			return "/"
		}
	}
	return next
}

// randomString is a string of random bytes, for the state of a sign-in.
func randomString() (string, error) {
	data := make([]byte, 32)
	if _, err := rand.Read(data); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(data), nil
}
