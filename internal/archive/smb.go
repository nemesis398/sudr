// SPDX-License-Identifier: AGPL-3.0-or-later

package archive

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/cloudsoda/go-smb2"
)

// smbTimeout is how long the way into a share may take: the dial and the
// mount together.
//
// The writing of a recording has a budget of its own, because a recording
// of four gigabytes takes longer than this to write. The two are apart,
// because a context that ends between the mount and the write would cut
// the write off.
const smbTimeout = 20 * time.Second

// closeTimeout is how long the taking down of a share may take. It gets a
// context of its own: the context of the mount may be over by then.
const closeTimeout = 10 * time.Second

// smb is a place on an SMB share.
//
// The library is the fork github.com/cloudsoda/go-smb2 of
// github.com/hirochachacha/go-smb2, pinned to the version in go.mod. Its API
// was read with "go doc github.com/cloudsoda/go-smb2" against that version
// and it is not the API of the older library:
//
//   - smb2.Dialer holds the credentials and Dial(ctx, address) gives a
//     *smb2.Session;
//   - Session.Mount(sharename) gives a *smb2.Share and takes no context: the
//     context comes from Session.WithContext(ctx);
//   - Share.OpenFile(name, flag, perm) gives the file and takes no context
//     either: the context comes from Share.WithContext(ctx).
//
// A Share holds the tree it was mounted from, and WithContext gives the
// same tree another context. So the tree that the mount made stays open
// while the write runs with a context of its own.
type smb struct {
	host  string
	port  int
	share string
	user  string
	pass  string
	// forbidden are the host:port pairs the dial may not reach.
	forbidden []string
}

// Describe is what the interface calls this place.
func (s *smb) Describe() string {
	return `\\` + s.host + `\` + s.share
}

// Check says whether the place is reachable and writable: it writes a small
// file and takes it away again, so that the answer is about writing and not
// only about answering.
func (s *smb) Check(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, checkTimeout)
	defer cancel()

	return s.withShare(ctx, checkTimeout, func(ctx context.Context, share *smb2.Share) error {
		path, err := s.write(share, "check", strings.NewReader("ok\n"))
		if err != nil {
			return err
		}
		if err := share.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
			return fmt.Errorf("%s could not be removed: %w", path, err)
		}
		return nil
	})
}

// Put writes the recording into the folder sudr/ of the share.
//
// A name that is taken gets the next number, so that nothing is ever
// written over. The file is made with O_EXCL, and a name that
// is there answers that it exists.
//
// The length of the body is not needed here: the file is written as it
// comes, and SMB carries no length of its own.
func (s *smb) Put(ctx context.Context, name string, r io.ReadSeeker, size int64) (string, error) {
	var where string
	err := s.withShare(ctx, writeBudget(size), func(ctx context.Context, share *smb2.Share) error {
		var err error
		where, err = s.write(share, name, r)
		return err
	})
	if err != nil {
		return "", err
	}
	return where, nil
}

// withShare opens the share, makes the folder and gives the share to the
// work. The share and the session are taken down again afterwards.
//
// The way in has its own budget of smbTimeout: a share that does not answer
// may not hold the caller. The work gets a budget of its own, because the
// writing of a large recording takes longer than the way in.
func (s *smb) withShare(ctx context.Context, budget time.Duration, work func(context.Context, *smb2.Share) error) error {
	mountCtx, cancel := context.WithTimeout(ctx, smbTimeout)
	defer cancel()

	session, share, err := s.mount(mountCtx)
	if err != nil {
		return err
	}
	defer s.close(share, session)

	if err := s.makeFolder(share); err != nil {
		return err
	}
	workCtx, cancelWork := context.WithTimeout(ctx, budget)
	defer cancelWork()
	return work(workCtx, share.WithContext(workCtx))
}

// mount dials the host, signs in and opens the share.
//
// The session is given back as well: it may not be logged off before the
// share is unmounted, and the tree of a session that is gone does not answer
// any more.
func (s *smb) mount(ctx context.Context) (*smb2.Session, *smb2.Share, error) {
	// The connection is made here and not by smb2.Dialer.Dial, so that it
	// goes through the dialer that refuses the places the service uses
	// itself.
	address := net.JoinHostPort(s.host, strconv.Itoa(s.port))
	conn, err := dialer(s.forbidden).DialContext(ctx, "tcp", address)
	if err != nil {
		return nil, nil, fmt.Errorf("the archive at %s does not answer: %w", s.Describe(), err)
	}
	d := &smb2.Dialer{Initiator: &smb2.NTLMInitiator{User: s.user, Password: s.pass}}
	session, err := d.DialConn(ctx, conn, address)
	if err != nil {
		conn.Close()
		return nil, nil, fmt.Errorf("the archive at %s does not answer: %w", s.Describe(), err)
	}
	share, err := session.WithContext(ctx).Mount(`\\` + s.host + `\` + s.share)
	if err != nil {
		if err := session.Logoff(); err != nil {
			slog.Error("close session", "host", s.host, "error", err)
		}
		return nil, nil, fmt.Errorf("the share %s could not be opened: %w", s.share, err)
	}
	return session, share.WithContext(ctx), nil
}

// close takes the share and the session down.
//
// The teardown gets a context of its own: the context of the mount may be
// over by then, and a share that is not unmounted keeps its tree open.
func (s *smb) close(share *smb2.Share, session *smb2.Session) {
	ctx, cancel := context.WithTimeout(context.Background(), closeTimeout)
	defer cancel()
	// The share goes before the session: the tree of a session that is
	// gone does not answer any more.
	if err := share.WithContext(ctx).Umount(); err != nil {
		slog.Error("unmount share", "share", s.share, "error", err)
	}
	if err := session.WithContext(ctx).Logoff(); err != nil {
		slog.Error("close session", "host", s.host, "error", err)
	}
}

// makeFolder makes the folder sudr/, if it is not there yet. A folder that
// is there answers that it exists, which is what we want.
func (s *smb) makeFolder(share *smb2.Share) error {
	if err := share.Mkdir(folder, 0o700); err != nil && !errors.Is(err, os.ErrExist) {
		return fmt.Errorf("the folder %s could not be made: %w", folder, err)
	}
	return nil
}

// write writes the body under name and gives the path back. A name that is
// taken gets the next number.
func (s *smb) write(share *smb2.Share, name string, r io.Reader) (string, error) {
	for n := 1; n <= maxNames; n++ {
		file := numbered(safeName(name), n)
		path := folder + "/" + file
		f, err := share.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
		if errors.Is(err, os.ErrExist) {
			// The name is taken: the next one.
			continue
		}
		if err != nil {
			return "", fmt.Errorf("%s could not be opened: %w", path, err)
		}
		if _, err := io.Copy(f, r); err != nil {
			f.Close()
			// The half written file goes, so that the name is free again
			// and the retry does not leave a second copy of it.
			discard(share, path)
			return "", fmt.Errorf("%s could not be written: %w", path, err)
		}
		if err := f.Close(); err != nil {
			discard(share, path)
			return "", fmt.Errorf("%s could not be closed: %w", path, err)
		}
		return path, nil
	}
	return "", fmt.Errorf("the name %s is taken %d times over", name, maxNames)
}

// discard takes a half written file away. It gets a context of its own: the
// context of the write may be over, and the file has to go anyway.
func discard(share *smb2.Share, path string) {
	ctx, cancel := context.WithTimeout(context.Background(), closeTimeout)
	defer cancel()
	_ = share.WithContext(ctx).Remove(path)
}
