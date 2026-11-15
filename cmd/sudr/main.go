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
	"syscall"
	"time"

	"github.com/nemesis398/sudr/internal/auth"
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

	if err := os.MkdirAll(cfg.StateDir, 0o700); err != nil {
		slog.Error("the state directory could not be made", "error", err)
		os.Exit(1)
	}

	secret, err := readSecret(cfg.OIDC.ClientSecretFile)
	if err != nil {
		slog.Error("the client secret could not be read", "error", err)
		os.Exit(1)
	}

	sessionKey, err := web.LoadOrCreateSecret(filepath.Join(cfg.StateDir, "session-key"), 32)
	if err != nil {
		slog.Error("the session key could not be read", "error", err)
		os.Exit(1)
	}

	token, err := web.LoadOrCreateSecret(filepath.Join(cfg.StateDir, "token"), 32)
	if err != nil {
		slog.Error("the token could not be read", "error", err)
		os.Exit(1)
	}

	oidc := &auth.OIDC{
		Issuer:       cfg.OIDC.Issuer,
		ClientID:     cfg.OIDC.ClientID,
		ClientSecret: secret,
		RedirectURL:  cfg.PublicURL + "/auth/callback",
		Sessions:     auth.Sessions{Key: sessionKey, Secure: cfg.Secure()},
	}

	srv := &http.Server{
		Addr:              cfg.Listen,
		Handler:           web.New(cfg, web.Deps{Token: hex.EncodeToString(token), OIDC: oidc}).Handler(),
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
