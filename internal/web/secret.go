// SPDX-License-Identifier: AGPL-3.0-or-later

package web

import (
	"crypto/rand"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
)

// secretSize is the length of every secret, in bytes.
const secretSize = 32

// LoadOrCreateSecret returns the secret in path, and makes it when there is
// none: secretSize random bytes in a file of mode 0600. The secret outlives
// the process, so a page that was open while the service started again still
// works.
//
// A secret that is already there has to be the one that was made: a file of
// another length is a half-written one, and a file that others may read is no
// secret at all.
func LoadOrCreateSecret(path string) ([]byte, error) {
	secret, err := os.ReadFile(path)
	if err == nil {
		return checkSecret(path, secret)
	}
	if !errors.Is(err, fs.ErrNotExist) {
		return nil, fmt.Errorf("read %s: %w", path, err)
	}
	secret = make([]byte, secretSize)
	if _, err := rand.Read(secret); err != nil {
		return nil, fmt.Errorf("no randomness for %s: %w", path, err)
	}
	return putSecret(path, secret)
}

// checkSecret refuses a secret that is not the one that was made.
func checkSecret(path string, secret []byte) ([]byte, error) {
	if len(secret) != secretSize {
		return nil, fmt.Errorf("%s holds %d bytes, want %d", path, len(secret), secretSize)
	}
	info, err := os.Stat(path)
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", path, err)
	}
	if mode := info.Mode().Perm(); mode&0o077 != 0 {
		return nil, fmt.Errorf("%s has mode %04o, want 0600", path, mode)
	}
	return secret, nil
}

// putSecret writes the secret to a temporary file in the same directory and
// links it into place. The link fails when the file is already there, which
// is the case when another process made it first; then that one is read and
// used. A rename would replace the file of that process instead.
func putSecret(path string, secret []byte) ([]byte, error) {
	dir := filepath.Dir(path)
	tmp, err := os.CreateTemp(dir, ".secret-*")
	if err != nil {
		return nil, fmt.Errorf("create a temporary file in %s: %w", dir, err)
	}
	name := tmp.Name()
	defer os.Remove(name)
	if err := tmp.Chmod(0o600); err != nil {
		tmp.Close()
		return nil, fmt.Errorf("chmod %s: %w", name, err)
	}
	if _, err := tmp.Write(secret); err != nil {
		tmp.Close()
		return nil, fmt.Errorf("write %s: %w", name, err)
	}
	if err := errors.Join(tmp.Sync(), tmp.Close()); err != nil {
		return nil, fmt.Errorf("write %s: %w", name, err)
	}
	if err := os.Link(name, path); err != nil {
		if !errors.Is(err, fs.ErrExist) {
			return nil, fmt.Errorf("link %s: %w", name, err)
		}
		existing, err := os.ReadFile(path)
		if err != nil {
			return nil, fmt.Errorf("read %s: %w", path, err)
		}
		return checkSecret(path, existing)
	}
	return secret, nil
}
