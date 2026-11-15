// SPDX-License-Identifier: AGPL-3.0-or-later

package vocab

import (
	"bytes"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/nemesis398/sudr/internal/say"
)

// theFile is the vocabulary of the plan, in the format ravnix's ravnix-dict
// writes: a word, then fields after " | ".
const theFile = `# comment
   # an indented comment
Huginn | lang=de,en | heard=Hugin;who gin
Open WebUI
Mittelwert | lang=de
Average | lang=en | foo=bar
  | lang=de
CLAUDE.md
`

func TestParse(t *testing.T) {
	want := []Term{
		{Word: "Huginn", Langs: []string{"de", "en"}},
		{Word: "Open WebUI"},
		{Word: "Mittelwert", Langs: []string{"de"}},
		{Word: "Average", Langs: []string{"en"}},
		{Word: "CLAUDE.md"},
	}
	got := Parse(theFile)
	if len(got) != len(want) {
		t.Fatalf("Parse gives %d terms, want %d: %+v", len(got), len(want), got)
	}
	for i, w := range want {
		if got[i].Word != w.Word {
			t.Errorf("term %d is %q, want %q", i, got[i].Word, w.Word)
		}
		if !slices.Equal(got[i].Langs, w.Langs) {
			t.Errorf("term %q has the languages %v, want %v", got[i].Word, got[i].Langs, w.Langs)
		}
	}
}

// checkTerms compares the terms with the ones wanted.
func checkTerms(t *testing.T, got, want []Term) {
	t.Helper()
	if len(got) != len(want) {
		t.Fatalf("Parse gives %d terms, want %d: %+v", len(got), len(want), got)
	}
	for i, w := range want {
		if got[i].Word != w.Word {
			t.Errorf("term %d is %q, want %q", i, got[i].Word, w.Word)
		}
		if !slices.Equal(got[i].Langs, w.Langs) {
			t.Errorf("term %q has the languages %v, want %v", got[i].Word, got[i].Langs, w.Langs)
		}
	}
}

func TestParseByteOrderMark(t *testing.T) {
	checkTerms(t, Parse("\xef\xbb\xbf"+theFile), Parse(theFile))
}

func TestParseCarriageReturns(t *testing.T) {
	checkTerms(t, Parse(strings.ReplaceAll(theFile, "\n", "\r\n")), Parse(theFile))
}

// The languages are read the way ravnix-dict reads them: the key is trimmed,
// the value is lower cased, and a key that is not "lang" is a field that
// ravnix-dict does not know either.
func TestParseLanguages(t *testing.T) {
	checkTerms(t, Parse("Huginn | lang=DE\nMittelwert | lang = de , EN \nFenster | Lang=de\nHimmler | lang=de,en\n"), []Term{
		{Word: "Huginn", Langs: []string{"de"}},
		{Word: "Mittelwert", Langs: []string{"de", "en"}},
		{Word: "Fenster"},
		{Word: "Himmler", Langs: []string{"de", "en"}},
	})
}

// A word that was written with an upper case language belongs to the German
// prompt, because ravnix-dict lower cases the languages too.
func TestPromptUpperCaseLanguage(t *testing.T) {
	prompt, left := Prompt(Parse("Huginn | lang=DE\nMittelwert | lang=de\n"), "de", 32)
	if prompt != "Mittelwert, Huginn" {
		t.Errorf("the prompt is %q, want %q", prompt, "Mittelwert, Huginn")
	}
	if left != 0 {
		t.Errorf("%d terms were left out, want 0", left)
	}
}

// ravnix-dict refuses a word that holds a control character, so a line like
// this one would be skipped by it. The plan gives Validate three refusals and
// not this one, so sudr takes the word as it is for now.
func TestParseControlCharacter(t *testing.T) {
	checkTerms(t, Parse("Hu\tginn | lang=de\n"), []Term{
		{Word: "Hu\tginn", Langs: []string{"de"}},
	})
}

func TestCost(t *testing.T) {
	for _, tc := range []struct {
		word string
		want int
	}{
		{"Huginn", 3},
		{"Open WebUI", 5},
		{"Mittelwert", 5},
		{"Average", 4},
		{"CLAUDE.md", 4},
		{"Ü", 2},
	} {
		if got := Cost(tc.word); got != tc.want {
			t.Errorf("Cost(%q) is %d, want %d", tc.word, got, tc.want)
		}
	}
}

func TestPromptOrder(t *testing.T) {
	terms := Parse(theFile)
	for _, tc := range []struct {
		lang string
		want string
	}{
		{"de", "CLAUDE.md, Mittelwert, Open WebUI, Huginn"},
		{"en", "CLAUDE.md, Average, Open WebUI, Huginn"},
		{"auto", "CLAUDE.md, Average, Mittelwert, Open WebUI, Huginn"},
	} {
		prompt, left := Prompt(terms, tc.lang, 32)
		if prompt != tc.want {
			t.Errorf("the prompt for %s is %q, want %q", tc.lang, prompt, tc.want)
		}
		if left != 0 {
			t.Errorf("the prompt for %s left %d terms out, want 0", tc.lang, left)
		}
	}
}

func TestPromptBudget(t *testing.T) {
	terms := Parse(theFile)
	prompt, left := Prompt(terms, "de", 8)
	if prompt != "Open WebUI, Huginn" {
		t.Errorf("the prompt is %q, want %q", prompt, "Open WebUI, Huginn")
	}
	if left != 2 {
		t.Errorf("%d terms were left out, want 2", left)
	}
	prompt, left = Prompt(nil, "de", 8)
	if prompt != "" {
		t.Errorf("the prompt of no terms is %q, want the empty one", prompt)
	}
	if left != 0 {
		t.Errorf("%d terms were left out of an empty vocabulary, want 0", left)
	}
}

func TestValidate(t *testing.T) {
	if err := Validate(strings.Repeat("a", MaxBytes)); err != nil {
		t.Errorf("a vocabulary of %d bytes is refused: %v", MaxBytes, err)
	}
	if err := Validate(strings.Repeat("a", MaxBytes+1)); err == nil {
		t.Errorf("a vocabulary of %d bytes is accepted", MaxBytes+1)
	}
	if err := Validate(string([]byte{0xff, 0xfe})); err == nil {
		t.Error("a vocabulary that is not UTF-8 is accepted")
	}
	if err := Validate("Huginn\x00"); err == nil {
		t.Error("a vocabulary with a NUL byte is accepted")
	}
}

// The reasons a refused vocabulary shows are sentences of internal/say, so
// they are written there and nowhere else.
func TestValidateReasonsComeFromSay(t *testing.T) {
	err := Validate(strings.Repeat("a", MaxBytes+1))
	if err == nil {
		t.Fatal("a vocabulary over the limit is accepted")
	}
	if want := fmt.Sprintf(say.ErrVocabTooLarge, MaxBytes+1, MaxBytes); err.Error() != want {
		t.Errorf("the error is %q, want %q", err, want)
	}
	err = Validate(string([]byte{0xff, 0xfe}))
	if err == nil {
		t.Fatal("a vocabulary that is not UTF-8 is accepted")
	}
	if err.Error() != say.ErrVocabNotUTF8 {
		t.Errorf("the error is %q, want %q", err, say.ErrVocabNotUTF8)
	}
	err = Validate("Huginn\x00")
	if err == nil {
		t.Fatal("a vocabulary with a NUL byte is accepted")
	}
	if err.Error() != say.ErrVocabNUL {
		t.Errorf("the error is %q, want %q", err, say.ErrVocabNUL)
	}
}

// The limit is a property of the file, so a file that grew past it on disk is
// refused as well.
func TestLoadRefusesTooLarge(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "big.txt")
	if err := os.WriteFile(path, bytes.Repeat([]byte("a"), MaxBytes+1), 0o600); err != nil {
		t.Fatal(err)
	}
	text, err := Load(path)
	if err == nil {
		t.Fatalf("a file of %d bytes is read: %d bytes", MaxBytes+1, len(text))
	}
	if want := fmt.Sprintf(say.ErrVocabTooLarge, MaxBytes+1, MaxBytes); err.Error() != want {
		t.Errorf("the error is %q, want %q", err, want)
	}
}

func TestSaveLoad(t *testing.T) {
	dir := t.TempDir()
	path := Path(dir, "alice")
	if err := Save(path, theFile); err != nil {
		t.Fatalf("Save: %v", err)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatalf("stat %s: %v", path, err)
	}
	if mode := info.Mode().Perm(); mode != 0o600 {
		t.Errorf("the vocabulary file has mode %04o, want 0600", mode)
	}
	dirInfo, err := os.Stat(filepath.Dir(path))
	if err != nil {
		t.Fatalf("stat %s: %v", filepath.Dir(path), err)
	}
	if mode := dirInfo.Mode().Perm(); mode != 0o700 {
		t.Errorf("the vocabulary directory has mode %04o, want 0700", mode)
	}
	got, err := Load(path)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if got != theFile {
		t.Errorf("the vocabulary came back as %q, want %q", got, theFile)
	}
	got, err = Load(Path(dir, "nobody"))
	if err != nil {
		t.Errorf("Load of a missing file: %v", err)
	}
	if got != "" {
		t.Errorf("Load of a missing file gives %q, want the empty string", got)
	}
}

// A second save replaces the file and leaves nothing behind.
func TestSaveTwice(t *testing.T) {
	dir := t.TempDir()
	path := Path(dir, "alice")
	if err := Save(path, theFile); err != nil {
		t.Fatalf("Save: %v", err)
	}
	if err := Save(path, "Mittelwert | lang=de\n"); err != nil {
		t.Fatalf("the second Save: %v", err)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatalf("stat %s: %v", path, err)
	}
	if mode := info.Mode().Perm(); mode != 0o600 {
		t.Errorf("the vocabulary file has mode %04o, want 0600", mode)
	}
	got, err := Load(path)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if got != "Mittelwert | lang=de\n" {
		t.Errorf("the vocabulary came back as %q, want the second text", got)
	}
	entries, err := os.ReadDir(filepath.Dir(path))
	if err != nil {
		t.Fatalf("read %s: %v", filepath.Dir(path), err)
	}
	for _, entry := range entries {
		if strings.HasPrefix(entry.Name(), ".vocab-") {
			t.Errorf("the temporary file %s is still there", entry.Name())
		}
	}
}

// A file that sudr would refuse to read back is not written.
func TestSaveRefusesWhatValidateRefuses(t *testing.T) {
	dir := t.TempDir()
	path := Path(dir, "alice")
	if err := Save(path, strings.Repeat("a", MaxBytes+1)); err == nil {
		t.Error("a vocabulary over the limit is written")
	}
	if err := Save(path, "Huginn\x00"); err == nil {
		t.Error("a vocabulary with a NUL byte is written")
	}
	if _, err := os.Stat(path); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("the file is there after a refused save: %v", err)
	}
}
