// Package httpx holds the HTTP plumbing shared by all binaries: server lifecycle,
// standard middleware, health endpoints and problem+json encoding.
package httpx

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/http/pprof"
	"time"

	"github.com/prometheus/client_golang/prometheus/promhttp"
	"golang.org/x/sync/errgroup"
)

// NewServer returns an http.Server with explicit timeouts. Never use the zero-value server.
func NewServer(addr string, h http.Handler, log *slog.Logger) *http.Server {
	return &http.Server{
		Addr:              addr,
		Handler:           h,
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       30 * time.Second,
		WriteTimeout:      60 * time.Second,
		IdleTimeout:       120 * time.Second,
		MaxHeaderBytes:    1 << 20,
		ErrorLog:          slog.NewLogLogger(log.Handler(), slog.LevelWarn),
	}
}

// OpsHandler serves internal-only endpoints: Prometheus metrics, health and pprof.
// It must be bound to a private interface, never routed through Caddy.
func OpsHandler(h *Health) http.Handler {
	mux := http.NewServeMux()
	mux.Handle("GET /metrics", promhttp.Handler())
	mux.HandleFunc("GET /healthz", h.Live)
	mux.HandleFunc("GET /readyz", h.Ready)
	mux.HandleFunc("/debug/pprof/", pprof.Index)
	mux.HandleFunc("/debug/pprof/cmdline", pprof.Cmdline)
	mux.HandleFunc("/debug/pprof/profile", pprof.Profile)
	mux.HandleFunc("/debug/pprof/symbol", pprof.Symbol)
	mux.HandleFunc("/debug/pprof/trace", pprof.Trace)
	return mux
}

type ShutdownOptions struct {
	// DrainDelay keeps serving (with /readyz failing) so load balancers stop routing
	// new traffic before listeners close.
	DrainDelay time.Duration
	// Timeout bounds how long in-flight requests may take to finish.
	Timeout time.Duration
}

// Serve runs servers until ctx is cancelled (SIGTERM), then drains and shuts them
// down gracefully. It returns the first listener error, if any.
func Serve(ctx context.Context, log *slog.Logger, h *Health, o ShutdownOptions, servers ...*http.Server) error {
	g, gctx := errgroup.WithContext(ctx)
	for _, srv := range servers {
		ln, err := (&net.ListenConfig{}).Listen(ctx, "tcp", srv.Addr)
		if err != nil {
			return fmt.Errorf("httpx: listen %s: %w", srv.Addr, err)
		}
		log.Info("http server listening", slog.String("addr", ln.Addr().String()))
		g.Go(func() error {
			if err := srv.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
				return fmt.Errorf("httpx: serve %s: %w", srv.Addr, err)
			}
			return nil
		})
	}

	g.Go(func() error {
		<-gctx.Done()
		h.SetDraining()
		log.Info("shutdown: draining", slog.Duration("drain_delay", o.DrainDelay))
		if ctx.Err() != nil && o.DrainDelay > 0 {
			time.Sleep(o.DrainDelay)
		}
		// Detached from ctx (already cancelled) so in-flight requests get the full timeout.
		sctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), o.Timeout)
		defer cancel()
		var errs []error
		for _, srv := range servers {
			if err := srv.Shutdown(sctx); err != nil {
				errs = append(errs, fmt.Errorf("httpx: shutdown %s: %w", srv.Addr, err))
			}
		}
		log.Info("shutdown: http servers stopped")
		return errors.Join(errs...)
	})
	return g.Wait()
}
