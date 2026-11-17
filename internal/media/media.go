// SPDX-License-Identifier: AGPL-3.0-or-later

// Package media reads an upload and turns it into what the engine wants
// (spec §5.3): ffprobe says what the file is and how long it is, and ffmpeg
// leaves 16 kHz mono FLAC behind.
//
// The content decides what a file is and not its name, so a phone video
// named .mp3 and a tone named .mp4 are both read for what they are.
package media

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

// MaxSeconds is the longest recording the engine was sized for: three hours
// (spec §5.3).
const MaxSeconds = 10800

// probeTimeout is how long ffprobe may take on one file. A file that hangs
// ffprobe is a file the service does not wait for.
const probeTimeout = 30 * time.Second

// ErrNotMedia is a file ffprobe cannot read: not an audio or a video file.
var ErrNotMedia = errors.New("ffprobe cannot read the file")

// ErrNoSound is a file without a sound track.
var ErrNoSound = errors.New("no sound track")

// demuxers are the container formats ffprobe and ffmpeg may open. Without
// the list they sniff the content and also open playlists such as HLS, which
// name other files, so that an upload could make them read a local file that
// belongs to somebody else. Every container that phones, messengers and
// browsers send is named here: mov covers m4a and mp4, matroska covers webm
// and ogg covers opus.
var demuxers = "mov,matroska,wav,flac,mp3,ogg,aac,aiff,caf,asf,amr,avi,w64"

// Info is what ffprobe says about a file: how long it is and whether it
// carries a sound track.
type Info struct {
	Seconds  float64
	HasAudio bool
}

// Probe reads a file and says what it is.
//
// ffprobe gives the length of the file and the kind of every stream in it.
// A file it cannot read, a file whose output cannot be read and a file
// without a length are all ErrNotMedia: none of them is a recording. A file
// without a sound track is ErrNoSound, and its length is given all the same,
// so that the caller can say which of the two limits it broke.
//
// The probe may take thirty seconds; the caller's context decides sooner. A
// probe that ran out of time or was canceled is not ErrNotMedia: the file may
// be perfectly good, and the caller has to tell the two apart.
func Probe(ctx context.Context, path string) (Info, error) {
	ctx, cancel := context.WithTimeout(ctx, probeTimeout)
	defer cancel()

	out, err := exec.CommandContext(ctx, "ffprobe", "-v", "error",
		"-format_whitelist", demuxers,
		"-show_entries", "format=duration:stream=codec_type", "-of", "json", path).Output()
	if err != nil {
		// The context comes first: a probe that ran out of time or was
		// canceled says nothing about the file.
		if cerr := ctx.Err(); cerr != nil {
			return Info{}, fmt.Errorf("ffprobe did not finish: %w", cerr)
		}
		if errors.Is(err, exec.ErrNotFound) {
			return Info{}, fmt.Errorf("ffprobe is not installed: %w", err)
		}
		return Info{}, ErrNotMedia
	}
	var p struct {
		Streams []struct {
			CodecType string `json:"codec_type"`
		} `json:"streams"`
		Format struct {
			Duration string `json:"duration"`
		} `json:"format"`
	}
	if err := json.Unmarshal(out, &p); err != nil {
		return Info{}, ErrNotMedia
	}
	seconds, err := strconv.ParseFloat(p.Format.Duration, 64)
	if err != nil {
		return Info{}, ErrNotMedia
	}
	info := Info{Seconds: seconds}
	for _, s := range p.Streams {
		if s.CodecType == "audio" {
			info.HasAudio = true
			break
		}
	}
	if !info.HasAudio {
		return info, ErrNoSound
	}
	return info, nil
}

// ToFLAC writes the sound of in to out as 16 kHz mono FLAC, the format the
// engine takes (spec §5.3). The caller's context decides how long ffmpeg may
// take; the worker gives it thirty minutes.
//
// When ffmpeg says no, the output file is deleted and the error carries the
// last line ffmpeg complained about, at most 200 bytes: a half written file
// is worse than none, and the reason has to fit in a sentence.
//
// The context is looked at first. A conversion that was canceled or that ran
// out of time is told apart from a file ffmpeg cannot read, so that the
// worker can tell a cancel from a failure.
func ToFLAC(ctx context.Context, in, out string) error {
	cmd := exec.CommandContext(ctx, "ffmpeg",
		"-nostdin", "-hide_banner", "-loglevel", "error", "-y",
		"-format_whitelist", demuxers,
		"-i", in, "-vn", "-ac", "1", "-ar", "16000", "-c:a", "flac", out)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	err := cmd.Run()
	if err == nil {
		return nil
	}
	// Nothing half written is left behind. The error of the removal is
	// kept, so that a file that stays behind is never silent.
	var errs []error
	if rmErr := os.Remove(out); rmErr != nil && !errors.Is(rmErr, os.ErrNotExist) {
		errs = append(errs, rmErr)
	}
	line := lastLine(stderr.String())
	// The context comes first: a conversion that was canceled or that ran
	// out of time is told apart from a file ffmpeg cannot read, so that
	// the worker can tell a cancel from a failure.
	if cerr := ctx.Err(); cerr != nil {
		if line == "" {
			line = "ffmpeg did not finish"
		}
		return &flacError{line: line, errs: append([]error{cerr, err}, errs...)}
	}
	if line == "" {
		line = err.Error()
	}
	return &flacError{line: line, errs: append([]error{err}, errs...)}
}

// flacError is what went wrong while the sound was taken out: the last line
// ffmpeg complained about is the message, so that it fits in a sentence, and
// the errors behind it are there to be matched.
type flacError struct {
	line string
	errs []error
}

// Error gives the line ffmpeg complained about.
func (e *flacError) Error() string { return e.line }

// Unwrap gives the errors behind the line: the context's error when the
// context ended, the error of the command and the error of the removal.
func (e *flacError) Unwrap() []error { return e.errs }

// lastLine gives the last line of what ffmpeg complained about, at most 200
// bytes and cut at a rune boundary, so that a name with an umlaut in it
// stays readable.
func lastLine(text string) string {
	lines := strings.Split(text, "\n")
	for i := len(lines) - 1; i >= 0; i-- {
		line := strings.TrimSpace(lines[i])
		if line == "" {
			continue
		}
		if len(line) > 200 {
			n := 200
			for n > 0 && !utf8.RuneStart(line[n]) {
				n--
			}
			line = line[:n]
		}
		return line
	}
	return ""
}

// pathPart gives the part of a name behind the last path separator, so that
// the name is safe as a file name.
//
// A separator that falls inside a tag is no separator: the separator before
// it is tried then, and the name is kept whole when every separator falls
// inside a tag.
func pathPart(name string) string {
	for i := strings.LastIndexAny(name, `/\`); i >= 0; i = strings.LastIndexAny(name[:i], `/\`) {
		if !splitsTag(name[:i], name[i+1:]) {
			return name[i+1:]
		}
	}
	return name
}

// splitsTag says whether the cut between the two halves of a name falls
// inside a tag: the first half opens a tag that the second half closes.
func splitsTag(before, after string) bool {
	return strings.Contains(before, "<") &&
		!strings.Contains(after, "<") &&
		strings.Contains(after, ">")
}

// CleanName gives the name to show for an upload: the last part of the
// path, without control characters, at most 200 characters long, and
// "recording" when nothing is left (spec §5.3).
//
// A path is stripped, so that the name is safe as a file name. A cut that
// would fall inside a tag is not made: a name that carries markup, such as
// "<script>alert(1)</script>.m4a", is a name and not a way to a file, and
// half a tag would be left behind.
//
// The name is not escaped here: the template shows it, and the template is
// the only place that escapes.
func CleanName(name string) string {
	name = pathPart(name)
	var b strings.Builder
	kept := 0
	for _, r := range name {
		if unicode.IsControl(r) {
			continue
		}
		if kept == 200 {
			break
		}
		b.WriteRune(r)
		kept++
	}
	clean := b.String()
	if clean == "" || clean == "." || clean == ".." {
		return "recording"
	}
	return clean
}

// Ext gives the extension for the file an upload is stored as: the last
// part behind the dot, in lower case, when it looks like an extension at
// all. Anything else is "bin", because the content decides what the file is
// and the extension only names it.
func Ext(name string) string {
	i := strings.LastIndex(name, ".")
	if i < 0 {
		return "bin"
	}
	ext := strings.ToLower(name[i+1:])
	if ext == "" || utf8.RuneCountInString(ext) > 4 {
		return "bin"
	}
	for _, r := range ext {
		if (r < 'a' || r > 'z') && (r < '0' || r > '9') {
			return "bin"
		}
	}
	return ext
}

// Hours gives the length of a recording the way the queue shows it: hours
// with one decimal, and one hour when there is one.
//
// The number never claims an hour the recording does not have: 57 minutes
// round to one hour, and they are 0.9 hours and not one hour.
func Hours(seconds float64) string {
	hours := oneDecimal(seconds / 3600)
	if hours != "1" {
		return hours + " hours"
	}
	if seconds < 3600 {
		return "0.9 hours"
	}
	return "1 hour"
}

// Size gives the size of a file the way a file manager shows it: 2^20 bytes
// are a megabyte and 2^30 are a gigabyte, with one decimal.
func Size(bytes int64) string {
	switch {
	case bytes < 1<<10:
		return strconv.FormatInt(bytes, 10) + " bytes"
	case bytes < 1<<20:
		return oneDecimal(float64(bytes)/(1<<10)) + " KB"
	case bytes < 1<<30:
		return oneDecimal(float64(bytes)/(1<<20)) + " MB"
	default:
		return oneDecimal(float64(bytes)/(1<<30)) + " GB"
	}
}

// oneDecimal gives a number with one decimal, without a trailing ".0". It
// is the one place that decides how a number looks, so that the length of a
// recording and the size of a file are written the same way.
func oneDecimal(v float64) string {
	return strings.TrimSuffix(strconv.FormatFloat(v, 'f', 1, 64), ".0")
}
