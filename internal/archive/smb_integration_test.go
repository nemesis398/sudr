// SPDX-License-Identifier: AGPL-3.0-or-later

//go:build integration

package archive

import (
	"context"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/cloudsoda/go-smb2"
)

// The Samba container the Makefile starts: the user alice, the share
// personal_folder and the port 1445 on the loopback.
const (
	smbUser     = "alice"
	smbPassword = "alice-pass-1"
	smbAddress  = `\\127.0.0.1:1445\personal_folder`
	smbShare    = `\\127.0.0.1\personal_folder`
	smbHost     = "127.0.0.1:1445"
)

// smbStore opens the share of the container.
func smbStore(t *testing.T, password string) Store {
	t.Helper()
	st, err := Open(Config{
		Kind:     "smb",
		Address:  smbAddress,
		User:     smbUser,
		Password: password,
	}, nil)
	if err != nil {
		t.Fatal(err)
	}
	return st
}

// smbFiles gives the names of the files in the folder sudr/ of the share.
func smbFiles(t *testing.T) []string {
	t.Helper()
	dialer := &smb2.Dialer{Initiator: &smb2.NTLMInitiator{User: smbUser, Password: smbPassword}}
	session, err := dialer.Dial(context.Background(), smbHost)
	if err != nil {
		t.Fatal(err)
	}
	defer session.Logoff()
	share, err := session.Mount(smbShare)
	if err != nil {
		t.Fatal(err)
	}
	defer share.Umount()
	entries, err := share.ReadDir("sudr")
	if err != nil {
		t.Fatal(err)
	}
	out := make([]string, 0, len(entries))
	for _, e := range entries {
		out = append(out, e.Name())
	}
	return out
}

// TestSMBPutTwice checks that the share gets the recording and that a name
// that is taken gets the next number.
func TestSMBPutTwice(t *testing.T) {
	st := smbStore(t, smbPassword)
	ctx := context.Background()
	body := "the sound of the recording"

	where, err := st.Put(ctx, "2026-11-15 x.m4a", strings.NewReader(body), int64(len(body)))
	if err != nil {
		t.Fatal(err)
	}
	if where != "sudr/2026-11-15 x.m4a" {
		t.Errorf("where = %q, want sudr/2026-11-15 x.m4a", where)
	}

	where, err = st.Put(ctx, "2026-11-15 x.m4a", strings.NewReader(body), int64(len(body)))
	if err != nil {
		t.Fatal(err)
	}
	if where != "sudr/2026-11-15 x (2).m4a" {
		t.Errorf("where = %q, want sudr/2026-11-15 x (2).m4a", where)
	}
}

// slowReader hands out one byte at a time, slowly.
type slowReader struct {
	left int
	each time.Duration
}

func (s *slowReader) Read(p []byte) (int, error) {
	if s.left <= 0 {
		return 0, io.EOF
	}
	if len(p) == 0 {
		return 0, nil
	}
	time.Sleep(s.each)
	p[0] = 'x'
	s.left--
	return 1, nil
}

// Seek makes the reader a body Put takes. The write into the share never
// rewinds, so the reader stays where it is.
func (s *slowReader) Seek(int64, int) (int64, error) {
	return 0, nil
}

// TestSMBSlowWrite checks that a recording which takes longer than the way
// into the share still lands: the writing has a budget of its own.
func TestSMBSlowWrite(t *testing.T) {
	st := smbStore(t, smbPassword)
	// A little more than the twenty seconds the way in may take.
	body := &slowReader{left: 110, each: 200 * time.Millisecond}

	where, err := st.Put(context.Background(), "2026-11-15 slow.m4a", body, 110)
	if err != nil {
		t.Fatalf("the slow write failed: %v", err)
	}
	if where != "sudr/2026-11-15 slow.m4a" {
		t.Errorf("where = %q, want sudr/2026-11-15 slow.m4a", where)
	}
}

// TestSMBCheck checks that a check says the place can be written in, and that
// it leaves nothing behind.
func TestSMBCheck(t *testing.T) {
	st := smbStore(t, smbPassword)
	before := len(smbFiles(t))

	if err := st.Check(context.Background()); err != nil {
		t.Fatal(err)
	}

	if after := len(smbFiles(t)); after != before {
		t.Errorf("the share holds %d files, want %d", after, before)
	}
}

// TestSMBWrongPassword checks that a wrong password does not get in.
func TestSMBWrongPassword(t *testing.T) {
	st := smbStore(t, "wrong-password")
	if _, err := st.Put(context.Background(), "2026-11-15 x.m4a", strings.NewReader("x"), 1); err == nil {
		t.Error("the share took a wrong password")
	}
}
