// SPDX-License-Identifier: AGPL-3.0-or-later

package web

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"strconv"
	"strings"

	"github.com/nemesis398/sudr/internal/auth"
	"github.com/nemesis398/sudr/internal/export"
	"github.com/nemesis398/sudr/internal/say"
	"github.com/nemesis398/sudr/internal/store"
	"github.com/nemesis398/sudr/internal/transcript"
)

// transcriptView is what the transcript page draws (spec §4.4).
//
// The tape and the script are not here: the browser draws them from the
// answer of the engine, so that the server sends a file and gets out of the
// way (spec §4.6).
type transcriptView struct {
	// ID is the number of the recording.
	ID int64
	// Name is the name of the recording, as it was uploaded.
	Name string
	// State is the state of the recording: queued, running, done, failed.
	State string
	// Language, Length, Words and When make the line under the name.
	Language string
	Length   string
	// Words is how many words the recording has, with the word behind it.
	Words string
	When  string
	// Realtime is how much faster than the real time the engine was, and
	// RealtimeWord is the word behind it. The two are apart, because the
	// factor gets a fixed width (spec §4.3).
	Realtime     string
	RealtimeWord string
	// DataSrc is where the browser fetches the answer of the engine from.
	DataSrc string
	// Done says that the recording has a transcript.
	Done bool
	// NoSpeech says that the engine found no speech in the recording. It
	// carries the sentence, and is empty when there are words.
	NoSpeech string
	// Error is what a failed recording says.
	Error string
	// Shared says that the transcript is shared with the household.
	Shared bool
	// CanShare says that the reader owns the transcript and may share it.
	CanShare bool
	// CanDelete says that the reader owns the recording and may delete it.
	CanDelete bool
	// ConfirmTitle and Confirm are the words of the dialog that stands
	// before the delete.
	ConfirmTitle string
	Confirm      string
	// Overview is the name of the page the reader comes back to.
	Overview string
}

// transcript answers the page of a recording.
//
// A recording of somebody else that is not shared is not there, so that a
// number tells nobody anything (spec §5.4).
func (s *Server) transcript(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	person := auth.FromContext(ctx)
	job, ok := s.visibleJob(w, r)
	if !ok {
		return
	}
	view, err := s.transcriptView(ctx, job, person)
	if err != nil {
		slog.Error("the transcript of the recording could not be read",
			"recording", job.ID, "error", err)
		refuse(w, http.StatusInternalServerError, say.ErrPageFailed)
		return
	}
	data := s.barData("transcript", r, person, space(r))
	data.View = s.barOf(ctx, person)
	data.Transcript = &view
	s.draw(w, data)
}

// transcriptView is what the page of a recording shows.
//
// A transcript that cannot be read is an error and not an empty transcript:
// the page must not say that a recording has no speech when nobody knows
// what it holds.
func (s *Server) transcriptView(ctx context.Context, job store.Job, person string) (transcriptView, error) {
	v := transcriptView{
		ID:           job.ID,
		Name:         job.Name,
		State:        job.State,
		ConfirmTitle: say.ConfirmDelete,
		Confirm:      say.ConfirmDeleteWhy,
		Overview:     say.TabOverview,
	}
	if job.State == store.StateDone {
		row, err := s.deps.Store.Transcript(ctx, job.ID)
		if err != nil {
			// A transcript that cannot be read is an error and not an
			// empty transcript: the page must not say that a recording has
			// no speech when nobody knows what it holds (spec §4.9).
			return v, err
		}
		v.Done = true
		v.Language = row.Language
		v.Length = length(durationOf(row, job))
		v.Words = fmt.Sprintf(say.Words, row.Words)
		v.When = job.FinishedAt.Local().Format("2 Jan 2006, 15:04")
		v.Shared = job.Shared
		v.CanShare = job.Owner == person
		// The realtime is the length of the recording over the time the
		// engine took (spec §4.4).
		if job.Elapsed > 0 && job.AudioSeconds > 0 {
			v.Realtime = fmt.Sprintf(say.Realtime, job.AudioSeconds/job.Elapsed)
			v.RealtimeWord = say.RealtimeWord
		}
		if row.Words == 0 {
			// The engine found no speech in the recording, so there is no
			// script to draw (spec §5.2).
			v.NoSpeech = say.NoSpeech
		} else {
			v.DataSrc = "/transcript/" + strconv.FormatInt(job.ID, 10) + "/data"
		}
		// The archive of the person refused the recording: the reason is
		// the only thing the person can act on, so it stands on the page
		// (spec §5.7).
		v.Error = job.ArchiveError
	} else {
		v.Error = job.Error
	}
	// Only the owner may act on a recording, and a recording that is at the
	// engine keeps its place (spec §5.4).
	v.CanDelete = job.Owner == person && job.State != store.StateRunning
	return v, nil
}

// transcriptData answers the answer of the engine.
//
// The file is sent as it is stored: compressed for a browser that takes
// gzip, and unpacked for one that does not (spec §4.6).
func (s *Server) transcriptData(w http.ResponseWriter, r *http.Request) {
	job, ok := s.transcriptJob(w, r)
	if !ok {
		return
	}
	packed := acceptsGzip(r)
	body, err := s.answer(job, packed)
	if err != nil {
		slog.Error("the answer of the engine could not be read",
			"recording", job.ID, "error", err)
		refuse(w, http.StatusNotFound, say.ErrNoSuch)
		return
	}

	h := w.Header()
	h.Set("Content-Type", "application/json")
	if packed {
		h.Set("Content-Encoding", "gzip")
	}
	h.Set("Cache-Control", "private, no-cache")
	h.Set("Vary", "Accept-Encoding")
	w.Write(body)
}

// acceptsGzip says whether the browser takes the answer compressed.
//
// A client that says in writing that it cannot take gzip (a q of zero) is
// answered without it.
func acceptsGzip(r *http.Request) bool {
	for _, part := range strings.Split(r.Header.Get("Accept-Encoding"), ",") {
		name, params, _ := strings.Cut(strings.TrimSpace(part), ";")
		if !strings.EqualFold(strings.TrimSpace(name), "gzip") {
			continue
		}
		return gzipAllowed(params)
	}
	return false
}

// gzipAllowed reads the weight of the gzip in the parameters of the header.
// A weight of zero is a refusal, and a weight that cannot be read is not a
// refusal.
func gzipAllowed(params string) bool {
	for _, param := range strings.Split(params, ";") {
		key, value, ok := strings.Cut(strings.TrimSpace(param), "=")
		if !ok || !strings.EqualFold(strings.TrimSpace(key), "q") {
			continue
		}
		q, err := strconv.ParseFloat(strings.TrimSpace(value), 64)
		if err != nil {
			continue
		}
		return q > 0
	}
	return true
}

// transcriptExport answers one of the three exports of a transcript
// (spec §4.10): the answer of the engine as JSON, the transcript as Markdown
// and the transcript as a PDF.
func (s *Server) transcriptExport(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	job, ok := s.transcriptJob(w, r)
	if !ok {
		return
	}
	format := r.PathValue("format")
	switch format {
	case "json":
		// The JSON export is the answer of the engine as it is, sent from
		// the compressed file (spec §4.10).
		body, err := s.answer(job, true)
		if err != nil {
			slog.Error("the answer of the engine could not be read",
				"recording", job.ID, "error", err)
			refuse(w, http.StatusNotFound, say.ErrNoSuch)
			return
		}
		h := w.Header()
		h.Set("Content-Type", "application/json")
		h.Set("Content-Encoding", "gzip")
		h.Set("Content-Disposition", export.Disposition(export.FileName(job.Name, "json")))
		w.Write(body)
	case "md", "pdf":
		// The other two exports are drawn from the answer.
		answer, err := s.answer(job, false)
		if err != nil {
			slog.Error("the answer of the engine could not be read",
				"recording", job.ID, "error", err)
			refuse(w, http.StatusNotFound, say.ErrNoSuch)
			return
		}
		parsed, err := transcript.Parse(answer)
		if err != nil {
			slog.Error("the answer of the engine could not be read",
				"recording", job.ID, "error", err)
			refuse(w, http.StatusInternalServerError, say.ErrPageFailed)
			return
		}
		model, err := s.exportModel(ctx, job, parsed)
		if err != nil {
			slog.Error("the transcript of the recording could not be read",
				"recording", job.ID, "error", err)
			refuse(w, http.StatusInternalServerError, say.ErrPageFailed)
			return
		}

		var buf bytes.Buffer
		kind := "application/pdf"
		if format == "md" {
			kind = "text/markdown; charset=utf-8"
			err = export.Markdown(&buf, model)
		} else {
			err = export.PDF(&buf, model, true)
		}
		if err != nil {
			slog.Error("the export could not be written", "recording", job.ID, "error", err)
			refuse(w, http.StatusInternalServerError, say.ErrPageFailed)
			return
		}
		h := w.Header()
		h.Set("Content-Type", kind)
		h.Set("Content-Disposition", export.Disposition(export.FileName(job.Name, format)))
		w.Write(buf.Bytes())
	default:
		refuse(w, http.StatusNotFound, say.ErrNoSuch)
	}
}

// exportModel is the transcript of a recording, ready to be written out: the
// title, the source file, the language, the length, the number of words, the
// moment it was transcribed and the segments with their times (spec §4.10).
func (s *Server) exportModel(ctx context.Context, job store.Job, answer transcript.Answer) (export.Model, error) {
	row, err := s.deps.Store.Transcript(ctx, job.ID)
	if err != nil {
		return export.Model{}, err
	}
	return export.Model{
		Title:       job.Name,
		Source:      job.Name,
		Language:    row.Language,
		Duration:    durationOf(row, job),
		Words:       row.Words,
		Transcribed: job.FinishedAt.Local(),
		Segments:    answer.Segments,
	}, nil
}

// share shares a transcript with the household, or takes it back.
//
// Only the owner may do it, so a transcript of somebody else is not there
// (spec §5.4).
func (s *Server) share(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	if s.deps.Store == nil {
		slog.Error("there is no store to share a transcript in")
		refuse(w, http.StatusInternalServerError, say.ErrActionFailed)
		return
	}
	id, ok := recordingID(r.PathValue("id"))
	if !ok {
		refuse(w, http.StatusNotFound, say.ErrNoSuch)
		return
	}
	if err := r.ParseForm(); err != nil {
		refuse(w, http.StatusBadRequest, say.ErrActionFailed)
		return
	}
	value := r.PostFormValue("shared")
	if value != "0" && value != "1" {
		refuse(w, http.StatusBadRequest, say.ErrActionFailed)
		return
	}
	person := auth.FromContext(ctx)
	shared := value == "1"
	err := s.deps.Store.SetShared(ctx, person, id, shared)
	switch {
	case err == nil:
	case errors.Is(err, store.ErrNotFound):
		refuse(w, http.StatusNotFound, say.ErrNoSuch)
		return
	case errors.Is(err, store.ErrState):
		// A recording that is not transcribed has no transcript to share.
		refuse(w, http.StatusConflict, say.ErrActionFailed)
		return
	default:
		slog.Error("the transcript could not be shared", "recording", id, "error", err)
		refuse(w, http.StatusInternalServerError, say.ErrActionFailed)
		return
	}

	// The answer is the share as it is now. The fragment carries only what
	// it shows.
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Write(s.sharePiece(transcriptView{ID: id, Shared: shared}))
	// The household sees the transcript now.
	s.notify()
}

// sharePiece draws the share of a transcript: the button that shares it with
// the household and the button that takes it back.
func (s *Server) sharePiece(v transcriptView) []byte {
	return drawPiece(s.tpl, "share", v)
}

// visibleJob reads the recording of the path as the reader may see it.
//
// A recording of somebody else that is not shared is not there, so that a
// number tells nobody anything (spec §5.4).
func (s *Server) visibleJob(w http.ResponseWriter, r *http.Request) (store.Job, bool) {
	if s.deps.Store == nil {
		slog.Error("there is no store to read a recording from")
		refuse(w, http.StatusInternalServerError, say.ErrPageFailed)
		return store.Job{}, false
	}
	id, ok := recordingID(r.PathValue("id"))
	if !ok {
		refuse(w, http.StatusNotFound, say.ErrNoSuch)
		return store.Job{}, false
	}
	job, err := s.deps.Store.Visible(r.Context(), auth.FromContext(r.Context()), id)
	if err != nil {
		refuse(w, http.StatusNotFound, say.ErrNoSuch)
		return store.Job{}, false
	}
	return job, true
}

// transcriptJob reads the recording of the path as the reader may see it,
// and only when it has a transcript: a recording that waits has none to read.
func (s *Server) transcriptJob(w http.ResponseWriter, r *http.Request) (store.Job, bool) {
	job, ok := s.visibleJob(w, r)
	if !ok {
		return store.Job{}, false
	}
	if job.State != store.StateDone {
		refuse(w, http.StatusNotFound, say.ErrNoSuch)
		return store.Job{}, false
	}
	return job, true
}

// answer reads the answer of the engine of a recording: the stored bytes of
// the compressed file, or what is in them.
func (s *Server) answer(job store.Job, packed bool) ([]byte, error) {
	path := transcript.Path(s.deps.StateDir, job.Owner, job.ID)
	if packed {
		return os.ReadFile(path)
	}
	return transcript.ReadGz(path)
}

// recordingID reads the number of a recording from the path.
//
// Only digits are a number: a name and a negative number are not a
// recording, so that a number tells nobody anything (spec §5.4).
func recordingID(raw string) (int64, bool) {
	if raw == "" {
		return 0, false
	}
	for _, r := range raw {
		if r < '0' || r > '9' {
			return 0, false
		}
	}
	id, err := strconv.ParseInt(raw, 10, 64)
	if err != nil || id <= 0 {
		return 0, false
	}
	return id, true
}
