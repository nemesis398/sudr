// SPDX-License-Identifier: AGPL-3.0-or-later

package web

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/nemesis398/sudr/internal/vocab"
)

// theFile is a vocabulary file: a word per line, then the fields after
// " | ".
const theFile = `# comment
   # an indented comment
Huginn | lang=de,en | heard=Hugin;who gin
Open WebUI
Mittelwert | lang=de
Average | lang=en | foo=bar
  | lang=de
CLAUDE.md
`

// saveVocabulary writes the file of a person.
func saveVocabulary(t *testing.T, w *world, person, text string) {
	t.Helper()
	if err := vocab.Save(vocab.Path(w.state, person), text); err != nil {
		t.Fatal(err)
	}
}

// The page shows the file of the reader in a textarea and heads with the
// number of its words.
func TestVocabularyPage(t *testing.T) {
	w := newWorld(t, "alice")
	saveVocabulary(t, w, "alice", theFile)

	rec := w.get(t, "/vocabulary")
	if rec.Code != http.StatusOK {
		t.Fatalf("the page answered %d, want 200", rec.Code)
	}
	body := rec.Body.String()
	// The heading is the name in bold and the count after it.
	if want := `<b>vocabulary</b><span>· 5 words</span>`; !strings.Contains(body, want) {
		t.Errorf("the page does not head with %q", want)
	}
	// The file is in a textarea and not somewhere else.
	textarea := regexp.MustCompile(`(?s)<textarea[^>]*>(.*?)</textarea>`).FindStringSubmatch(body)
	if textarea == nil {
		t.Fatalf("the page has no textarea: %s", body)
	}
	if !strings.Contains(textarea[1], "Huginn") || !strings.Contains(textarea[1], "CLAUDE.md") {
		t.Errorf("the textarea does not hold the file: %q", textarea[1])
	}
}

// A saved vocabulary is written with the mode of the state directory, and
// the answer says how many words it holds.
func TestVocabularySave(t *testing.T) {
	w := newWorld(t, "alice")

	rec := w.post(t, "/vocabulary", url.Values{"text": {theFile}}.Encode())
	if rec.Code != http.StatusOK {
		t.Fatalf("the save answered %d, want 200: %s", rec.Code, rec.Body.String())
	}
	if want := fmt.Sprintf(vocabSavedText, 5); !strings.Contains(rec.Body.String(), want) {
		t.Errorf("the answer is %q, want it to hold %q", rec.Body.String(), want)
	}

	path := vocab.Path(w.state, "alice")
	info, err := os.Stat(path)
	if err != nil {
		t.Fatalf("stat %s: %v", path, err)
	}
	if mode := info.Mode().Perm(); mode != 0o600 {
		t.Errorf("the vocabulary file has mode %04o, want 0600", mode)
	}
	got, err := vocab.Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if got != theFile {
		t.Errorf("the vocabulary came back as %q, want the file that was saved", got)
	}

	// A file that is too big is refused, and the file that is there stays.
	rec = w.post(t, "/vocabulary", url.Values{"text": {strings.Repeat("a", vocab.MaxBytes+1)}}.Encode())
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("a vocabulary of %d bytes answered %d, want 400", vocab.MaxBytes+1, rec.Code)
	}
	if want := fmt.Sprintf(vocabTooLargeText, vocab.MaxBytes+1, vocab.MaxBytes); rec.Body.String() != want {
		t.Errorf("the answer is %q, want %q", rec.Body.String(), want)
	}
	got, err = vocab.Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if got != theFile {
		t.Errorf("the refused save changed the file: %q", got)
	}
}

// The answer says how many words the budget left out of the prompt. The
// count is the one of the language that is not known yet, so every word
// counts.
func TestVocabularyLeftOut(t *testing.T) {
	w := newWorld(t, "alice")

	var text strings.Builder
	for i := 1; i <= 11; i++ {
		fmt.Fprintf(&text, "Begriff%02d\n", i)
	}
	rec := w.post(t, "/vocabulary", url.Values{"text": {text.String()}}.Encode())
	if rec.Code != http.StatusOK {
		t.Fatalf("the save answered %d, want 200: %s", rec.Code, rec.Body.String())
	}
	body := rec.Body.String()
	if want := fmt.Sprintf(vocabSavedText, 11); !strings.Contains(body, want) {
		t.Errorf("the answer is %q, want it to hold %q", body, want)
	}
	if want := fmt.Sprintf(leftOutText, 3, vocab.Budget); !strings.Contains(body, want) {
		t.Errorf("the answer is %q, want it to hold %q", body, want)
	}
}

// A file that cannot be read does not take the page away: the page says why
// and shows an empty file, so that the reader may write a new one.
func TestVocabularyPageSaysWhy(t *testing.T) {
	w := newWorld(t, "alice")
	path := vocab.Path(w.state, "alice")
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(strings.Repeat("a", vocab.MaxBytes+1)), 0o600); err != nil {
		t.Fatal(err)
	}

	rec := w.get(t, "/vocabulary")
	if rec.Code != http.StatusOK {
		t.Fatalf("the page answered %d, want 200", rec.Code)
	}
	body := rec.Body.String()
	if want := fmt.Sprintf(vocabTooLargeText, vocab.MaxBytes+1, vocab.MaxBytes); !strings.Contains(body, want) {
		t.Errorf("the page does not say %q", want)
	}
	// The file is empty, so that a new one may be written.
	textarea := regexp.MustCompile(`(?s)<textarea[^>]*>(.*?)</textarea>`).FindStringSubmatch(body)
	if textarea == nil {
		t.Fatalf("the page has no textarea: %s", body)
	}
	if textarea[1] != "" {
		t.Errorf("the textarea holds %q, want nothing", textarea[1])
	}
}

// The vocabulary of a person is their own: the page of another person shows
// none of its words.
func TestVocabularyIsOwn(t *testing.T) {
	w := newWorld(t, "alice")
	saveVocabulary(t, w, "alice", theFile)

	mux := http.NewServeMux()
	w.server.routes(mux)
	h := asPerson(Guard(mux, testHost, testOrigin, testToken), "bob")

	req := httptest.NewRequest("GET", "/vocabulary", nil)
	req.Host = testHost
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("the page answered %d, want 200", rec.Code)
	}
	if strings.Contains(rec.Body.String(), "Huginn") {
		t.Error("the page of another person shows the words of the first")
	}
}

// A file that cannot be read for another reason says so in a plain sentence:
// the error names the server's paths, and it goes to the log.
func TestVocabularyPageHidesTheError(t *testing.T) {
	w := newWorld(t, "alice")
	// A directory where the file belongs cannot be read as a file.
	if err := os.MkdirAll(vocab.Path(w.state, "alice"), 0o700); err != nil {
		t.Fatal(err)
	}

	body := w.get(t, "/vocabulary").Body.String()
	// The sentence is an error, so it is red.
	if !strings.Contains(body, `<p class="msg bad">`+vocabFailedText) {
		t.Errorf("the page does not say %q in red", vocabFailedText)
	}
	if strings.Contains(body, w.state) {
		t.Errorf("the page shows the path of the state directory: %s", body)
	}
}
