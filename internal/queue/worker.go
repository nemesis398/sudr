// SPDX-License-Identifier: AGPL-3.0-or-later

package queue

import (
	"context"
	"errors"
	"log/slog"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/nemesis398/sudr/internal/media"
	"github.com/nemesis398/sudr/internal/store"
	"github.com/nemesis398/sudr/internal/transcript"
	"github.com/nemesis398/sudr/internal/vocab"
	"github.com/nemesis398/sudr/internal/whisper"
)

// convertTimeout is how long ffmpeg may take on one recording (spec §5.3).
const convertTimeout = 30 * time.Minute

// saveTimeout is how long a write that has to happen even when the service is
// stopping may take.
const saveTimeout = 10 * time.Second

// The kinds of failure of a recording. The Error of a failed job holds the
// kind, and for some kinds a detail after ": ". The web words them.
const (
	// FailExtract is a sound that ffmpeg could not extract. The detail is
	// ffmpeg's error.
	FailExtract = "extract"
	// FailEngine is an engine that refused the file or answered something
	// that cannot be read. The detail is what it said.
	FailEngine = "engine"
	// FailStopped is an engine that stopped MaxAttempts times on the
	// recording.
	FailStopped = "stopped"
	// FailWrite is an answer that could not be written.
	FailWrite = "write"
	// FailStore is a transcript that could not be saved.
	FailStore = "store"
)

// Failure splits the Error of a failed job into its kind and its detail. An
// Error written before the kinds existed has no kind the web knows.
func Failure(reason string) (kind, detail string) {
	kind, detail, _ = strings.Cut(reason, ": ")
	return kind, detail
}

// running is a recording that is at the engine. It is the one thing the
// worker and the cancel share: the cancel reaches the request through it,
// and it says whether the person asked for the cancel or the service stopped.
type running struct {
	// cancel ends the request to the engine.
	cancel context.CancelFunc

	mu sync.Mutex
	// user says the person asked for the cancel and not the service stopping.
	user bool
}

// cancelByUser ends the request and says who asked for it.
func (r *running) cancelByUser() {
	r.mu.Lock()
	r.user = true
	r.mu.Unlock()
	r.cancel()
}

// askedByUser tells whether the person asked for the cancel.
func (r *running) askedByUser() bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.user
}

// worker is the loop of one worker: it waits for something to do, takes a
// recording and gives it to its instance.
func (q *Queue) worker(ctx context.Context, index int) {
	engine := q.instances[index].engine
	for {
		if ctx.Err() != nil {
			return
		}
		if !q.wait(ctx, index) {
			return
		}
		for {
			job, err := q.store.Claim(ctx)
			if errors.Is(err, store.ErrEmpty) {
				break
			}
			if err != nil {
				if ctx.Err() == nil {
					slog.Error("no recording could be taken", "error", err)
				}
				break
			}
			q.setBusy(index, true)
			q.changed()
			q.transcribe(ctx, index, engine, job)
			q.setBusy(index, false)
			q.changed()
			if ctx.Err() != nil {
				return
			}
			// An instance that did not answer is not asked again before its
			// wait is over.
			if q.isDown(index) {
				break
			}
		}
	}
}

// wait waits until the worker has something to do: the queue was woken, or an
// instance that did not answer may be tried again.
//
// The wait of an instance is over when its time is up. An instance whose wait
// is over is tried when there is something to do, so a wait that is over
// does not wake the worker on its own: the worker would ask the store for
// work that is not there, again and again.
func (q *Queue) wait(ctx context.Context, index int) bool {
	q.mu.Lock()
	until := q.instances[index].downUntil
	q.mu.Unlock()
	if until.IsZero() || !time.Now().Before(until) {
		select {
		case <-ctx.Done():
			return false
		case <-q.instances[index].wake:
			return true
		}
	}
	timer := time.NewTimer(time.Until(until))
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-timer.C:
		return true
	}
}

// transcribe takes one recording through the engine: the sound is taken out,
// the vocabulary of the owner goes with it, and what comes back is stored.
func (q *Queue) transcribe(ctx context.Context, index int, engine Engine, job store.Job) {
	start := time.Now()

	// The context of the recording: it ends when the service stops and when
	// the person cancels the recording.
	jobCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	run := &running{cancel: cancel}
	q.setRunning(job.ID, run)
	defer q.clearRunning(job.ID)

	// The work file goes whatever happens (spec §5.2).
	work := q.workPath(job.ID)
	defer remove(work)
	// The work file is made with the mode the files of the state directory
	// have (spec §5.4): ffmpeg writes over the file and keeps the mode.
	if err := makeWork(work); err != nil {
		slog.Error("the work file could not be made", "recording", job.ID, "error", err)
	}

	// 1. The sound: 16 kHz mono FLAC, the format the engine takes.
	convertCtx, convertCancel := context.WithTimeout(jobCtx, convertTimeout)
	err := media.ToFLAC(convertCtx, job.UploadPath, work)
	convertCancel()
	if err != nil {
		if q.stopped(ctx, job, run) {
			return
		}
		q.fail(ctx, job, FailExtract, err.Error())
		return
	}

	// 2. The prompt: the vocabulary of the owner and the language of the
	// recording (spec §4.7). The vocabulary is an aid and not the
	// recording: words that cannot be read are named in the log, and the
	// recording is transcribed without them.
	prompt, err := q.prompt(job)
	if err != nil {
		slog.Error("the vocabulary could not be read", "recording", job.ID,
			"owner", job.Owner, "error", err)
		prompt = ""
	}
	promptSave, stopPrompt := saving(ctx)
	if err := q.store.SetPrompt(promptSave, job.ID, prompt); err != nil {
		slog.Error("the prompt could not be stored", "recording", job.ID, "error", err)
	}
	stopPrompt()

	// 3. The engine. Closing the request is how a recording is canceled.
	answer, err := engine.Transcribe(jobCtx, whisper.Request{
		FLAC:     work,
		Language: job.Language,
		Prompt:   prompt,
	})
	if err != nil {
		q.engineFailed(ctx, index, job, run, err)
		return
	}

	// 4. The answer: it is stored as it came, and its segments are indexed.
	parsed, err := transcript.Parse(answer)
	if err != nil {
		q.answered(index)
		q.fail(ctx, job, FailEngine, err.Error())
		return
	}
	if err := transcript.WriteGz(transcript.Path(q.stateDir, job.Owner, job.ID), answer); err != nil {
		// The reason is the server's own business and goes into the log;
		// the job keeps only the kind of the failure (spec §4.9).
		slog.Error("the answer could not be written", "recording", job.ID, "error", err)
		q.answered(index)
		q.fail(ctx, job, FailWrite, "")
		return
	}
	indexed := make([]store.Segment, len(parsed.Segments))
	for i, s := range parsed.Segments {
		indexed[i] = store.Segment{Start: s.Start, Text: s.Text}
	}
	save, stop := saving(ctx)
	defer stop()
	if err := q.store.SaveTranscript(save, job.ID, store.TranscriptRow{
		Language: parsed.Language,
		Duration: parsed.Duration,
		Words:    parsed.Words(),
	}, indexed, time.Since(start).Seconds()); err != nil {
		// The recording is not left in a state that nothing owns: the
		// engine answered, so the recording fails with the kind of the
		// failure and stays on the server (spec §5.5, §4.9).
		slog.Error("the transcript could not be saved", "recording", job.ID, "error", err)
		q.answered(index)
		q.fail(ctx, job, FailStore, "")
		return
	}
	q.answered(index)
	q.changed()

	// 5. The recording goes to the archive of its owner, or it is deleted
	// there (spec §5.5). The archive is told about the recording as it is
	// now: it is done, and the moment of its end is there. The context is
	// one that the stopping of the service does not cancel, so that a
	// recording that is done is never left on the server.
	if q.archive != nil {
		q.archive.AfterDone(context.WithoutCancel(ctx), q.finished(save, job, start))
	}
}

// finished is the recording as the database has it now: the state is done,
// and the moment of the end and the length of the work are there. The
// reading is a second try: a recording that cannot be read keeps the state
// it must have.
func (q *Queue) finished(ctx context.Context, job store.Job, start time.Time) store.Job {
	done, err := q.store.Job(ctx, job.ID)
	if err == nil {
		return done
	}
	slog.Error("the finished recording could not be read", "recording", job.ID, "error", err)
	job.State = store.StateDone
	job.FinishedAt = time.Now().UTC()
	job.Elapsed = time.Since(start).Seconds()
	return job
}

// makeWork makes the file the sound goes into, with the mode the files of
// the state directory have (spec §5.4). ffmpeg writes over the file and
// keeps the mode.
func makeWork(path string) error {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}
	if err := f.Chmod(0o600); err != nil {
		f.Close()
		return err
	}
	return f.Close()
}

// engineFailed says what an engine that did not give an answer means for the
// recording (spec §6).
func (q *Queue) engineFailed(ctx context.Context, index int, job store.Job, run *running, err error) {
	if q.stopped(ctx, job, run) {
		return
	}
	switch {
	case errors.Is(err, whisper.ErrRefused):
		// Nothing was sent, so the attempt does not count against the
		// recording (spec §5.2).
		q.requeue(ctx, job, false)
		q.down(index, err)
	case errors.Is(err, whisper.ErrDropped):
		// The engine stopped on the recording. The third time in a row the
		// recording fails, so that one damaged file cannot hold an instance
		// forever (spec §5.2).
		if job.Attempts >= MaxAttempts {
			q.fail(ctx, job, FailStopped, "")
			return
		}
		q.requeue(ctx, job, true)
		q.down(index, err)
	default:
		msg := err.Error()
		var engineErr *whisper.EngineError
		if errors.As(err, &engineErr) {
			msg = engineErr.Message
		}
		q.answered(index)
		q.fail(ctx, job, FailEngine, msg)
	}
}

// stopped says how a recording ended without an answer: the person canceled
// it, or the service is stopping. It tells whether the recording is taken
// care of.
func (q *Queue) stopped(ctx context.Context, job store.Job, run *running) bool {
	if run.askedByUser() {
		q.canceled(ctx, job)
		return true
	}
	if ctx.Err() != nil {
		// The service is stopping: the recording waits again, and the
		// attempt it made is taken back (spec §5.2).
		q.requeue(ctx, job, false)
		return true
	}
	return false
}

// prompt is the vocabulary of the owner and the language of the recording,
// within the budget of spec §4.7. The words that do not fit are counted and
// not named, because a word of the vocabulary is the person's own.
func (q *Queue) prompt(job store.Job) (string, error) {
	text, err := vocab.Load(vocab.Path(q.stateDir, job.Owner))
	if err != nil {
		return "", err
	}
	prompt, left := vocab.Prompt(vocab.Parse(text), job.Language, vocab.Budget)
	if left > 0 {
		slog.Info("words left out of the prompt", "recording", job.ID,
			"left", left, "budget", vocab.Budget)
	}
	return prompt, nil
}

// requeue puts a recording back into the queue where it was.
func (q *Queue) requeue(ctx context.Context, job store.Job, countAttempt bool) {
	save, stop := saving(ctx)
	defer stop()
	if err := q.store.Requeue(save, job.ID, countAttempt); err != nil {
		slog.Error("the recording could not be put back into the queue",
			"recording", job.ID, "error", err)
		return
	}
	q.changed()
}

// fail marks a recording as failed. Its recording stays on the server,
// because a failed job has no transcript to stand in for it (spec §5.5).
// The reason is the kind of the failure and its detail, if it has one.
func (q *Queue) fail(ctx context.Context, job store.Job, kind, detail string) {
	reason := kind
	if detail != "" {
		reason += ": " + detail
	}
	save, stop := saving(ctx)
	defer stop()
	if err := q.store.Fail(save, job.ID, reason); err != nil {
		slog.Error("the recording could not be marked as failed",
			"recording", job.ID, "error", err)
		return
	}
	q.changed()
}

// canceled marks a recording as canceled and deletes its recording with it
// (spec §5.2).
func (q *Queue) canceled(ctx context.Context, job store.Job) {
	save, stop := saving(ctx)
	defer stop()
	if err := q.store.MarkCanceled(save, job.ID); err != nil {
		slog.Error("the recording could not be marked as canceled",
			"recording", job.ID, "error", err)
		return
	}
	remove(job.UploadPath)
	q.changed()
}

// saving is the context of the writes that have to happen even when the
// service is stopping: a recording that was running when the service stopped
// goes back into the queue (spec §5.2). The writes of a job that ends are
// the ones that must not be lost, and the context of the service is gone by
// then.
func saving(ctx context.Context) (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.WithoutCancel(ctx), saveTimeout)
}
