// SPDX-License-Identifier: AGPL-3.0-or-later

package web

import (
	"context"
	"strings"
	"testing"

	"github.com/nemesis398/sudr/internal/store"
	webassets "github.com/nemesis398/sudr/web"
)

// adminTab is the tab the bar shows an admin, without its class.
const adminTab = `href="/admin">Admin</a>`

// An admin sees the admin tab on every page, and it is on at the panel.
func TestAnAdminSeesTheAdminTab(t *testing.T) {
	w := adminWorld(t)

	body := w.get(t, "/").Body.String()
	if !strings.Contains(body, `<a class="tab" `+adminTab) {
		t.Errorf("the overview lacks the admin tab: %s", body)
	}

	body = w.get(t, "/admin").Body.String()
	if !strings.Contains(body, `<a class="tab on" `+adminTab) {
		t.Errorf("the panel does not mark the admin tab: %s", body)
	}
}

// A person who is not an admin gets no tab for a page that refuses them, and
// a switched-off flag does not bring it back.
func TestOthersDoNot(t *testing.T) {
	w := newWorld(t, "alice")
	if _, err := w.store.MakeAccount(context.Background(), store.Account{
		Username: "alice", DisplayName: "Alice Example",
	}); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{"/", "/transcripts", "/vocabulary", "/profile"} {
		if body := w.get(t, path).Body.String(); strings.Contains(body, adminTab) {
			t.Errorf("%s shows the admin tab to a person who is not an admin", path)
		}
	}
}

// The name in the bar is the tab of the profile: it is on at the profile and
// at no other page.
func TestTheProfileTabIsOn(t *testing.T) {
	w := adminWorld(t)

	if body := w.get(t, "/profile").Body.String(); !strings.Contains(body, `<a class="space on" href="/profile">Alice Example</a>`) {
		t.Errorf("the profile does not mark the name in the bar: %s", body)
	}
	if body := w.get(t, "/").Body.String(); !strings.Contains(body, `<a class="space" href="/profile">Alice Example</a>`) {
		t.Errorf("the overview marks the name in the bar: %s", body)
	}
}

// Every button that opens the dialog says what it confirms, so that the
// confirming button of the dialog names the act and does not repeat the
// small word of the row.
func TestEveryConfirmationNamesItsButton(t *testing.T) {
	files, err := webassets.Assets.ReadDir("templates")
	if err != nil {
		t.Fatal(err)
	}
	seen := 0
	for _, f := range files {
		data, err := webassets.Assets.ReadFile("templates/" + f.Name())
		if err != nil {
			t.Fatal(err)
		}
		for _, button := range strings.Split(string(data), "<button")[1:] {
			button = button[:strings.Index(button, ">")]
			if !strings.Contains(button, "data-confirm=") {
				continue
			}
			seen++
			if !strings.Contains(button, "data-confirm-label=") {
				t.Errorf("%s: a button that confirms has no label: <button%s>", f.Name(), button)
			}
		}
	}
	if seen == 0 {
		t.Error("no button that confirms was found, so the test checks nothing")
	}
}
