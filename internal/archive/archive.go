// SPDX-License-Identifier: AGPL-3.0-or-later

// Package archive moves a recording off the server: into the archive of its
// person, or into nothing.
//
// A person's archive is a place to put a file. There are two kinds of it, an
// SMB share and a WebDAV folder, and both are behind one small interface:
// both need a way in, a name, and a way to say whether it worked.
//
// The rule is: a recording stays on the server until its
// transcript is saved. Then it goes to the archive of its person, or it is
// deleted. A recording that waits for an archive is never lost: it stays on
// the server, and the rule tries again.
package archive

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/nemesis398/sudr/internal/config"
	"github.com/nemesis398/sudr/internal/statedir"
)

// Store is a place recordings are kept once they leave the server.
type Store interface {
	// Put writes size bytes from r under name, never over an existing
	// file, and returns where it landed. The body is a seeker because a
	// taken name sends it again under the next one.
	Put(ctx context.Context, name string, r io.ReadSeeker, size int64) (string, error)
	// Check says whether the place is reachable and writable.
	Check(ctx context.Context) error
	// Describe is what the interface calls this place.
	Describe() string
}

// writeSpeed is the slowest a place may be, in bytes per second. The
// budget of a write is the size of the recording divided by it: a big
// recording needs more time than a small one.
const writeSpeed = 8 << 20 // 8 MiB/s

// writeBudgetMin is the shortest a write may take.
//
// It is a variable and not a constant, so that the tests do not have to
// wait a minute for a place that answers nothing.
var writeBudgetMin = 60 * time.Second

// writeBudget is how long the writing of a recording may take.
//
// The budget grows with the recording: a recording of four gigabytes takes
// longer than a minute even at a decent speed. It is a bound and not a
// promise: a place that is slower than writeSpeed fails the write.
func writeBudget(size int64) time.Duration {
	d := time.Duration(size/writeSpeed) * time.Second
	if d < writeBudgetMin {
		return writeBudgetMin
	}
	return d
}

// Config is where a person's archive is and how to get in.
//
// The kind is "smb" or "webdav". The address is a share for SMB
// (\\host\share) and a URL for WebDAV. The name and the password are the
// person's own.
type Config struct {
	Kind     string `json:"kind"`
	Address  string `json:"address"`
	User     string `json:"user"`
	Password string `json:"password"`
}

// Open opens the place a person keeps their recordings in.
//
// Forbidden are the host:port pairs the place may not reach (see Check).
// Check refuses an address that names one of them; the place refuses them
// again when it connects, because a name can resolve to one.
func Open(c Config, forbidden []string) (Store, error) {
	switch c.Kind {
	case "smb":
		host, port, share, err := ParseUNC(c.Address)
		if err != nil {
			return nil, err
		}
		return &smb{host: host, port: port, share: share, user: c.User, pass: c.Password, forbidden: forbidden}, nil
	case "webdav":
		return openWebDAV(c, forbidden)
	default:
		return nil, fmt.Errorf("%q is not a kind of archive", c.Kind)
	}
}

// ParseUNC reads the address of a share: \\host\share or //host/share, with
// a port after the host for the tests. The port is 445 when the address
// carries none.
//
// An address that names no share is refused: a share without a share is no
// place to put anything in.
func ParseUNC(addr string) (host string, port int, share string, err error) {
	s := strings.TrimSpace(addr)
	if !strings.HasPrefix(s, `\\`) && !strings.HasPrefix(s, "//") {
		return "", 0, "", fmt.Errorf("%q is not the address of a share", addr)
	}
	s = strings.ReplaceAll(s, `\`, "/")
	s = strings.TrimPrefix(s, "//")
	parts := strings.SplitN(s, "/", 2)
	if len(parts) != 2 || parts[0] == "" || parts[1] == "" {
		return "", 0, "", fmt.Errorf("%q names no share", addr)
	}
	host, port = parts[0], 445
	if h, p, splitErr := net.SplitHostPort(host); splitErr == nil {
		n, convErr := strconv.ParseUint(p, 10, 16)
		if convErr != nil || n < 1 {
			return "", 0, "", fmt.Errorf("%q has no port", addr)
		}
		host, port = h, int(n)
	}
	return host, port, parts[1], nil
}

// FileName is the name a recording gets in an archive: the day it was
// uploaded, a space and the name of the recording.
//
// The name is safe as a file name: every character that a file system or SMB
// forbids becomes a dash. The number that a taken name gets is decided by the
// place that writes the file, which is the one that knows what is taken.
func FileName(day time.Time, name string) string {
	return day.Format("2006-01-02") + " " + safeName(name)
}

// safeName makes a name safe as a file name: every character that a file
// system or SMB forbids becomes a dash.
func safeName(name string) string {
	return strings.Map(func(r rune) rune {
		switch r {
		case '\\', '/', ':', '*', '?', '"', '<', '>', '|':
			return '-'
		}
		return r
	}, name)
}

// numbered puts the number of a try in front of the extension: the second
// recording of "interview.m4a" is "interview (2).m4a" and the second of
// "noext" is "noext (2)".
func numbered(name string, n int) string {
	if n <= 1 {
		return name
	}
	i := strings.LastIndex(name, ".")
	if i <= 0 || i == len(name)-1 {
		return fmt.Sprintf("%s (%d)", name, n)
	}
	return fmt.Sprintf("%s (%d)%s", name[:i], n, name[i:])
}

// The file a person's archive is in, under the state directory.
func confPath(stateDir, person string) string {
	return filepath.Join(stateDir, "archive", person+".conf")
}

// Load reads the archive of a person. The second answer is false when the
// person has no archive, which is not an error: a person without an archive
// uses everything but the archive.
func Load(stateDir, person string) (Config, bool, error) {
	path := confPath(stateDir, person)
	data, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return Config{}, false, nil
	}
	if err != nil {
		return Config{}, false, fmt.Errorf("read %s: %w", path, err)
	}
	var c Config
	if err := json.Unmarshal(data, &c); err != nil {
		return Config{}, false, fmt.Errorf("read %s: %w", path, err)
	}
	return c, true, nil
}

// Save writes the archive of a person.
//
// The file holds the password of a person, so it is written with mode 0600,
// and in one piece: a reader never sees half of it.
func Save(stateDir, person string, c Config) error {
	dir := filepath.Join(stateDir, "archive")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("make %s: %w", dir, err)
	}
	// MkdirAll applies the umask and leaves an existing directory alone.
	if err := os.Chmod(dir, 0o700); err != nil {
		return fmt.Errorf("restrict %s: %w", dir, err)
	}
	data, err := json.MarshalIndent(c, "", "  ")
	if err != nil {
		return fmt.Errorf("write the archive of %s: %w", person, err)
	}
	data = append(data, '\n')

	return statedir.WriteFileAtomic(confPath(stateDir, person), data, 0o600)
}

// Remove takes the archive of a person away. A person without an archive has
// nothing to remove, which is not an error.
func Remove(stateDir, person string) error {
	path := confPath(stateDir, person)
	if err := removeFile(path); err != nil {
		return fmt.Errorf("remove %s: %w", path, err)
	}
	return nil
}

// ErrForbidden says that an address names a place the service uses itself.
var ErrForbidden = errors.New("the address names a place the service uses itself")

// Check refuses an archive whose host and port are in forbidden, a list of
// host:port pairs: the engine instances and the address the service listens
// on. A person who may set an archive address could otherwise make the
// service send its writes to an engine or to itself, and read the errors
// that came back. The rest of the network stays open, because the archive
// is on it.
//
// A host and a port are compared as the machine would reach them: the
// default port of the scheme is filled in, and "localhost" and every
// loopback address are one place. An address that Open refuses for another
// reason passes here, because Open says why.
func Check(c Config, forbidden []string) error {
	host, port, ok := target(c)
	if !ok {
		return nil
	}
	if isForbidden(host, port, forbidden) {
		return ErrForbidden
	}
	return nil
}

// isForbidden says whether a host and a port are one of the forbidden
// host:port pairs, compared the way Check compares them.
func isForbidden(host, port string, forbidden []string) bool {
	here := place(host, port)
	for _, f := range forbidden {
		h, p, err := net.SplitHostPort(f)
		if err != nil {
			continue
		}
		if place(h, p) == here {
			return true
		}
	}
	return false
}

// dialer is the dialer of a place. It refuses to connect to a forbidden
// host:port pair: Check reads only the address, and a name in it can
// resolve to loopback (x.localhost, or any name pointed at 127.0.0.1). The
// dialer sees the address it really connects to.
func dialer(forbidden []string) *net.Dialer {
	return &net.Dialer{
		Timeout:   30 * time.Second,
		KeepAlive: 30 * time.Second,
		Control: func(_, address string, _ syscall.RawConn) error {
			host, port, err := net.SplitHostPort(address)
			if err != nil {
				return err
			}
			if isForbidden(host, port, forbidden) {
				return ErrForbidden
			}
			return nil
		},
	}
}

// target is the host and the port an archive is reached on. The last answer
// is false when the address cannot be read, which is for Open to refuse.
func target(c Config) (host, port string, ok bool) {
	switch c.Kind {
	case "smb":
		h, p, _, err := ParseUNC(c.Address)
		if err != nil {
			return "", "", false
		}
		return h, strconv.Itoa(p), true
	case "webdav":
		u, err := url.Parse(c.Address)
		if err != nil || u.Hostname() == "" {
			return "", "", false
		}
		port = u.Port()
		if port == "" {
			switch u.Scheme {
			case "http":
				port = "80"
			case "https":
				port = "443"
			default:
				return "", "", false
			}
		}
		return u.Hostname(), port, true
	}
	return "", "", false
}

// place is the name of a host and a port that is the same for every way of
// writing them. Every loopback address and "localhost" are one place: an
// engine that listens on 127.0.0.1 is reached through any of them, and so
// is the unspecified address (0.0.0.0 and ::), which a connection takes for
// the machine itself. A port is compared as a number, because the socket
// layer reads "08081" as 8081.
func place(host, port string) string {
	if n, err := strconv.ParseUint(port, 10, 16); err == nil {
		port = strconv.FormatUint(n, 10)
	}
	host = strings.ToLower(strings.TrimSuffix(host, "."))
	if i := strings.IndexByte(host, '%'); i >= 0 {
		host = host[:i]
	}
	if config.Loopback(host) {
		host = "loopback"
	} else if ip := net.ParseIP(host); ip != nil {
		if ip.IsUnspecified() {
			host = "loopback"
		} else {
			host = ip.String()
		}
	}
	return net.JoinHostPort(host, port)
}
