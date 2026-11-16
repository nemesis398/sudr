// SPDX-License-Identifier: AGPL-3.0-or-later

package web

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"mime/multipart"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"

	"github.com/nemesis398/sudr/internal/auth"
	"github.com/nemesis398/sudr/internal/media"
	"github.com/nemesis398/sudr/internal/say"
	"github.com/nemesis398/sudr/internal/store"
)

// framing is how much bigger than the file the body of an upload may be:
// the headers of the multipart body and its boundary. It is what lets a
// file of exactly the limit through.
const framing = 1 << 20

// The errors of the writing of an upload. The caller turns them into a
// sentence, so these texts stay inside the package.
var (
	errTooBig   = errors.New("web: the file is bigger than the limit")
	errCutShort = errors.New("web: the upload broke off")
	errNoFile   = errors.New("web: the body carries no file")
)

// Limits are the limits of an upload (spec §5.3).
type Limits struct {
	// MaxBytes is the largest file that is accepted.
	MaxBytes int64
	// MaxSeconds is the longest recording that is accepted.
	MaxSeconds float64
	// FreeReserve is the space that stays free on the state directory's
	// file system.
	FreeReserve int64
	// Free gives the free space of a file system.
	Free func(path string) (int64, error)
}

// DefaultLimits are the limits of the spec: four gigabytes, three hours and
// five gigabytes that stay free.
func DefaultLimits() Limits {
	return Limits{
		MaxBytes:    4 << 30,
		MaxSeconds:  10800,
		FreeReserve: 5 << 30,
		Free:        freeSpace,
	}
}

// freeSpace gives the free space of the file system that holds path.
func freeSpace(path string) (int64, error) {
	var st syscall.Statfs_t
	if err := syscall.Statfs(path, &st); err != nil {
		return 0, fmt.Errorf("the free space of %s could not be read: %w", path, err)
	}
	return int64(st.Bavail) * int64(st.Bsize), nil
}

// upload takes a recording and puts it into the queue of its person
// (spec §5.3).
//
// The order of the steps is the order of the spec: the person, the mode and
// the language, the waiting count, the length the browser announced, the
// file itself, the space on the disk, what the file is, and then the job.
func (s *Server) upload(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	person := auth.FromContext(ctx)
	limits := s.deps.Limits

	// The person, the mode and the language.
	mode := r.URL.Query().Get("mode")
	if mode != "now" && mode != "queue" {
		refuse(w, http.StatusBadRequest, say.ErrModeUnknown)
		return
	}
	language := r.URL.Query().Get("language")
	if language == "" {
		language = "auto"
	}
	if language != "auto" && language != "de" && language != "en" {
		refuse(w, http.StatusBadRequest, say.ErrLanguageUnknown)
		return
	}

	// The waiting count: the eleventh recording is refused before any of it
	// is stored (spec §5.2).
	if s.deps.Store == nil {
		slog.Error("there is no store to read the queues from")
		refuse(w, http.StatusInternalServerError, say.ErrQueueUnreadable)
		return
	}
	counts, err := s.deps.Store.WaitingByOwner(ctx)
	if err != nil {
		slog.Error("the queues could not be read", "error", err)
		refuse(w, http.StatusInternalServerError, say.ErrQueueUnreadable)
		return
	}
	if waiting := counts[person]; waiting >= store.MaxWaiting {
		refuse(w, http.StatusConflict, fmt.Sprintf(say.ErrQueueFull, waiting, store.MaxWaiting))
		return
	}

	// The length the browser announced: a body that is too big is refused
	// at once, with its size, without reading any of it.
	if r.ContentLength > 0 {
		if r.ContentLength > limits.MaxBytes+framing {
			refuse(w, http.StatusRequestEntityTooLarge, fmt.Sprintf(say.ErrTooLarge, media.Size(r.ContentLength)))
			return
		}
		if !s.room(r.ContentLength) {
			refuse(w, http.StatusInsufficientStorage, say.ErrDiskFull)
			return
		}
	}

	// The file itself.
	part, err := filePart(r)
	if err != nil {
		if errors.Is(err, errNoFile) {
			slog.Error("the body carries no file")
		} else {
			slog.Error("the body could not be read", "error", err)
		}
		refuse(w, http.StatusUnprocessableEntity, say.ErrNotMedia)
		return
	}
	name := media.CleanName(part.FileName())
	dir := filepath.Join(s.deps.StateDir, "uploads", person)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		slog.Error("the upload directory could not be made", "path", dir, "error", err)
		refuse(w, http.StatusInternalServerError, say.ErrStoreFailed)
		return
	}
	path, err := uploadPath(dir, media.Ext(part.FileName()))
	if err != nil {
		slog.Error("the name of the recording could not be made", "error", err)
		refuse(w, http.StatusInternalServerError, say.ErrStoreFailed)
		return
	}

	written, err := writeUpload(path, part, limits.MaxBytes)
	switch {
	case errors.Is(err, errTooBig):
		remove(path)
		size := r.ContentLength
		if size <= 0 {
			size = written
		}
		refuse(w, http.StatusRequestEntityTooLarge, fmt.Sprintf(say.ErrTooLarge, media.Size(size)))
		return
	case errors.Is(err, errCutShort):
		remove(path)
		refuse(w, http.StatusBadRequest, say.ErrCutShort)
		return
	case err != nil:
		remove(path)
		slog.Error("the recording could not be written", "path", path, "error", err)
		refuse(w, http.StatusInternalServerError, say.ErrWriteFailed)
		return
	}

	// The space on the disk, now that the file is there.
	if !s.room(written) {
		remove(path)
		refuse(w, http.StatusInsufficientStorage, say.ErrDiskFull)
		return
	}

	// What the file is: ffprobe decides, not the name (spec §5.3).
	//
	// A probe that ran out of time and a host without ffprobe are not the
	// file's fault, so they get their own sentences and their own status:
	// the file may be perfectly good.
	info, err := media.Probe(ctx, path)
	if err != nil {
		remove(path)
		switch {
		case errors.Is(err, media.ErrNoSound):
			refuse(w, http.StatusUnprocessableEntity, say.ErrNoSound)
		case errors.Is(err, media.ErrNotMedia):
			refuse(w, http.StatusUnprocessableEntity, say.ErrNotMedia)
		case errors.Is(err, context.DeadlineExceeded), errors.Is(err, context.Canceled):
			slog.Error("the probe did not finish", "error", err)
			refuse(w, http.StatusInternalServerError, say.ErrProbeTimeout)
		case errors.Is(err, exec.ErrNotFound):
			slog.Error("ffprobe is not installed", "error", err)
			refuse(w, http.StatusInternalServerError, say.ErrNoProbe)
		default:
			slog.Error("the recording could not be read", "error", err)
			refuse(w, http.StatusUnprocessableEntity, say.ErrNotMedia)
		}
		return
	}
	if info.Seconds > limits.MaxSeconds {
		remove(path)
		refuse(w, http.StatusUnprocessableEntity, fmt.Sprintf(say.ErrTooLong, length(info.Seconds)))
		return
	}

	// The recording joins the queue of its person.
	_, err = s.deps.Store.CreateJob(ctx, store.NewJob{
		Owner:        person,
		Name:         name,
		UploadPath:   path,
		Language:     language,
		Bytes:        written,
		AudioSeconds: info.Seconds,
		Front:        mode == "now",
	})
	if err != nil {
		remove(path)
		if errors.Is(err, store.ErrQueueFull) {
			refuse(w, http.StatusConflict, fmt.Sprintf(say.ErrQueueFull, store.MaxWaiting, store.MaxWaiting))
			return
		}
		slog.Error("the recording could not be queued", "error", err)
		refuse(w, http.StatusInternalServerError, say.ErrJobFailed)
		return
	}

	// The workers and the browser.
	if s.deps.Queue != nil {
		s.deps.Queue.Wake()
	}
	s.notify()
	w.WriteHeader(http.StatusCreated)
}

// filePart is the part of the body that carries the file: the first part
// named "file".
//
// A body that carries no such part is errNoFile. A body that could not be
// read at all keeps its reason, so that the log says what happened.
func filePart(r *http.Request) (*multipart.Part, error) {
	reader, err := r.MultipartReader()
	if err != nil {
		return nil, err
	}
	for {
		part, err := reader.NextPart()
		if errors.Is(err, io.EOF) {
			return nil, errNoFile
		}
		if err != nil {
			return nil, fmt.Errorf("the body could not be read: %w", err)
		}
		if part.FormName() == "file" {
			return part, nil
		}
		part.Close()
	}
}

// uploadPath is where a recording waits: uploads/<person>/<random>.<ext>.
func uploadPath(dir, ext string) (string, error) {
	var b [8]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	return filepath.Join(dir, hex.EncodeToString(b[:])+"."+ext), nil
}

// writeUpload streams the file into path and counts the bytes.
//
// It stops when the file is bigger than the limit and says so, and it says
// when the body broke off: a file that is half there is worse than none.
func writeUpload(path string, part io.Reader, limit int64) (int64, error) {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return 0, err
	}
	defer f.Close()
	// The umask may have taken bits off the mode of the file.
	if err := f.Chmod(0o600); err != nil {
		return 0, err
	}
	buf := make([]byte, 64<<10)
	var written int64
	for {
		n, rerr := part.Read(buf)
		if n > 0 {
			if _, werr := f.Write(buf[:n]); werr != nil {
				return written, werr
			}
			written += int64(n)
			if written > limit {
				return written, errTooBig
			}
		}
		if errors.Is(rerr, io.EOF) {
			return written, nil
		}
		if rerr != nil {
			return written, errCutShort
		}
	}
}

// room says whether the state directory's file system has room for size
// more bytes and still keeps the reserve free.
//
// A space that cannot be read is no room: the rule exists to keep the
// server's disk from filling, and a file system that does not answer is no
// promise.
func (s *Server) room(size int64) bool {
	free, err := s.deps.Limits.Free(s.deps.StateDir)
	if err != nil {
		slog.Error("the free space could not be read", "error", err)
		return false
	}
	return free-size >= s.deps.Limits.FreeReserve
}

// remove takes a file away. A file that is not there is not an error.
func remove(path string) {
	if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		slog.Error("the file could not be deleted", "path", path, "error", err)
	}
}
