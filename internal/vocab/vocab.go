// SPDX-License-Identifier: AGPL-3.0-or-later

// Package vocab reads a person's vocabulary and builds the prompt that goes
// with a recording (spec §4.7).
//
// The file is the one ravnix's ravnix-dict writes: a word per line, then the
// fields after " | ", among them lang=. A word without a language is in every
// language.
package vocab

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/nemesis398/sudr/internal/say"
)

const (
	// Budget is the number of estimated tokens the prompt may use. What is
	// left of the engine's context belongs to the continuation.
	Budget = 32
	// MaxBytes is the size of a vocabulary file.
	MaxBytes = 65536
	// bom is the byte order mark an editor may write at the start of a
	// file. ravnix-dict strips one when it reads and writes it back, so a
	// file that carries one has to read the same as a file that does not.
	bom = "\xef\xbb\xbf"
)

// Term is one word of a vocabulary and the languages it belongs to. An empty
// Langs means every language.
type Term struct {
	Word  string
	Langs []string
}

// Parse reads the text of a vocabulary file and gives its terms in file
// order. A line whose first character that is not a space is # is a comment,
// a line without a word is skipped, and a field other than lang= is ignored:
// heard= is what ravnix-dict writes and is not used yet.
//
// The fields are read the way ravnix-dict reads them: a field is a key and a
// value, split at the first =, the key trimmed, and the languages lower
// cased. So "lang = DE" and "lang=de" mean the same thing in both files.
func Parse(text string) []Term {
	var terms []Term
	text = strings.TrimPrefix(text, bom)
	for _, line := range strings.Split(text, "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		parts := strings.Split(line, "|")
		word := strings.TrimSpace(parts[0])
		if word == "" {
			continue
		}
		term := Term{Word: word}
		for _, field := range parts[1:] {
			key, value, ok := strings.Cut(strings.TrimSpace(field), "=")
			if !ok || strings.TrimSpace(key) != "lang" {
				continue
			}
			for _, lang := range strings.Split(value, ",") {
				if lang = strings.ToLower(strings.TrimSpace(lang)); lang != "" {
					term.Langs = append(term.Langs, lang)
				}
			}
		}
		terms = append(terms, term)
	}
	return terms
}

// Cost estimates the tokens a word takes in the prompt: a third of a
// character each, plus one for the separator. The estimate is on the high
// side, because a prompt that is too long loses its front, and the front
// holds the least important words.
func Cost(word string) int {
	return (utf8.RuneCountInString(word)+2)/3 + 1
}

// Prompt builds the prompt for a recording in the given language out of the
// terms, and says how many terms the budget left out.
//
// A term without a language is in every language, and "auto" takes every
// term, because the language of a recording is only known from the answer.
// The terms that fit go into the prompt in reverse order: whisper keeps the
// last tokens that fit, and the file's order is the priority, so the first
// line ends up last.
func Prompt(terms []Term, lang string, budget int) (prompt string, left int) {
	rest := budget
	var taken []string
	for _, term := range terms {
		if lang != "auto" && len(term.Langs) > 0 && !slices.Contains(term.Langs, lang) {
			continue
		}
		cost := Cost(term.Word)
		if cost > rest {
			left++
			continue
		}
		rest -= cost
		taken = append(taken, term.Word)
	}
	slices.Reverse(taken)
	return strings.Join(taken, ", "), left
}

// Validate refuses a vocabulary that cannot be read back: more bytes than
// the file may hold, bytes that are not UTF-8, or a NUL byte. The reason is
// one of the sentences in internal/say, because the page shows it.
func Validate(text string) error {
	switch {
	case len(text) > MaxBytes:
		return fmt.Errorf(say.ErrVocabTooLarge, len(text), MaxBytes)
	case !utf8.ValidString(text):
		return errors.New(say.ErrVocabNotUTF8)
	case strings.ContainsRune(text, 0):
		return errors.New(say.ErrVocabNUL)
	}
	return nil
}

// Path is the file that holds the person's vocabulary. The person is the
// space of spec §5.4: the name auth.Person made safe.
func Path(stateDir, person string) string {
	return filepath.Join(stateDir, "vocabulary", person+".txt")
}

// Load reads a vocabulary file. A file that is not there is an empty
// vocabulary and not an error: a person without one yet is normal.
//
// A file over the limit is refused: the limit is a property of the file and
// not only of the way sudr writes it, because the file may be edited on
// disk. The file is read through a limit, so a file that grew past the limit
// never comes into memory whole.
func Load(path string) (string, error) {
	f, err := os.Open(path)
	if errors.Is(err, fs.ErrNotExist) {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("read %s: %w", path, err)
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return "", fmt.Errorf("read %s: %w", path, err)
	}
	if info.Size() > MaxBytes {
		return "", fmt.Errorf(say.ErrVocabTooLarge, info.Size(), MaxBytes)
	}
	b, err := io.ReadAll(io.LimitReader(f, MaxBytes+1))
	if err != nil {
		return "", fmt.Errorf("read %s: %w", path, err)
	}
	if len(b) > MaxBytes {
		return "", fmt.Errorf(say.ErrVocabTooLarge, len(b), MaxBytes)
	}
	return string(b), nil
}

// Save writes a vocabulary file: the directory with mode 0700, the file with
// mode 0600. The text is written to a temporary file in the same directory
// and renamed into place, so a page that reads the file never sees half of
// it.
//
// The text is validated first: a file that sudr would refuse to read back is
// not written.
func Save(path, text string) error {
	if err := Validate(text); err != nil {
		return err
	}
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("create %s: %w", dir, err)
	}
	// MkdirAll applies the umask and leaves an existing directory alone.
	if err := os.Chmod(dir, 0o700); err != nil {
		return fmt.Errorf("restrict %s: %w", dir, err)
	}
	tmp, err := os.CreateTemp(dir, ".vocab-*")
	if err != nil {
		return fmt.Errorf("create a temporary file in %s: %w", dir, err)
	}
	name := tmp.Name()
	defer os.Remove(name)
	if err := tmp.Chmod(0o600); err != nil {
		tmp.Close()
		return fmt.Errorf("restrict %s: %w", name, err)
	}
	if _, err := tmp.WriteString(text); err != nil {
		tmp.Close()
		return fmt.Errorf("write %s: %w", name, err)
	}
	if err := errors.Join(tmp.Sync(), tmp.Close()); err != nil {
		return fmt.Errorf("write %s: %w", name, err)
	}
	if err := os.Rename(name, path); err != nil {
		return fmt.Errorf("rename %s: %w", name, err)
	}
	return nil
}
