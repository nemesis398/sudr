// SPDX-License-Identifier: AGPL-3.0-or-later

package mediatest

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

// A machine with ffmpeg but without ffprobe skips the test that wants a
// format, as Files does: the file could be made, but not read.
func TestFormatSkipsWithoutFFprobe(t *testing.T) {
	ffmpeg, err := exec.LookPath("ffmpeg")
	if err != nil {
		t.Skip("ffmpeg is not installed")
	}
	dir := t.TempDir()
	if err := os.Symlink(ffmpeg, filepath.Join(dir, "ffmpeg")); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir)

	var sub *testing.T
	t.Run("wav", func(t *testing.T) {
		sub = t
		Format(t, "wav")
	})
	if !sub.Skipped() {
		t.Error("Format went on without ffprobe")
	}
}
