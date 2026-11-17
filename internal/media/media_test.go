// SPDX-License-Identifier: AGPL-3.0-or-later

package media

import (
	"context"
	"encoding/json"
	"errors"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/nemesis398/sudr/internal/media/mediatest"
)

// The tone is two seconds long and has a sound track, and the video with a
// sound track is read as one.
func TestProbe(t *testing.T) {
	files := mediatest.Files(t)
	info, err := Probe(context.Background(), files.Tone)
	if err != nil {
		t.Fatalf("probe the tone: %v", err)
	}
	if math.Abs(info.Seconds-2) > 0.05 {
		t.Errorf("the tone is %v seconds, want 2", info.Seconds)
	}
	if !info.HasAudio {
		t.Error("the tone has no sound track")
	}
	video, err := Probe(context.Background(), files.Video)
	if err != nil {
		t.Fatalf("probe the video: %v", err)
	}
	if !video.HasAudio {
		t.Error("the video has no sound track")
	}
}

// The content decides what a file is and not its name: a tone called .mp4
// goes through, and a text file called .m4a does not.
func TestProbeTrustsContentNotExtension(t *testing.T) {
	files := mediatest.Files(t)
	info, err := Probe(context.Background(), files.ToneMP4)
	if err != nil {
		t.Fatalf("probe the tone named .mp4: %v", err)
	}
	if !info.HasAudio {
		t.Error("the tone named .mp4 has no sound track")
	}
	if _, err := Probe(context.Background(), files.Fake); !errors.Is(err, ErrNotMedia) {
		t.Errorf("probe the text file: %v, want %v", err, ErrNotMedia)
	}
}

// A video without a sound track is not a recording.
func TestProbeNoSound(t *testing.T) {
	files := mediatest.Files(t)
	if _, err := Probe(context.Background(), files.Silent); !errors.Is(err, ErrNoSound) {
		t.Errorf("probe the silent video: %v, want %v", err, ErrNoSound)
	}
}

// A probe that was canceled is not a file that cannot be read: the two are
// told apart, so that the caller does not tell a person that their recording
// is no media when it was never looked at.
func TestProbeTellsACancelFromABadFile(t *testing.T) {
	files := mediatest.Files(t)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err := Probe(ctx, files.Fake)
	if !errors.Is(err, context.Canceled) {
		t.Errorf("probe with a canceled context: %v, want %v", err, context.Canceled)
	}
	if errors.Is(err, ErrNotMedia) {
		t.Error("a canceled probe was answered with ErrNotMedia")
	}
}

// The sound that goes to the engine is 16 kHz mono FLAC, and a file that is
// not media leaves nothing behind.
func TestToFLAC(t *testing.T) {
	files := mediatest.Files(t)
	out := filepath.Join(t.TempDir(), "out.flac")
	if err := ToFLAC(context.Background(), files.Video, out); err != nil {
		t.Fatalf("to flac: %v", err)
	}
	codec, rate, channels := stream(t, out)
	if codec != "flac" {
		t.Errorf("the codec is %q, want %q", codec, "flac")
	}
	if rate != "16000" {
		t.Errorf("the sample rate is %q, want %q", rate, "16000")
	}
	if channels != 1 {
		t.Errorf("there are %d channels, want 1", channels)
	}
	if err := ToFLAC(context.Background(), files.Fake, out); err == nil {
		t.Error("to flac of a text file: no error")
	}
	if _, err := os.Stat(out); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the output file is still there: %v", err)
	}
}

// A conversion that was canceled is not a file that cannot be read: the
// worker has to tell a cancel from a failure, or it keeps a recording that
// the person canceled.
func TestToFLACTellsACancelFromAFailure(t *testing.T) {
	files := mediatest.Files(t)
	out := filepath.Join(t.TempDir(), "out.flac")
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	err := ToFLAC(ctx, files.Video, out)
	if !errors.Is(err, context.Canceled) {
		t.Errorf("to flac with a canceled context: %v, want %v", err, context.Canceled)
	}
}

// The name that is shown is the last part of the path, without control
// characters, at most 200 characters long, and never empty.
func TestCleanName(t *testing.T) {
	long := strings.Repeat("ä", 300)
	for _, tc := range []struct{ name, want string }{
		{"../../etc/passwd", "passwd"},
		{`C:\Users\x\Interview.M4A`, "Interview.M4A"},
		{"a\x00b\nc.m4a", "abc.m4a"},
		{long, strings.Repeat("ä", 200)},
		{"", "recording"},
		{".", "recording"},
		{"..", "recording"},
		{"<script>alert(1)</script>.m4a", "<script>alert(1)</script>.m4a"},
		{"<a>/b.m4a", "b.m4a"},
		{"a<b>/c.m4a", "c.m4a"},
		{"dir/<script>x</script>.m4a", "<script>x</script>.m4a"},
		{"<script>alert(1)</script>/etc/passwd", "passwd"},
	} {
		if got := CleanName(tc.name); got != tc.want {
			t.Errorf("clean %q: %q, want %q", tc.name, got, tc.want)
		}
	}
}

// The extension is the last part behind the dot, when it looks like one.
func TestExt(t *testing.T) {
	for _, tc := range []struct{ name, want string }{
		{"Interview.M4A", "m4a"},
		{"x", "bin"},
		{"x.tar.gz", "gz"},
		{"x.verylongext", "bin"},
		{"x.m 4a", "bin"},
	} {
		if got := Ext(tc.name); got != tc.want {
			t.Errorf("the extension of %q: %q, want %q", tc.name, got, tc.want)
		}
	}
}

// The length of a recording is shown in hours, with one decimal.
func TestHours(t *testing.T) {
	for _, tc := range []struct {
		seconds float64
		want    string
	}{
		{14400, "4 hours"},
		{11160, "3.1 hours"},
		{3600, "1 hour"},
		{3540, "0.9 hours"},
	} {
		if got := Hours(tc.seconds); got != tc.want {
			t.Errorf("the length of %v seconds: %q, want %q", tc.seconds, got, tc.want)
		}
	}
}

// The size of a file is shown the way a file manager shows it: 2^20 bytes
// are a megabyte and 2^30 are a gigabyte.
func TestSize(t *testing.T) {
	for _, tc := range []struct {
		bytes int64
		want  string
	}{
		{4939212390, "4.6 GB"},
		{4294967296, "4 GB"},
		{2097352, "2 MB"},
	} {
		if got := Size(tc.bytes); got != tc.want {
			t.Errorf("the size of %d bytes: %q, want %q", tc.bytes, got, tc.want)
		}
	}
}

// stream asks ffprobe for the codec, the sample rate and the number of
// channels of the sound of a file.
func stream(t *testing.T, path string) (codec, rate string, channels int) {
	t.Helper()
	out, err := exec.Command("ffprobe", "-v", "error", "-select_streams", "a:0",
		"-show_entries", "stream=codec_name,sample_rate,channels", "-of", "json", path).Output()
	if err != nil {
		t.Fatalf("ffprobe %s: %v", path, err)
	}
	var p struct {
		Streams []struct {
			CodecName  string `json:"codec_name"`
			SampleRate string `json:"sample_rate"`
			Channels   int    `json:"channels"`
		} `json:"streams"`
	}
	if err := json.Unmarshal(out, &p); err != nil {
		t.Fatalf("ffprobe %s: %v", path, err)
	}
	if len(p.Streams) == 0 {
		t.Fatalf("ffprobe %s: no sound track", path)
	}
	return p.Streams[0].CodecName, p.Streams[0].SampleRate, p.Streams[0].Channels
}

// A playlist is no recording. HLS playlists name other files, and ffmpeg
// would read a local one that belongs to somebody else and put its sound into
// the transcript of the person who uploaded the playlist. Neither command
// may follow it, even when ToFLAC is called without Probe in front.
func TestAPlaylistIsNotMedia(t *testing.T) {
	flac := mediatest.Format(t, "flac")
	playlist := filepath.Join(t.TempDir(), "list.m3u8")
	body := "#EXTM3U\n#EXT-X-VERSION:3\n#EXT-X-TARGETDURATION:2\n#EXTINF:2.0,\n" +
		flac + "\n#EXT-X-ENDLIST\n"
	if err := os.WriteFile(playlist, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Probe(context.Background(), playlist); !errors.Is(err, ErrNotMedia) {
		t.Errorf("probe the playlist: %v, want %v", err, ErrNotMedia)
	}
	out := filepath.Join(t.TempDir(), "out.flac")
	if err := ToFLAC(context.Background(), playlist, out); err == nil {
		t.Error("ToFLAC converted the playlist")
	}
	if _, err := os.Stat(out); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the playlist left an output file behind: %v", err)
	}
}

// The formats that phones, messengers and browsers send all get through the
// list of containers, and each one converts.
func TestTheFormatsPeopleSend(t *testing.T) {
	for _, ext := range []string{"m4a", "mov", "mp4", "ogg", "opus", "webm", "amr", "wav", "mp3", "flac"} {
		t.Run(ext, func(t *testing.T) {
			path := mediatest.Format(t, ext)
			info, err := Probe(context.Background(), path)
			if err != nil {
				t.Fatalf("probe: %v", err)
			}
			if info.Seconds <= 0 {
				t.Errorf("the file is %v seconds long, want more than 0", info.Seconds)
			}
			out := filepath.Join(t.TempDir(), "out.flac")
			if err := ToFLAC(context.Background(), path, out); err != nil {
				t.Fatalf("convert: %v", err)
			}
			if st, err := os.Stat(out); err != nil || st.Size() == 0 {
				t.Errorf("no converted file: %v", err)
			}
		})
	}
}
