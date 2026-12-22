// Package config reads the guardd configuration file.
package config

import (
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/url"
	"os"
	"time"

	"github.com/lucianodias-eng-suncode/epoch-ledger-guard/internal/guard"
)

// Config is the file format. Secrets are never in it: they come from the
// environment (GUARD_API_TOKEN and GUARD_WEBHOOK_SECRET).
type Config struct {
	Listen  string `json:"listen"`
	DB      string `json:"db"`
	Timeout string `json:"timeout"`
	// Backoff is the first wait before an unknown outcome is looked at again;
	// it doubles with each attempt.
	Backoff string                 `json:"backoff"`
	Routes  map[string]guard.Route `json:"routes"`
}

// Load reads and validates a file.
func Load(path string) (Config, time.Duration, error) {
	c := Config{Listen: "127.0.0.1:8787", DB: "guard.db", Timeout: "10s", Backoff: "2s"}
	f, err := os.Open(path)
	if err != nil {
		return c, 0, err
	}
	defer func() { _ = f.Close() }()
	dec := json.NewDecoder(f)
	dec.DisallowUnknownFields()
	if err := dec.Decode(&c); err != nil {
		return c, 0, fmt.Errorf("%s: %w", path, err)
	}
	timeout, err := time.ParseDuration(c.Timeout)
	if err != nil || timeout <= 0 {
		return c, 0, errors.New("timeout must be a positive duration such as 10s")
	}
	if d, err := time.ParseDuration(c.Backoff); err != nil || d <= 0 {
		return c, 0, errors.New("backoff must be a positive duration such as 2s")
	}
	if len(c.Routes) == 0 {
		return c, 0, errors.New("no routes")
	}
	for name, r := range c.Routes {
		if !guard.ValidID(name) {
			return c, 0, fmt.Errorf("route name %q is not valid", name)
		}
		for _, u := range []string{r.URL, r.ProbeURL} {
			if u == "" {
				continue
			}
			p, err := url.Parse(u)
			if err != nil || (p.Scheme != "http" && p.Scheme != "https") || p.Host == "" {
				return c, 0, fmt.Errorf("route %s: %q is not an http(s) URL", name, u)
			}
		}
		if r.URL == "" {
			return c, 0, fmt.Errorf("route %s has no url", name)
		}
	}
	return c, timeout, nil
}

// Loopback reports whether an address only accepts local connections.
func Loopback(addr string) bool {
	host, _, err := net.SplitHostPort(addr)
	if err != nil {
		return false
	}
	ip := net.ParseIP(host)
	return host == "localhost" || (ip != nil && ip.IsLoopback())
}
