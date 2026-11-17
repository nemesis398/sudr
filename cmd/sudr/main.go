// SPDX-License-Identifier: AGPL-3.0-or-later

// Command sudr serves the transcription interface.
package main

import (
	"context"
	"encoding/hex"
	"errors"
	"flag"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/nemesis398/sudr/internal/archive"
	"github.com/nemesis398/sudr/internal/auth"
	"github.com/nemesis398/sudr/internal/config"
	"github.com/nemesis398/sudr/internal/queue"
	"github.com/nemesis398/sudr/internal/store"
	"github.com/nemesis398/sudr/internal/web"
)

func main() {
	path := flag.String("config", "/etc/sudr/sudr.json", "the configuration file")
	flag.Parse()

	cfg, err := config.Load(*path)
	if err != nil {
		slog.Error("load configuration", "error", err)
		os.Exit(1)
	}

	if err := os.MkdirAll(cfg.StateDir, 0o700); err != nil {
		slog.Error("make state directory", "error", err)
		os.Exit(1)
	}

	sessionKey, err := web.LoadOrCreateSecret(filepath.Join(cfg.StateDir, "session-key"))
	if err != nil {
		slog.Error("read session key", "error", err)
		os.Exit(1)
	}

	token, err := web.LoadOrCreateSecret(filepath.Join(cfg.StateDir, "token"))
	if err != nil {
		slog.Error("read token", "error", err)
		os.Exit(1)
	}

	sessions := auth.Sessions{Key: sessionKey, Secure: cfg.Secure()}

	// The provider is optional. Without one, accounts sign in with their own
	// passwords and there is no client secret to read.
	var oidc *auth.OIDC
	if cfg.OIDC.Issuer != "" {
		secret, err := readSecret(cfg.OIDC.ClientSecretFile)
		if err != nil {
			slog.Error("read client secret", "error", err)
			os.Exit(1)
		}
		oidc = &auth.OIDC{
			Issuer:       cfg.OIDC.Issuer,
			ClientID:     cfg.OIDC.ClientID,
			ClientSecret: secret,
			RedirectURL:  cfg.PublicURL + "/auth/callback",
			Sessions:     sessions,
		}
	}

	// The store holds the recordings and their transcripts, the hub tells
	// the open pages what changed, and the queue and the mover work in the
	// background beside the server.
	st, err := store.Open(cfg.StateDir, nil)
	if err != nil {
		slog.Error("open store", "error", err)
		os.Exit(1)
	}

	hub := web.NewHub()
	mover := &archive.Mover{Store: st, StateDir: cfg.StateDir, Notify: hub.Notify, Forbidden: cfg.Reserved()}
	workers := queue.New(queue.Options{
		Store:     st,
		Instances: cfg.Instances,
		StateDir:  cfg.StateDir,
		Archive:   mover,
		Notify:    hub.Notify,
	})

	srv := &http.Server{
		Addr: cfg.Listen,
		Handler: web.New(cfg, web.Deps{
			Store:    st,
			Queue:    workers,
			Mover:    mover,
			Hub:      hub,
			Sessions: sessions,
			OIDC:     oidc,
			Token:    hex.EncodeToString(token),
		}).Handler(),
		ReadHeaderTimeout: 10 * time.Second,
	}

	// The event streams run as long as a tab stays open, and the shutdown
	// waits for every request that runs. The hub ends them when the shutdown
	// starts. The uploads are not touched: they get the time of the shutdown.
	srv.RegisterOnShutdown(hub.Close)

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, os.Interrupt)
	defer stop()

	// An upload that was cut off by the last stop left a file that no
	// recording points to. It is swept before the server takes requests,
	// because a file that is being uploaded has no recording yet.
	workers.SweepUploads(ctx)

	// The workers of the engines and the retry of the archives run beside
	// the server. A stop first closes the server, then ends the workers and
	// waits for them, and only then closes the store: a worker that is
	// stopped still has writes to do, which put its recording back into the
	// queue.
	var background sync.WaitGroup
	background.Add(2)
	go func() {
		defer background.Done()
		workers.Run(ctx)
	}()
	go func() {
		defer background.Done()
		mover.Run(ctx)
	}()

	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		<-ctx.Done()
		shutdown, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		if err := srv.Shutdown(shutdown); err != nil {
			slog.Error("shut down server", "error", err)
		}
	}()

	slog.Info("listen on " + cfg.Listen)
	err = srv.ListenAndServe()
	if err != nil && !errors.Is(err, http.ErrServerClosed) {
		slog.Error("serve requests", "error", err)
		// The workers are told to stop as well, and the exit waits for them.
		stop()
	}
	// ListenAndServe returns as soon as the shutdown starts, so wait for the
	// shutdown itself, then for the workers.
	<-stopped
	background.Wait()
	if err := st.Close(); err != nil {
		slog.Error("close store", "error", err)
	}
	if err != nil && !errors.Is(err, http.ErrServerClosed) {
		os.Exit(1)
	}
}

// readSecret reads a secret from a file. The file holds the secret and
// nothing else, so the spaces around it are cut. A file that holds nothing
// is refused: a client without a secret would fail every sign-in, and the
// failure would show up nowhere but in the answer to the reader.
func readSecret(path string) (string, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return "", err
	}
	secret := strings.TrimSpace(string(data))
	if secret == "" {
		return "", errors.New("the file holds no secret")
	}
	return secret, nil
}
