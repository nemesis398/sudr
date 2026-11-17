// SPDX-License-Identifier: AGPL-3.0-or-later

// Package config loads súðr's JSON configuration.
package config

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

// Config is the content of the configuration file.
type Config struct {
	Listen    string   `json:"listen"`
	PublicURL string   `json:"public_url"`
	StateDir  string   `json:"state_dir"`
	Instances []string `json:"instances"`
	OIDC      OIDC     `json:"oidc"`
	// Admins are the accounts that get the admin flag when they are made.
	// After that the panel owns the flag (spec §6).
	Admins []string `json:"admins"`
}

// OIDC is the identity provider the sign-in goes through.
type OIDC struct {
	Issuer           string `json:"issuer"`
	ClientID         string `json:"client_id"`
	ClientSecretFile string `json:"client_secret_file"`
}

// Load reads the configuration at path. Every field has to be there and has
// to make sense: the address to listen on, the site the browser reaches, the
// directory the state lives in, the engines to work on and the provider the
// sign-in goes through. A refusal names the field that caused it.
func Load(path string) (Config, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return Config{}, fmt.Errorf("read %s: %w", path, err)
	}
	var cfg Config
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&cfg); err != nil {
		return Config{}, fmt.Errorf("parse %s: %w", path, err)
	}
	cfg.StateDir, err = expandHome(cfg.StateDir)
	if err != nil {
		return Config{}, fmt.Errorf("state_dir: %w", err)
	}
	if err := cfg.check(); err != nil {
		return Config{}, err
	}
	cfg.OIDC.ClientSecretFile = secretFile(path, cfg.OIDC.ClientSecretFile)
	return cfg, nil
}

// check refuses a configuration that would not run as it is written.
func (c Config) check() error {
	if err := c.checkListen(); err != nil {
		return err
	}
	if err := c.checkPublicURL(); err != nil {
		return err
	}
	if err := c.checkStateDir(); err != nil {
		return err
	}
	if err := c.checkInstances(); err != nil {
		return err
	}
	if err := c.checkAdmins(); err != nil {
		return err
	}
	return c.checkOIDC()
}

// checkAdmins refuses an admin without a name. The name is the account's
// username, and the flag is set when the account is made.
func (c Config) checkAdmins() error {
	for _, name := range c.Admins {
		if strings.TrimSpace(name) == "" {
			return errors.New("admins: one of them has no name")
		}
	}
	return nil
}

// checkListen refuses an address that is not one address to listen on. The
// service listens on the container's own address in the container and on the loopback
// in development; 0.0.0.0 would listen on every address of the host, past
// what the firewall admits.
func (c Config) checkListen() error {
	host, port, err := net.SplitHostPort(c.Listen)
	if err != nil {
		return fmt.Errorf("listen: %q is not host:port: %w", c.Listen, err)
	}
	if port == "" {
		return fmt.Errorf("listen: %q has no port", c.Listen)
	}
	if !usablePort(port) {
		return fmt.Errorf("listen: %q has no usable port", c.Listen)
	}
	ip := net.ParseIP(host)
	if ip == nil {
		return fmt.Errorf("listen: %q is not an address", c.Listen)
	}
	if ip.IsUnspecified() {
		return fmt.Errorf("listen: %q would listen on every address", c.Listen)
	}
	return nil
}

// checkPublicURL refuses a site that is not the one the browser reaches, and
// a plain http site on a listener that is not the loopback: the site sits
// behind Caddy, which speaks TLS, and a request from outside the host must
// not arrive in plain text. A plain http site has to be the loopback itself,
// or a name that resolves to the service would pass the guard's host check
// and be read as the site of the attacker.
//
// The URL is the site and nothing else: no path, no query and no fragment,
// or the paths built from it would not be the ones the browser asks for.
func (c Config) checkPublicURL() error {
	u, err := url.Parse(c.PublicURL)
	if err != nil {
		return fmt.Errorf("public_url: %q is not a URL: %w", c.PublicURL, err)
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return fmt.Errorf("public_url: %q is not an http or https URL", c.PublicURL)
	}
	if u.Host == "" {
		return fmt.Errorf("public_url: %q names no host", c.PublicURL)
	}
	if u.Path != "" {
		return fmt.Errorf("public_url: %q has a path", c.PublicURL)
	}
	if u.RawQuery != "" || u.Fragment != "" {
		return fmt.Errorf("public_url: %q has a query or a fragment", c.PublicURL)
	}
	if u.Scheme == "http" {
		if !c.loopbackListen() {
			return fmt.Errorf("public_url: %q is plain http, but the service does not listen on the loopback", c.PublicURL)
		}
		if !isLoopback(u.Hostname()) {
			return fmt.Errorf("public_url: %q is plain http, but the host is not the loopback", c.PublicURL)
		}
	}
	return nil
}

// checkStateDir refuses a directory that is not one path. The state holds the
// database, the uploads and the transcripts, and the paths in it are built
// from it, so it has to be the same for every request.
func (c Config) checkStateDir() error {
	if c.StateDir == "" {
		return errors.New("state_dir: it is empty")
	}
	if !filepath.IsAbs(c.StateDir) {
		return fmt.Errorf("state_dir: %q is not an absolute path", c.StateDir)
	}
	return nil
}

// Reserved are the host:port pairs the service uses itself: every engine
// instance and the address it listens on. An archive may not be any of them
// (see archive.Check). The default port of an instance is filled in.
func (c Config) Reserved() []string {
	var out []string
	for _, instance := range c.Instances {
		u, err := url.Parse(instance)
		if err != nil || u.Hostname() == "" {
			continue
		}
		port := u.Port()
		if port == "" {
			port = defaultPort(u.Scheme)
		}
		if port == "" {
			continue
		}
		out = append(out, net.JoinHostPort(u.Hostname(), port))
	}
	if c.Listen != "" {
		out = append(out, c.Listen)
	}
	return out
}

// checkInstances refuses an engine that is not an engine. Every instance is
// a whisper-server on the loopback of the container, and the address of it
// and nothing more: the worker asks it for "/inference", so a path would
// make it ask for a path below a path.
func (c Config) checkInstances() error {
	if len(c.Instances) == 0 {
		return errors.New("instances: there is none")
	}
	for _, instance := range c.Instances {
		u, err := url.Parse(instance)
		if err != nil {
			return fmt.Errorf("instances: %q is not a URL: %w", instance, err)
		}
		if u.Scheme != "http" && u.Scheme != "https" {
			return fmt.Errorf("instances: %q is not an http or https URL", instance)
		}
		if u.Host == "" {
			return fmt.Errorf("instances: %q names no host", instance)
		}
		if !isLoopback(u.Hostname()) {
			return fmt.Errorf("instances: %q is not on the loopback", instance)
		}
		if u.Path != "" {
			return fmt.Errorf("instances: %q has a path", instance)
		}
	}
	return nil
}

// checkOIDC refuses a sign-in that is not one.
//
// The provider is optional: an installation without one has the accounts of
// the house and their own passwords (spec §3.2). A provider that is named
// has to be complete, and it has to speak TLS unless it is the loopback,
// which is the fake provider of the development.
func (c Config) checkOIDC() error {
	if c.OIDC.Issuer == "" {
		// Without an issuer there is no provider, and then the other
		// fields must be empty too: a half-written configuration is not
		// one without a provider.
		if c.OIDC.ClientID != "" || c.OIDC.ClientSecretFile != "" {
			return errors.New("oidc.issuer: it is empty, but the provider is named")
		}
		return nil
	}
	switch {
	case c.OIDC.ClientID == "":
		return errors.New("oidc.client_id: it is empty")
	case c.OIDC.ClientSecretFile == "":
		return errors.New("oidc.client_secret_file: it is empty")
	}
	u, err := url.Parse(c.OIDC.Issuer)
	if err != nil {
		return fmt.Errorf("oidc.issuer: %q is not a URL: %w", c.OIDC.Issuer, err)
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return fmt.Errorf("oidc.issuer: %q is not an http or https URL", c.OIDC.Issuer)
	}
	if u.Host == "" {
		return fmt.Errorf("oidc.issuer: %q names no host", c.OIDC.Issuer)
	}
	if u.Scheme == "http" && !isLoopback(u.Hostname()) {
		return fmt.Errorf("oidc.issuer: %q is plain http, but the host is not the loopback", c.OIDC.Issuer)
	}
	return nil
}

// PublicHost is the host the browser sends in the Host header: the host of
// the public URL with its port, unless the port is the default of the scheme.
func (c Config) PublicHost() string {
	u, ok := c.publicURL()
	if !ok {
		return ""
	}
	return publicHost(u)
}

// PublicOrigin is the scheme and the host the browser sends in the Origin
// header of a write.
func (c Config) PublicOrigin() string {
	u, ok := c.publicURL()
	if !ok {
		return ""
	}
	return u.Scheme + "://" + publicHost(u)
}

// Secure tells whether the site speaks TLS.
func (c Config) Secure() bool {
	u, ok := c.publicURL()
	if !ok {
		return false
	}
	return u.Scheme == "https"
}

// publicURL is the parsed public URL. Load has refused a URL that does not
// parse, so a configuration that came from there has one; a configuration
// that was built by hand may not.
func (c Config) publicURL() (*url.URL, bool) {
	u, err := url.Parse(c.PublicURL)
	if err != nil {
		return nil, false
	}
	return u, true
}

// publicHost is the host of a parsed public URL, with its port unless the
// port is the default of the scheme.
func publicHost(u *url.URL) string {
	host := u.Hostname()
	port := u.Port()
	if port == "" || port == defaultPort(u.Scheme) {
		return host
	}
	return net.JoinHostPort(host, port)
}

// loopbackListen tells whether the service listens on the loopback.
func (c Config) loopbackListen() bool {
	host, _, err := net.SplitHostPort(c.Listen)
	if err != nil {
		return false
	}
	return isLoopback(host)
}

// isLoopback tells whether a host is the loopback of the machine.
func isLoopback(host string) bool {
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

// usablePort tells whether a string is a port a listener can use: digits
// only, and a number a port can be.
func usablePort(port string) bool {
	for _, r := range port {
		if r < '0' || r > '9' {
			return false
		}
	}
	n, err := strconv.Atoi(port)
	return err == nil && n >= 1 && n <= 65535
}

// defaultPort is the port a browser leaves out of the Host header.
func defaultPort(scheme string) string {
	switch scheme {
	case "https":
		return "443"
	case "http":
		return "80"
	}
	return ""
}

// secretFile makes the path of the client secret absolute. A relative path
// is taken from the directory of the configuration file, so that the
// configuration does not depend on where the process was started.
func secretFile(configPath, secret string) string {
	if secret == "" || filepath.IsAbs(secret) {
		return secret
	}
	dir, err := filepath.Abs(filepath.Dir(configPath))
	if err != nil {
		return secret
	}
	return filepath.Join(dir, secret)
}

// expandHome turns a leading ~ into the home directory. The development
// configuration is in the repository, so its state directory has to work on
// every machine that checks it out.
func expandHome(path string) (string, error) {
	if path != "~" && !strings.HasPrefix(path, "~/") {
		return path, nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", fmt.Errorf("no home directory for %q: %w", path, err)
	}
	return filepath.Join(home, strings.TrimPrefix(path, "~")), nil
}
