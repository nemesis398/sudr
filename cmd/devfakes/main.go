// SPDX-License-Identifier: AGPL-3.0-or-later

// Command devfakes runs the fakes the development needs: two engines, an
// identity provider and a WebDAV server.
//
// They stand in for the services súðr talks to: the two whisper-servers, the
// identity provider and the archive server. Nothing here is used outside
// development.
package main

import (
	"context"
	"errors"
	"flag"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/nemesis398/sudr/internal/archive/davtest"
	"github.com/nemesis398/sudr/internal/auth/fakeidp"
	"github.com/nemesis398/sudr/internal/whisper/fakeengine"
)

func main() {
	delay := flag.Duration("delay", 5*time.Second, "how long the engines wait before they answer")
	user := flag.String("user", "alice", "the person who signs in")
	name := flag.String("name", "", "the name of the person who signs in")
	answer := flag.String("answer", "testdata/answer.json", "the answer the engines give")
	flag.Parse()

	body, err := os.ReadFile(*answer)
	if err != nil {
		slog.Error("read answer file", "path", *answer, "error", err)
		os.Exit(1)
	}

	// The two engines: the same answer, a little later, so that a
	// recording is seen at the engine while the page is looked at.
	for _, addr := range []string{"127.0.0.1:18081", "127.0.0.1:18082"} {
		engine := fakeengine.New(fakeengine.Options{Answer: body, Delay: *delay})
		go serve(addr, engine)
	}

	// The identity provider, and the WebDAV server of the archive.
	go serve("127.0.0.1:18400", fakeidp.New("http://127.0.0.1:18400", "dev", "dev", *user, *name))
	go serve("127.0.0.1:18500", davtest.New("dev", "dev"))

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, os.Interrupt)
	defer stop()
	<-ctx.Done()
}

// serve answers on the address until the service stops.
func serve(addr string, handler http.Handler) {
	srv := &http.Server{
		Addr:              addr,
		Handler:           handler,
		ReadHeaderTimeout: 10 * time.Second,
	}
	slog.Info("listen on " + addr)
	if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
		slog.Error("serve requests", "address", addr, "error", err)
	}
}
