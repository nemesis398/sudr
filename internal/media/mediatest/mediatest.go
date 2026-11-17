// SPDX-License-Identifier: AGPL-3.0-or-later

// Package mediatest makes the media files the tests need: a tone, the same
// tone under another name, a video with a sound track, a video without one,
// a file that is not media at all and a tone in each of the formats people
// send.
//
// The files are made with ffmpeg and read with ffprobe, so a machine without
// one of the two skips the test that wants them instead of failing it.
package mediatest

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// Set holds the paths of the files that Files made.
type Set struct {
	Tone, ToneMP4, Video, Silent, Fake string
}

// Files makes the media files in a directory of the test's own and gives
// their paths back.
//
// Tone is a two second tone, ToneMP4 is the same file under the name of a
// video, so that a test can see that the content decides what a file is.
// Video is a two second video with a sound track and Silent is the same
// video without one. Fake is a text file with the name of a sound file.
func Files(t *testing.T) Set {
	t.Helper()
	if _, err := exec.LookPath("ffmpeg"); err != nil {
		t.Skip("ffmpeg is not installed")
	}
	if _, err := exec.LookPath("ffprobe"); err != nil {
		t.Skip("ffprobe is not installed")
	}
	dir := t.TempDir()
	s := Set{
		Tone:    filepath.Join(dir, "tone.wav"),
		ToneMP4: filepath.Join(dir, "tone.mp4"),
		Video:   filepath.Join(dir, "video.mkv"),
		Silent:  filepath.Join(dir, "silent.mkv"),
		Fake:    filepath.Join(dir, "fake.m4a"),
	}
	run(t, "ffmpeg", "-nostdin", "-hide_banner", "-loglevel", "error", "-y",
		"-f", "lavfi", "-i", "sine=frequency=440:duration=2", s.Tone)
	copyFile(t, s.Tone, s.ToneMP4)
	run(t, "ffmpeg", "-nostdin", "-hide_banner", "-loglevel", "error", "-y",
		"-f", "lavfi", "-i", "testsrc=duration=2:size=64x64",
		"-f", "lavfi", "-i", "sine=duration=2",
		"-c:v", "ffv1", "-c:a", "flac", s.Video)
	run(t, "ffmpeg", "-nostdin", "-hide_banner", "-loglevel", "error", "-y",
		"-f", "lavfi", "-i", "testsrc=duration=2:size=64x64",
		"-f", "lavfi", "-i", "sine=duration=2",
		"-c:v", "ffv1", "-an", s.Silent)
	if err := os.WriteFile(s.Fake, []byte("this is not a sound file\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return s
}

// codecs names the encoder and the sample rate that Format uses for each
// extension. The container follows from the extension.
var codecs = map[string]struct{ encoder, rate string }{
	"m4a":  {"aac", "16000"},
	"mov":  {"aac", "16000"},
	"mp4":  {"aac", "16000"},
	"ogg":  {"libvorbis", "16000"},
	"opus": {"libopus", "16000"},
	"webm": {"libopus", "16000"},
	"amr":  {"libopencore_amrnb", "8000"},
	"wav":  {"pcm_s16le", "16000"},
	"mp3":  {"libmp3lame", "16000"},
	"flac": {"flac", "16000"},
}

// Format makes a two second tone in the container that goes with an
// extension, such as m4a or webm, and gives its path. A machine without
// ffmpeg or ffprobe, or whose ffmpeg has no encoder for the format, skips the
// test instead of failing it.
func Format(t *testing.T, ext string) string {
	t.Helper()
	c, ok := codecs[ext]
	if !ok {
		t.Fatalf("mediatest has no recipe for .%s", ext)
	}
	if _, err := exec.LookPath("ffmpeg"); err != nil {
		t.Skip("ffmpeg is not installed")
	}
	if _, err := exec.LookPath("ffprobe"); err != nil {
		t.Skip("ffprobe is not installed")
	}
	encoders, err := exec.Command("ffmpeg", "-hide_banner", "-encoders").Output()
	if err != nil {
		t.Fatalf("ffmpeg -encoders: %v", err)
	}
	if !strings.Contains(string(encoders), " "+c.encoder+" ") {
		t.Skipf("ffmpeg has no %s encoder, which .%s needs", c.encoder, ext)
	}
	path := filepath.Join(t.TempDir(), "tone."+ext)
	run(t, "ffmpeg", "-nostdin", "-hide_banner", "-loglevel", "error", "-y",
		"-f", "lavfi", "-i", "sine=frequency=440:duration=2",
		"-ac", "1", "-ar", c.rate, "-c:a", c.encoder, path)
	return path
}

// run calls a program and fails the test when it says no.
func run(t *testing.T, name string, args ...string) {
	t.Helper()
	if out, err := exec.Command(name, args...).CombinedOutput(); err != nil {
		t.Fatalf("%s: %v\n%s", name, err, out)
	}
}

// copyFile puts one file under another name.
func copyFile(t *testing.T, from, to string) {
	t.Helper()
	data, err := os.ReadFile(from)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(to, data, 0o600); err != nil {
		t.Fatal(err)
	}
}
