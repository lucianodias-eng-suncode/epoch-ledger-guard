// Command guardd is the sidecar daemon.
package main

import (
	"context"
	"errors"
	"flag"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/lucianodias-eng-suncode/epoch-ledger-guard/internal/config"
	"github.com/lucianodias-eng-suncode/epoch-ledger-guard/internal/guard"
	"github.com/lucianodias-eng-suncode/epoch-ledger-guard/internal/ledger"
)

func main() {
	if err := run(); err != nil {
		log.Fatal(oneLine(err.Error()))
	}
}

// oneLine keeps external text from forging extra log lines.
func oneLine(s string) string {
	return strings.ReplaceAll(strings.ReplaceAll(s, "\n", " "), "\r", " ")
}

func run() error {
	path := flag.String("config", "guard.json", "configuration file")
	flag.Parse()
	cfg, timeout, err := config.Load(*path)
	if err != nil {
		return err
	}
	token := os.Getenv("GUARD_API_TOKEN")
	if token == "" && !config.Loopback(cfg.Listen) {
		return errors.New("refusing to listen beyond localhost without GUARD_API_TOKEN")
	}
	unlock, err := ledger.Lock(cfg.DB)
	if err != nil {
		return err
	}
	defer unlock()
	listener, err := net.Listen("tcp", cfg.Listen)
	if err != nil {
		return err
	}
	l, err := ledger.Open(cfg.DB)
	if err != nil {
		return err
	}
	defer func() { _ = l.Close() }()

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	n, err := l.Recover(ctx, timeout)
	if err != nil {
		return err
	}
	g := guard.New(l, cfg.Routes, timeout)
	g.Backoff, _ = time.ParseDuration(cfg.Backoff) // validated by config.Load
	s := &server{g: g, token: token, secret: os.Getenv("GUARD_WEBHOOK_SECRET"), skew: 5 * time.Minute}
	srv := &http.Server{Handler: s.handler(), ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout: 30 * time.Second, IdleTimeout: 60 * time.Second, MaxHeaderBytes: 1 << 16}

	done := make(chan struct{})
	go func() {
		defer close(done)
		// Look as often as the shortest wait asks for, never more than once a second.
		tick := time.NewTicker(max(min(g.Backoff, time.Second), 10*time.Millisecond))
		defer tick.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-tick.C:
				if err := g.Reconcile(ctx); err != nil && ctx.Err() == nil {
					log.Printf("reconcile: %s", oneLine(err.Error()))
				}
			}
		}
	}()
	go func() {
		<-ctx.Done()
		c, cancel := context.WithTimeout(context.Background(), timeout+5*time.Second)
		defer cancel()
		_ = srv.Shutdown(c)
	}()
	log.Printf("guardd listening on %s, %d routes, %d operations recovered as uncertain", oneLine(cfg.Listen), len(cfg.Routes), n)
	err = srv.Serve(listener)
	stop()
	<-done
	if errors.Is(err, http.ErrServerClosed) {
		return nil
	}
	return err
}
