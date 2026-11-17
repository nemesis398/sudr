// SPDX-License-Identifier: AGPL-3.0-or-later

package web

import (
	"bytes"
	"context"
	"fmt"
	"html/template"
	"log/slog"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/nemesis398/sudr/internal/media"
	"github.com/nemesis398/sudr/internal/queue"
	"github.com/nemesis398/sudr/internal/store"
)

const (
	counterText    = "%d queued · %d running"
	householdText  = "%s · %d in the queue"
	engineOKText   = "the engine answers · %d of %s busy"
	engineDownText = "the engine at %s does not answer: %s · trying again at %s"
)

// count words a number with its noun: the singular for one, and the plural
// for every other number, zero included.
func count(n int, one, many string) string {
	if n == 1 {
		return fmt.Sprintf("%d %s", n, one)
	}
	return fmt.Sprintf("%d %s", n, many)
}

// queueCountOf is the count in the heading of the queue.
func queueCountOf(n int) string {
	return count(n, "job", "jobs")
}

// recentLimit is how many of the last transcripts the overview shows.
const recentLimit = 20

// needGlyph marks the recordings that want the reader.
const needGlyph = "⚠"

// view is what the pieces of the page draw.
type view struct {
	// Queue is the queue of the reader.
	Queue []queueRow
	// Others is the household: every account and how many recordings it
	// has waiting.
	Others []string
	// QueueCount is how many recordings the queue holds.
	QueueCount string
	// Counter says how many recordings wait and how many are at the engine.
	Counter string
	// Recent are the last transcripts.
	Recent []recentRow
	// Need counts the recordings that want the reader, and NeedHref is
	// the first of them.
	Need     string
	NeedHref string
	// Foot says what the engines do, and FootBad that one of them does not
	// answer, which the footer shows in red.
	Foot    string
	FootBad bool
	// Message is what the queue says above itself, after a write that did
	// not work.
	Message string
	// Languages are the choices of the upload.
	Languages []language
}

// queueRow is one recording of the queue.
type queueRow struct {
	ID     int64
	Name   string
	State  string
	Length string
	When   string
	// StateClass is the colour the state carries, if it carries one.
	StateClass string
	// Paused and Running say which buttons the row offers.
	Paused  bool
	Running bool
}

// recentRow is one finished recording.
type recentRow struct {
	ID       int64
	Name     string
	State    string
	Length   string
	Language string
	Words    int
	When     string
	// StateClass is the colour the state carries, if it carries one.
	StateClass string
	// Owner names the person a shared recording belongs to.
	Owner string
}

// stateClass is the colour a state carries: a recording that
// could not be transcribed is red, one that was stopped is grey and one that
// waits for a person is peach. A state is a word in the row and, where it
// applies, a colour: never a colour alone.
//
// The empty string is the class of a state that carries no colour.
func stateClass(state string) string {
	switch state {
	case store.StateFailed:
		return "bad"
	case store.StateCanceled:
		return "away"
	case store.StatePaused:
		return "need"
	}
	return ""
}

// language is one choice of the upload.
type language struct {
	Value    string
	Label    string
	Selected bool
}

// langAuto is the language of the engine that is to hear everything.
const langAuto = "auto"

// languages are the choices of the upload: the language of the recording
// or the one the engine is to hear. The upload refuses every
// other language, so the list is the one place that says which there are.
var languages = []language{
	{Value: langAuto, Label: langAuto, Selected: true},
	{Value: "de", Label: "german"},
	{Value: "en", Label: "english"},
}

// knownLanguage tells whether the engine is to hear a language of the list.
func knownLanguage(code string) bool {
	for _, l := range languages {
		if l.Value == code {
			return true
		}
	}
	return false
}

// viewOf draws what the overview and the bar show.
func (s *Server) viewOf(ctx context.Context, viewer string) view {
	now := time.Now()
	v := view{
		Languages: languages,
		// The counts of an empty queue, so that the page says something
		// even when the store could not be read.
		QueueCount: queueCountOf(0),
		Counter:    fmt.Sprintf(counterText, 0, 0),
	}
	v.Foot, v.FootBad = s.foot()

	// The queue of the reader.
	queue, err := s.deps.Store.Queue(ctx, viewer)
	if err != nil {
		slog.Error("read queue", "error", err)
		return v
	}
	waiting, running := 0, 0
	for _, j := range queue {
		v.Queue = append(v.Queue, queueRow{
			ID:         j.ID,
			Name:       j.Name,
			State:      j.State,
			Length:     length(j.AudioSeconds),
			When:       when(j.CreatedAt, now),
			StateClass: stateClass(j.State),
			Paused:     j.State == store.StatePaused,
			Running:    j.State == store.StateRunning,
		})
		if j.State == store.StateRunning {
			running++
			continue
		}
		waiting++
	}
	v.QueueCount = queueCountOf(len(v.Queue))
	v.Counter = fmt.Sprintf(counterText, waiting, running)

	// The last transcripts: the ones of the reader, and the ones that
	// others shared.
	recent, err := s.deps.Store.Recent(ctx, viewer, recentLimit)
	if err != nil {
		slog.Error("list latest transcripts", "error", err)
		return v
	}
	for _, l := range recent {
		row := recentRow{
			ID:         l.Job.ID,
			Name:       l.Job.Name,
			State:      l.Job.State,
			Length:     length(durationOf(l.Transcript, l.Job)),
			Language:   l.Transcript.Language,
			Words:      l.Transcript.Words,
			When:       when(l.Job.FinishedAt, now),
			StateClass: stateClass(l.Job.State),
		}
		row.Owner = ownerOf(l.Job.Owner, viewer)
		v.Recent = append(v.Recent, row)
	}

	// The household: every account, with how many recordings each has
	// waiting. An account without a recording is in it too.
	accounts, err := s.deps.Store.ListAccounts(ctx)
	if err != nil {
		slog.Error("read accounts", "error", err)
		return v
	}
	counts, err := s.deps.Store.WaitingByOwner(ctx)
	if err != nil {
		slog.Error("read all queues", "error", err)
		return v
	}
	for _, a := range accounts {
		v.Others = append(v.Others, fmt.Sprintf(householdText, a.DisplayName, counts[a.Username]))
	}

	// The recordings that want the reader.
	v.Need, v.NeedHref = s.needOf(ctx, viewer)
	return v
}

// barOf draws what the bar and the footer show on a page that has no queue:
// the counter of the recordings that want the reader and what the engines do.
//
// The transcript page shows neither the queue nor the last transcripts, so
// it does not read them.
func (s *Server) barOf(ctx context.Context, viewer string) view {
	var v view
	v.Foot, v.FootBad = s.foot()
	v.Need, v.NeedHref = s.needOf(ctx, viewer)
	return v
}

// needOf is the counter in the bar: how many recordings want the reader and
// the first of them. Nothing is shown when there are none.
func (s *Server) needOf(ctx context.Context, viewer string) (string, string) {
	count, first, err := s.deps.Store.Attention(ctx, viewer)
	if err != nil {
		slog.Error("list recordings that need attention", "error", err)
		return "", ""
	}
	if count == 0 {
		return "", ""
	}
	return needGlyph + " " + strconv.Itoa(count), "/transcript/" + strconv.FormatInt(first, 10)
}

// durationOf is how long a recording is: the length of its transcript, and
// the length of the recording itself when the transcript has none.
func durationOf(row store.TranscriptRow, job store.Job) float64 {
	if row.Duration == 0 {
		return job.AudioSeconds
	}
	return row.Duration
}

// ownerOf is the name of the owner of a recording, when it is not the
// reader's: the reader knows their own name.
func ownerOf(owner, viewer string) string {
	if owner == viewer {
		return ""
	}
	return owner
}

// The pieces of the page that the event stream sends. The queue and the
// last transcripts are on the overview; the counter and the footer are on
// every page.
var (
	overviewPieces    = []string{"queue", "recent", "need", "foot"}
	transcriptsPieces = []string{"transcripts", "need", "foot"}
	barPieces         = []string{"need", "foot"}
)

// piecesOf are the pieces of a page. The overview has its queue and its last
// transcripts, the transcripts page has its list, and the other pages only
// the counter and the footer.
func piecesOf(page string) []string {
	switch page {
	case "overview":
		return overviewPieces
	case "transcripts":
		return transcriptsPieces
	default:
		return barPieces
	}
}

// fragments draws the pieces of a page for the event stream. The hub calls
// it for every subscriber.
//
// The query comes with it: the list of the transcripts page is the hits of
// the search, and the hits depend on what was searched for, so the list is
// a piece like every other and the stream can push it.
func (s *Server) fragments(viewer, page, q string) map[string]string {
	ctx := context.Background()
	out := map[string]string{}
	var v view
	if page == "overview" {
		v = s.viewOf(ctx, viewer)
	} else {
		// The pages without a queue show the counter and the footer only.
		v = s.barOf(ctx, viewer)
	}
	for _, name := range piecesOf(page) {
		if name == "transcripts" {
			out[name] = string(drawPiece(s.tpl, "transcripts", s.transcriptsOf(ctx, viewer, q)))
			continue
		}
		out[name] = string(s.piece(name, v))
	}
	return out
}

// piece draws one piece of the page.
func (s *Server) piece(name string, v view) []byte {
	return drawPiece(s.tpl, name, v)
}

// drawPiece draws one piece of the page with the data it needs.
//
// The data is typed, so that a piece that is drawn with the wrong view does
// not go unnoticed.
func drawPiece[T any](tpl *template.Template, name string, data T) []byte {
	var buf bytes.Buffer
	if err := tpl.ExecuteTemplate(&buf, name, data); err != nil {
		slog.Error("draw page piece", "piece", name, "error", err)
		return nil
	}
	return buf.Bytes()
}

// foot says what the engines do, and whether one of them does not answer.
func (s *Server) foot() (string, bool) {
	return footText(s.deps.Queue.Status(), time.Now())
}

// footText is the sentence of the footer: what the engines answer, or which
// one does not answer and when it is tried again. The second value is true
// in that case: an engine that does not answer is an error.
func footText(status []queue.InstanceStatus, now time.Time) (string, bool) {
	busy := busyOf(status)
	for _, in := range status {
		if in.DownUntil.IsZero() {
			continue
		}
		return fmt.Sprintf(engineDownText, instanceName(in.Base), in.LastError,
			in.DownUntil.In(now.Location()).Format("15:04")), true
	}
	return fmt.Sprintf(engineOKText, busy, count(len(status), "worker", "workers")), false
}

// busyOf counts the engines that hold a recording.
func busyOf(status []queue.InstanceStatus) int {
	busy := 0
	for _, in := range status {
		if in.Busy {
			busy++
		}
	}
	return busy
}

// instanceName is how the footer names an engine: the port it listens on,
// or the host when it has none.
func instanceName(base string) string {
	u, err := url.Parse(base)
	if err != nil || u.Host == "" {
		return base
	}
	if port := u.Port(); port != "" {
		return port
	}
	return u.Hostname()
}

// length is the length of a recording the way the rows show it: seconds
// below a minute, minutes with one decimal below an hour and a half, and
// hours above that.
//
// The minutes carry one decimal and no ".0" at the end: 42 minutes are 42
// minutes and not 42.0.
func length(seconds float64) string {
	switch {
	case seconds < 60:
		return strconv.Itoa(int(seconds)) + " s"
	case seconds < 5400:
		minutes := strconv.FormatFloat(seconds/60, 'f', 1, 64)
		return strings.TrimSuffix(minutes, ".0") + " min"
	default:
		return media.Hours(seconds)
	}
}

// when is the time of day for today and the weekday and the date before
// that.
func when(t, now time.Time) string {
	if t.IsZero() {
		return "·"
	}
	t = t.In(now.Location())
	if t.YearDay() == now.YearDay() && t.Year() == now.Year() {
		return t.Format("15:04")
	}
	return t.Format("Mon 02 Jan 15:04")
}
