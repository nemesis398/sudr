// SPDX-License-Identifier: AGPL-3.0-or-later

// Package auth signs people in and keeps their sessions.
package auth

import (
	"errors"
	"fmt"
	"strings"
)

// maxPersonName is the length of a person's name in their space. The name is
// a folder and a column, and a path that long is no path anybody wants.
const maxPersonName = 64

// Person turns the name of a person into the name of their space: lower
// case, and every byte outside a-z, 0-9 and - a dash. The name comes from the
// identity provider and ends up in a path and in a column, so it has to be
// one that is safe to write down.
//
// A name that is empty, that is all dashes or that is longer than 64 bytes is
// refused: it would name a space that cannot be used.
func Person(username string) (string, error) {
	name := strings.ToLower(username)
	var b strings.Builder
	b.Grow(len(name))
	for i := 0; i < len(name); i++ {
		c := name[i]
		switch {
		case c >= 'a' && c <= 'z', c >= '0' && c <= '9', c == '-':
			b.WriteByte(c)
		default:
			b.WriteByte('-')
		}
	}
	out := b.String()
	switch {
	case out == "":
		return "", errors.New("the name is empty")
	case strings.Trim(out, "-") == "":
		return "", errors.New("the name holds no letter and no digit")
	case len(out) > maxPersonName:
		return "", fmt.Errorf("the name is %d bytes long, want at most %d", len(out), maxPersonName)
	}
	return out, nil
}
