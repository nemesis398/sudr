// SPDX-License-Identifier: AGPL-3.0-or-later

package web

import (
	"errors"
	"fmt"
	"log/slog"
	"net/http"

	"github.com/nemesis398/sudr/internal/auth"
	"github.com/nemesis398/sudr/internal/vocab"
)

const (
	vocabFailedText   = "The vocabulary could not be read."
	vocabNotSavedText = "The vocabulary could not be saved."
	vocabTooLargeText = "The vocabulary is %d bytes. The limit is %d."
	vocabNotUTF8Text  = "The vocabulary is not UTF-8."
	vocabNULText      = "The vocabulary holds a NUL byte."
	vocabSavedText    = "Saved the vocabulary with %s."
	leftOutText       = "The prompt leaves %d of them out: its budget is %d tokens."
)

// vocabCountOf is the count of the words in the heading.
func vocabCountOf(n int) string {
	return count(n, "word", "words")
}

// vocabSavedOf is the sentence for a vocabulary that was saved.
func vocabSavedOf(n int) string {
	return fmt.Sprintf(vocabSavedText, vocabCountOf(n))
}

// vocabularyView is what the vocabulary page shows: the file of the reader
// and the number of its words.
type vocabularyView struct {
	// Count is how many words the file holds.
	Count string
	// Text is the file, as it is on the disk.
	Text string
	// Message says why the file could not be read, when it could not be.
	Message string
}

// vocabularyOf reads the vocabulary of a person and gives the page what it
// shows.
//
// A file that cannot be read does not take the page away: the page says why
// and shows an empty file, so that the reader may write a new one.
func (s *Server) vocabularyOf(person string) vocabularyView {
	text, err := vocab.Load(vocab.Path(s.cfg.StateDir, person))
	if err != nil {
		slog.Error("read vocabulary", "person", person, "error", err)
		msg, ok := vocabReason(err)
		if !ok {
			msg = vocabFailedText
		}
		return vocabularyView{
			Count:   vocabCountOf(0),
			Message: msg,
		}
	}
	return vocabularyView{
		Count: vocabCountOf(len(vocab.Parse(text))),
		Text:  text,
	}
}

// saveVocabulary writes the vocabulary of the reader.
//
// The file is written only when it is one that sudr would read back, and the
// answer says how many words it holds and how many of them the budget of
// the prompt left out.
func (s *Server) saveVocabulary(w http.ResponseWriter, r *http.Request) {
	person := auth.FromContext(r.Context())
	if err := r.ParseForm(); err != nil {
		slog.Warn("read vocabulary form", "person", person, "error", err)
		refuse(w, http.StatusBadRequest, vocabFailedText)
		return
	}
	text := r.PostFormValue("text")
	if err := vocab.Save(vocab.Path(s.cfg.StateDir, person), text); err != nil {
		msg, ok := vocabReason(err)
		if !ok {
			slog.Error("save vocabulary", "person", person, "error", err)
			msg = vocabNotSavedText
		}
		refuse(w, http.StatusBadRequest, msg)
		return
	}

	terms := vocab.Parse(text)
	// The language of a recording is only known from the answer, so the count
	// is the one of the language that takes every word.
	_, left := vocab.Prompt(terms, langAuto, vocab.Budget)
	sentence := vocabSavedOf(len(terms))
	if left > 0 {
		sentence += " " + fmt.Sprintf(leftOutText, left, vocab.Budget)
	}
	answer(w, sentence)
}

// vocabReason words why the vocab package refused a vocabulary. It says
// false for any other error: its detail can name the server's paths, so the
// caller logs it and answers a plain sentence.
func vocabReason(err error) (string, bool) {
	var big *vocab.TooLargeError
	switch {
	case errors.As(err, &big):
		return fmt.Sprintf(vocabTooLargeText, big.Size, vocab.MaxBytes), true
	case errors.Is(err, vocab.ErrNotUTF8):
		return vocabNotUTF8Text, true
	case errors.Is(err, vocab.ErrNUL):
		return vocabNULText, true
	}
	return "", false
}
