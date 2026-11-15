// SPDX-License-Identifier: AGPL-3.0-or-later

package web

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"
)

// A secret is made once and kept: the second call gives the same bytes, so a
// page that was open while the service started again still works.
func TestSecretIsCreatedOnce(t *testing.T) {
	path := filepath.Join(t.TempDir(), "token")
	first, err := LoadOrCreateSecret(path, 32)
	if err != nil {
		t.Fatalf("LoadOrCreateSecret: %v", err)
	}
	if len(first) != 32 {
		t.Errorf("the secret is %d bytes, want 32", len(first))
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if got := info.Mode().Perm(); got != 0o600 {
		t.Errorf("the file has mode %04o, want 0600", got)
	}
	second, err := LoadOrCreateSecret(path, 32)
	if err != nil {
		t.Fatalf("LoadOrCreateSecret: %v", err)
	}
	if !bytes.Equal(first, second) {
		t.Error("the second call gave other bytes")
	}
}

// Two secrets are not the same.
func TestSecretsDiffer(t *testing.T) {
	dir := t.TempDir()
	first, err := LoadOrCreateSecret(filepath.Join(dir, "one"), 32)
	if err != nil {
		t.Fatal(err)
	}
	second, err := LoadOrCreateSecret(filepath.Join(dir, "two"), 32)
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Equal(first, second) {
		t.Error("two secrets are equal")
	}
}

// A secret that is there has to be the one that was made: a file of another
// length is a half-written one, and a file that others may read is no secret.
func TestSecretRefusesWhatItCannotTrust(t *testing.T) {
	for _, tc := range []struct {
		name string
		body []byte
		mode os.FileMode
	}{
		{"a file of another length", []byte("short"), 0o600},
		{"a file others may read", make([]byte, 32), 0o644},
		{"a file others may write", make([]byte, 32), 0o666},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "token")
			if err := os.WriteFile(path, tc.body, tc.mode); err != nil {
				t.Fatal(err)
			}
			if err := os.Chmod(path, tc.mode); err != nil {
				t.Fatal(err)
			}
			secret, err := LoadOrCreateSecret(path, 32)
			if err == nil {
				t.Fatalf("the secret %q was accepted", secret)
			}
		})
	}
}
