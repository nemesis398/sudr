// SPDX-License-Identifier: AGPL-3.0-or-later

package auth

import (
	"crypto/rand"
	"crypto/subtle"
	"encoding/base64"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"sync"

	"golang.org/x/crypto/argon2"
)

// The parameters of the password hash (spec §3.2).
//
// They are the ones of the OWASP recommendation: 19 mebibytes of memory, two
// passes and one lane. The memory is the point: it is what makes a hash
// expensive to compute, and it is transient, so the idle memory of the
// service stays where the budgets of the spec §7 say.
const (
	argonMemory  = 19 * 1024
	argonTime    = 2
	argonThreads = 1
	argonKeyLen  = 32
	argonSaltLen = 16
)

// ErrBadHash is the error of a hash that cannot be read. The caller turns it
// into a sentence, so this text stays inside the package.
var ErrBadHash = errors.New("auth: the hash cannot be read")

// HashPassword makes the hash of a password.
//
// The salt is random, so that two passwords that are the same do not have
// the same hash, and the parameters go into the hash, so that a hash made
// with other parameters still checks.
func HashPassword(password string) (string, error) {
	salt := make([]byte, argonSaltLen)
	if _, err := rand.Read(salt); err != nil {
		return "", fmt.Errorf("auth: the salt could not be made: %w", err)
	}
	key := argon2.IDKey([]byte(password), salt, argonTime, argonMemory, argonThreads, argonKeyLen)
	return fmt.Sprintf("$argon2id$v=%d$m=%d,t=%d,p=%d$%s$%s",
		argon2.Version, argonMemory, argonTime, argonThreads,
		base64.RawStdEncoding.EncodeToString(salt),
		base64.RawStdEncoding.EncodeToString(key)), nil
}

// CheckPassword tells whether a password is the one of a hash.
//
// The comparison is in constant time, so that the time of the answer does
// not say how much of the hash was right.
//
// An empty hash is never the password of anything: an account without a
// password has none, and the sign-in of such an account must not let one in.
func CheckPassword(hash, password string) bool {
	params, salt, key, err := decodeHash(hash)
	if err != nil {
		return false
	}
	got := argon2.IDKey([]byte(password), salt, params.time, params.memory, params.threads, uint32(len(key)))
	return subtle.ConstantTimeCompare(got, key) == 1
}

// The parameters of a hash, read back from it.
type hashParams struct {
	memory  uint32
	time    uint32
	threads uint8
}

// The dummy hash is the hash of a value nobody knows. The sign-in checks a
// password against it when the account is not there, so that the answer takes
// as long as the answer of a wrong password and the time says nothing about
// which names are real (spec §3.2).
var dummyHash struct {
	once sync.Once
	hash string
	err  error
}

// DummyHash gives the hash of a value nobody knows.
func DummyHash() (string, error) {
	dummyHash.once.Do(func() {
		dummyHash.hash, dummyHash.err = HashPassword(randomValue())
	})
	return dummyHash.hash, dummyHash.err
}

// randomValue is a string nobody knows.
func randomValue() string {
	data := make([]byte, 32)
	if _, err := rand.Read(data); err != nil {
		// The random source is broken, and the hash of a fixed value is
		// still a hash nobody can guess the password of.
		return "sudr-dummy"
	}
	return base64.RawStdEncoding.EncodeToString(data)
}

// decodeHash reads the parameters, the salt and the key out of a hash.
//
// The hash is written in the usual form of argon2id:
// `$argon2id$v=19$m=19456,t=2,p=1$<salt>$<key>`, with the salt and the key
// in base64.
func decodeHash(hash string) (hashParams, []byte, []byte, error) {
	var p hashParams
	parts := strings.Split(hash, "$")
	if len(parts) != 6 || parts[0] != "" || parts[1] != "argon2id" {
		return p, nil, nil, ErrBadHash
	}
	if parts[2] != fmt.Sprintf("v=%d", argon2.Version) {
		return p, nil, nil, ErrBadHash
	}
	for _, pair := range strings.Split(parts[3], ",") {
		name, value, ok := strings.Cut(pair, "=")
		if !ok {
			return p, nil, nil, ErrBadHash
		}
		n, err := strconv.ParseUint(value, 10, 32)
		if err != nil {
			return p, nil, nil, ErrBadHash
		}
		switch name {
		case "m":
			p.memory = uint32(n)
		case "t":
			p.time = uint32(n)
		case "p":
			p.threads = uint8(n)
		default:
			return p, nil, nil, ErrBadHash
		}
	}
	if p.memory == 0 || p.time == 0 || p.threads == 0 {
		return p, nil, nil, ErrBadHash
	}
	salt, err := base64.RawStdEncoding.DecodeString(parts[4])
	if err != nil {
		return p, nil, nil, ErrBadHash
	}
	key, err := base64.RawStdEncoding.DecodeString(parts[5])
	if err != nil {
		return p, nil, nil, ErrBadHash
	}
	if len(salt) == 0 || len(key) == 0 {
		return p, nil, nil, ErrBadHash
	}
	return p, salt, key, nil
}
