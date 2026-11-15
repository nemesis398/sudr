// SPDX-License-Identifier: AGPL-3.0-or-later

// Command sudr serves the transcription interface.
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

	"github.com/nemesis398/sudr/internal/config"
	"github.com/nemesis398/sudr/internal/web"
)

func main() {
	path := flag.String("config", "/etc/sudr/sudr.json", "the configuration file")
	flag.Parse()

	cfg, err := config.Load(*path)
	if err != nil {
		slog.Error("the configuration is not usable", "error", err)
		os.Exit(1)
	}

	srv := &http.Server{
		Addr:              cfg.Listen,
		Handler:           web.New(cfg, web.Deps{}).Handler(),
		ReadHeaderTimeout: 10 * time.Second,
	}

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, os.Interrupt)
	defer stop()
	go func() {
		<-ctx.Done()
		shutdown, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if err := srv.Shutdown(shutdown); err != nil {
			slog.Error("the shutdown did not finish", "error", err)
		}
	}()

	slog.Info("listening on " + cfg.Listen)
	if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
		slog.Error("the server stopped", "error", err)
		os.Exit(1)
	}
}
