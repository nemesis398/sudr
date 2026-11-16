// SPDX-License-Identifier: AGPL-3.0-or-later

package web

import (
	"fmt"
	"log/slog"
	"net/http"

	"github.com/nemesis398/sudr/internal/auth"
	"github.com/nemesis398/sudr/internal/say"
	"github.com/nemesis398/sudr/internal/vocab"
)

// vocabularyView is what the vocabulary page shows: the file of the reader
// and the number of its words (spec §4.7).
type vocabularyView struct {
	// Count is the heading of the page.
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
	text, err := vocab.Load(vocab.Path(s.deps.StateDir, person))
	if err != nil {
		slog.Error("the vocabulary could not be read", "person", person, "error", err)
		return vocabularyView{
			Count:   fmt.Sprintf(say.SecVocabulary, 0),
			Message: fmt.Sprintf(say.ErrVocab, err),
		}
	}
	return vocabularyView{
		Count: fmt.Sprintf(say.SecVocabulary, len(vocab.Parse(text))),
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
		refuse(w, http.StatusBadRequest, fmt.Sprintf(say.ErrVocab, err))
		return
	}
	text := r.PostFormValue("text")
	if err := vocab.Save(vocab.Path(s.deps.StateDir, person), text); err != nil {
		refuse(w, http.StatusBadRequest, fmt.Sprintf(say.ErrVocab, err))
		return
	}

	terms := vocab.Parse(text)
	// The language of a recording is only known from the answer, so the count
	// is the one of the language that takes every word.
	_, left := vocab.Prompt(terms, langAuto, vocab.Budget)
	sentence := fmt.Sprintf(say.FootVocabSaved, len(terms))
	if left > 0 {
		sentence += " · " + fmt.Sprintf(say.FootLeftOut, left, vocab.Budget)
	}
	answer(w, sentence)
}
