// SPDX-License-Identifier: AGPL-3.0-or-later

package auth

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// SessionAge is how long a session lasts. After that the person signs in
// again.
const SessionAge = 14 * 24 * time.Hour

// Sessions sign the session cookie and check it.
//
// The cookie holds the person, the epoch of the person's sessions and the
// time the session runs out, behind an HMAC over the three with the key in
// <state>/session-key. The signature is
// compared in constant time, and the key is written nowhere but the state
// directory.
type Sessions struct {
	// Key signs the cookie. A session signed with another key is refused.
	Key []byte
	// Secure tells whether the site speaks TLS. The cookie then carries the
	// Secure flag and the name the browser wants for a secure cookie.
	Secure bool
	// Now is the clock. Without one the wall clock is used.
	Now func() time.Time
}

// CookieName is the name of the session cookie.
func (s Sessions) CookieName() string {
	if s.Secure {
		return "__Host-sudr"
	}
	return "sudr"
}

// Issue writes the session cookie of a person. The person is one that Person
// made, so that it holds no separator, and the epoch is the one of the
// person's account.
func (s Sessions) Issue(w http.ResponseWriter, person string, epoch int64) {
	http.SetCookie(w, cookie(s.CookieName(), s.value(person, epoch), s.Secure, int(SessionAge.Seconds())))
}

// Read gives the person of the session the request carries and the epoch the
// session was signed with, when there is one that is signed with the right
// key and has not run out.
//
// Whether the epoch is still the account's is for the caller to ask: the
// accounts live in the store, and the cookie only says what it was given.
// A cookie of the format before the epoch has two fields and is refused.
func (s Sessions) Read(r *http.Request) (string, int64, bool) {
	c, err := r.Cookie(s.CookieName())
	if err != nil {
		return "", 0, false
	}
	payload, ok := unsign(s.Key, c.Value)
	if !ok {
		return "", 0, false
	}
	fields := strings.Split(string(payload), "|")
	if len(fields) != 3 {
		return "", 0, false
	}
	epoch, err := strconv.ParseInt(fields[1], 10, 64)
	if err != nil {
		return "", 0, false
	}
	end, err := strconv.ParseInt(fields[2], 10, 64)
	if err != nil {
		return "", 0, false
	}
	if s.now().Unix() >= end {
		return "", 0, false
	}
	return fields[0], epoch, true
}

// Clear writes the cookie that ends the session.
func (s Sessions) Clear(w http.ResponseWriter) {
	http.SetCookie(w, cookie(s.CookieName(), "", s.Secure, -1))
}

// cookie is a cookie of this site.
//
// It goes to the root of the site, no script of a page may read it, and it
// goes with another site only on a link. The rule for a cookie of a secure
// site is written in one place, so that every cookie of the site carries the
// same flags.
func cookie(name, value string, secure bool, maxAge int) *http.Cookie {
	return &http.Cookie{
		Name:     name,
		Value:    value,
		Path:     "/",
		HttpOnly: true,
		Secure:   secure,
		SameSite: http.SameSiteLaxMode,
		MaxAge:   maxAge,
	}
}

// Require puts the session in front of the pages.
//
// current tells whether a signed session is still good: whether its account
// is there, is not switched off and still has the epoch the cookie carries.
// It is asked on every request, so that a switched-off account or a sign-out
// on another device ends the session at once and not when the cookie runs
// out.
//
// A request without a good session is sent to the sign-in when it asks for
// a document, and told that the session ended when it asks for data: a fetch
// cannot follow a redirect to a sign-in. The sign-in carries the path the
// reader wanted, so that they land on the page they asked for. ended is the
// sentence a request for data gets; the caller words it.
func (s Sessions) Require(next http.Handler, current func(ctx context.Context, person string, epoch int64) bool, ended string) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		person, epoch, ok := s.Read(r)
		if ok {
			ok = current(r.Context(), person, epoch)
		}
		if !ok {
			if wantsPage(r) {
				http.Redirect(w, r, loginPath(r), http.StatusSeeOther)
				return
			}
			http.Error(w, ended, http.StatusUnauthorized)
			return
		}
		next.ServeHTTP(w, r.WithContext(WithPerson(r.Context(), person)))
	})
}

// loginPath is where the sign-in is: the login page with the path to come
// back to.
func loginPath(r *http.Request) string {
	return "/login?next=" + url.QueryEscape(r.URL.RequestURI())
}

// now is the clock of the sessions.
func (s Sessions) now() time.Time {
	if s.Now == nil {
		return time.Now()
	}
	return s.Now()
}

// value is the signed session of a person: the person, the epoch of the
// person's sessions and the time the session runs out.
func (s Sessions) value(person string, epoch int64) string {
	end := s.now().Add(SessionAge).Unix()
	return sign(s.Key, []byte(person+"|"+strconv.FormatInt(epoch, 10)+"|"+strconv.FormatInt(end, 10)))
}

// sign puts a payload behind an HMAC, in the form base64url(payload) followed
// by a dot and base64url(signature). The signature is over the first part, so
// that the two halves can be taken apart again and the value says what it is.
func sign(key, payload []byte) string {
	first := base64.RawURLEncoding.EncodeToString(payload)
	mac := hmac.New(sha256.New, key)
	mac.Write([]byte(first))
	return first + "." + base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
}

// unsign takes a payload back, when the signature is the one the key makes.
func unsign(key []byte, value string) ([]byte, bool) {
	first, second, ok := strings.Cut(value, ".")
	if !ok {
		return nil, false
	}
	signature, err := base64.RawURLEncoding.DecodeString(second)
	if err != nil {
		return nil, false
	}
	mac := hmac.New(sha256.New, key)
	mac.Write([]byte(first))
	if !hmac.Equal(signature, mac.Sum(nil)) {
		return nil, false
	}
	payload, err := base64.RawURLEncoding.DecodeString(first)
	if err != nil {
		return nil, false
	}
	return payload, true
}

// wantsPage tells whether the request is a browser asking for a document. The
// Accept header says so, and a request for data does not carry it.
func wantsPage(r *http.Request) bool {
	return r.Method == http.MethodGet && strings.Contains(r.Header.Get("Accept"), "text/html")
}

// personKey is the key the person sits under in the context.
type personKey struct{}

// WithPerson puts a person in the context. The handlers of the pages read it
// with FromContext.
func WithPerson(ctx context.Context, person string) context.Context {
	return context.WithValue(ctx, personKey{}, person)
}

// FromContext gives the person of the context, or the empty string when the
// context holds none.
func FromContext(ctx context.Context) string {
	person, _ := ctx.Value(personKey{}).(string)
	return person
}
