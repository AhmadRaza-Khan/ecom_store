// Command ops-decoy serves the public ops tripwire (spec 31 §5). Run it as
// its own unprivileged unit with no database or platform secrets: it only
// knows its log, ban list and alert webhook.
package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/sooquna/sooquna/internal/ops/decoy"
)

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, "ops-decoy:", err)
		os.Exit(1)
	}
}

func env(k, def string) string {
	if v := os.Getenv(k); v != "" {
		return v
	}
	return def
}

func run() error {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	log := slog.New(slog.NewJSONHandler(os.Stdout, nil))
	cfg := decoy.Config{
		Listen: env("DECOY_LISTEN", "127.0.0.1:7480"), LogPath: env("DECOY_LOG", "/var/log/sooquna-decoy/hits.jsonl"),
		BanPath: env("DECOY_BANLIST", "/var/lib/sooquna-decoy/banned.txt"), AlertWebhook: os.Getenv("DECOY_ALERT_WEBHOOK"),
	}
	for _, p := range strings.Split(os.Getenv("DECOY_TRUSTED_PROXIES"), ",") {
		if p = strings.TrimSpace(p); p != "" {
			pfx, err := netip.ParsePrefix(p)
			if err != nil {
				return fmt.Errorf("DECOY_TRUSTED_PROXIES: %w", err)
			}
			cfg.TrustedProxy = append(cfg.TrustedProxy, pfx)
		}
	}
	ln, err := (&net.ListenConfig{}).Listen(ctx, "tcp", cfg.Listen)
	if err != nil {
		return err
	}
	srv := &http.Server{Handler: decoy.New(cfg, log), ReadHeaderTimeout: 5 * time.Second, ReadTimeout: 10 * time.Second,
		WriteTimeout: 30 * time.Second, IdleTimeout: 30 * time.Second, MaxHeaderBytes: 16 << 10}
	go func() {
		<-ctx.Done()
		sh, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		_ = srv.Shutdown(sh)
	}()
	log.Info("ops-decoy listening", "addr", ln.Addr().String())
	if err := srv.Serve(ln); !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}
