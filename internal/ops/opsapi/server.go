package opsapi

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/go-chi/chi/v5/middleware"
	"github.com/google/uuid"

	"github.com/sooquna/sooquna/internal/ops/pki"
	"github.com/sooquna/sooquna/internal/platform/errs"
	"github.com/sooquna/sooquna/internal/platform/httpx"
)

// ---------- TLS: mTLS with enrolled devices, checked in the handshake ----------

type deviceCache struct {
	mu sync.Mutex
	m  map[string]cachedDevice
}

type cachedDevice struct {
	d   Device
	ok  bool
	exp time.Time
}

// deviceBySerial finds an active device by certificate serial (cached 15 s,
// so a revocation applies within seconds).
func (s *Service) deviceBySerial(ctx context.Context, serial string) (Device, bool) {
	s.devices.mu.Lock()
	if c, ok := s.devices.m[serial]; ok && s.now().Before(c.exp) {
		s.devices.mu.Unlock()
		return c.d, c.ok
	}
	s.devices.mu.Unlock()
	var d Device
	err := s.d.Platform.QueryRow(ctx, `SELECT dv.id, dv.ops_user_id, dv.name, dv.client_cert_serial, dv.cert_not_after, u.email::text
		FROM ops_devices dv JOIN ops_users u ON u.id = dv.ops_user_id
		WHERE dv.client_cert_serial = $1 AND dv.status = 'active' AND dv.cert_not_after > now() AND u.status <> 'disabled'`, serial).
		Scan(&d.ID, &d.UserID, &d.Name, &d.Serial, &d.NotAfter, &d.UserEmail)
	ok := err == nil
	s.devices.mu.Lock()
	s.devices.m[serial] = cachedDevice{d: d, ok: ok, exp: s.now().Add(15 * time.Second)}
	s.devices.mu.Unlock()
	return d, ok
}

func (s *Service) forgetDevices() {
	s.devices.mu.Lock()
	s.devices.m = map[string]cachedDevice{}
	s.devices.mu.Unlock()
}

// TLSConfig requires a client certificate from the ops CA *and* an active
// enrolled device for it; otherwise the handshake fails and no HTTP request
// is ever read (spec 31 §1.4).
func (s *Service) TLSConfig(ctx context.Context) (*tls.Config, error) {
	cert, err := tls.LoadX509KeyPair(filepath.Join(s.cfg.TLSDir, "server.crt"), filepath.Join(s.cfg.TLSDir, "server.key"))
	if err != nil {
		return nil, fmt.Errorf("opsapi: server certificate: %w", err)
	}
	return &tls.Config{
		MinVersion:   tls.VersionTLS13,
		Certificates: []tls.Certificate{cert},
		ClientAuth:   tls.RequireAndVerifyClientCert,
		ClientCAs:    s.d.CA.Pool(),
		VerifyConnection: func(cs tls.ConnectionState) error {
			if len(cs.PeerCertificates) == 0 {
				return errors.New("no client certificate")
			}
			leaf := cs.PeerCertificates[0]
			if !slices.Contains(leaf.Subject.OrganizationalUnit, pki.ClientOU) || !slices.Contains(leaf.ExtKeyUsage, x509.ExtKeyUsageClientAuth) {
				return errors.New("not an ops device certificate")
			}
			dctx, cancel := context.WithTimeout(ctx, 3*time.Second)
			defer cancel()
			if _, ok := s.deviceBySerial(dctx, pki.SerialHex(leaf.SerialNumber)); !ok {
				return errors.New("device not enrolled or revoked")
			}
			return nil
		},
	}, nil
}

// Serve runs ops-api on the loopback listener until ctx ends.
func (s *Service) Serve(ctx context.Context) error {
	if err := s.cfg.CheckLoopback(); err != nil {
		return err
	}
	tlsCfg, err := s.TLSConfig(ctx)
	if err != nil {
		return err
	}
	ln, err := (&net.ListenConfig{}).Listen(ctx, "tcp", s.cfg.Listen)
	if err != nil {
		return err
	}
	srv := &http.Server{Handler: s.Handler(), TLSConfig: tlsCfg, ReadHeaderTimeout: 10 * time.Second,
		ErrorLog: nil, BaseContext: func(net.Listener) context.Context { return ctx }}
	go func() {
		<-ctx.Done()
		sh, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
		defer cancel()
		_ = srv.Shutdown(sh)
	}()
	s.d.Log.Info("ops-api listening", "addr", ln.Addr().String())
	err = srv.Serve(tls.NewListener(ln, tlsCfg))
	if errors.Is(err, http.ErrServerClosed) {
		return nil
	}
	return err
}

// ---------- routing ----------

// Spec declares a route: who may call it, whether it needs a fresh touch,
// and how it's audited.
type Spec struct {
	Action     string // audit action, e.g. "stores.freeze"
	Perm       Perm
	Reauth     bool   // destructive: needs X-Ops-Reauth for Action:<target>
	Reason     bool   // a reason (≥ 10 chars) is required in the body
	Ticket     bool   // a ticket reference is required too
	TargetType string // audit target type
	TargetArg  string // URL param holding the target id
	Stream     bool   // don't buffer the response (proxies, downloads)
}

type handlerFunc func(w http.ResponseWriter, r *http.Request, o Operator) (any, error)

type bodyMeta struct {
	Reason    string `json:"reason"`
	TicketRef string `json:"ticket_ref"`
}

func clientIP(r *http.Request) string {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		return r.RemoteAddr
	}
	return host
}

// wrap applies permission, re-auth, reason and audit to a handler.
func (s *Service) wrap(spec Spec, h handlerFunc) http.HandlerFunc {
	mutating := func(r *http.Request) bool { return r.Method != http.MethodGet && r.Method != http.MethodHead }
	return func(w http.ResponseWriter, r *http.Request) {
		ctx := r.Context()
		o, _ := operatorFrom(ctx)
		target := ""
		if spec.TargetArg != "" {
			target = chi.URLParam(r, spec.TargetArg)
		}
		var meta bodyMeta
		if mutating(r) && r.Body != nil {
			raw, err := io.ReadAll(io.LimitReader(r.Body, 4<<20))
			if err != nil {
				httpx.WriteError(w, r, errs.Invalid("invalid_body", "Could not read the request body."))
				return
			}
			_ = json.Unmarshal(raw, &meta)
			r.Body = io.NopCloser(bytes.NewReader(raw))
		}
		ev := AuditEvent{OpsUserID: &o.UserID, DeviceID: &o.DeviceID, SessionID: &o.SessionID, Action: spec.Action,
			TargetType: spec.TargetType, TargetID: target, Reason: strings.TrimSpace(meta.Reason), TicketRef: strings.TrimSpace(meta.TicketRef),
			IP: clientIP(r), Details: map[string]any{"method": r.Method, "path": r.URL.Path}}
		deny := func(err error) {
			ev.Outcome = "denied"
			ev.Details["error"] = err.Error()
			if aerr := s.audit.Write(ctx, ev); aerr != nil {
				httpx.WriteError(w, r, errs.Internal(aerr))
				return
			}
			httpx.WriteError(w, r, err)
		}
		if spec.Perm != "" && !o.Can(spec.Perm) {
			deny(errs.Forbidden("ops_permission_denied", "Your role can't do this."))
			return
		}
		if spec.Reason && len([]rune(ev.Reason)) < 10 {
			deny(errs.Invalid("reason_required", "Give a reason (at least 10 characters); it goes in the audit log.",
				errs.FieldError{Field: "reason", Code: "required", Message: "Give a reason (at least 10 characters)."}))
			return
		}
		if spec.Ticket && len(ev.TicketRef) < 2 {
			deny(errs.Invalid("ticket_required", "Link the support ticket.",
				errs.FieldError{Field: "ticket_ref", Code: "required", Message: "Link the support ticket."}))
			return
		}
		if spec.Reauth {
			if err := s.consumeReauth(ctx, o, r, ReauthAction(spec.Action, target)); err != nil {
				deny(err)
				return
			}
		}
		if mutating(r) {
			// No action without an audit row: written before it runs.
			ev.Outcome = "attempt"
			if err := s.audit.Write(ctx, ev); err != nil {
				httpx.WriteError(w, r, errs.Internal(err))
				return
			}
			ev.ID = uuid.Nil
		}
		if spec.Stream {
			ww := middleware.NewWrapResponseWriter(w, r.ProtoMajor)
			out, err := h(ww, r, o)
			s.finish(ww, r, ev, out, err)
			return
		}
		// Reads (and results) are held until their audit row is written.
		buf := &bufferedWriter{header: http.Header{}, status: http.StatusOK}
		out, err := h(buf, r, o)
		s.finish(buf, r, ev, out, err)
		if buf.audited {
			buf.flushTo(w)
		} else {
			httpx.WriteError(w, r, errs.Internal(errors.New("audit write failed")))
		}
	}
}

// finish writes the result and the outcome audit row.
func (s *Service) finish(w http.ResponseWriter, r *http.Request, ev AuditEvent, out any, err error) {
	ev.Outcome = "succeeded"
	if err != nil {
		ev.Outcome = "failed"
		var e *errs.Error
		if errors.As(err, &e) && (e.Kind.HTTPStatus() == http.StatusForbidden || e.Kind.HTTPStatus() == http.StatusUnauthorized) {
			ev.Outcome = "denied"
		}
		ev.Details["error"] = err.Error()
	}
	audited := s.audit.Write(r.Context(), ev) == nil
	if b, ok := w.(*bufferedWriter); ok {
		b.audited = audited
	}
	switch {
	case err != nil:
		httpx.WriteError(w, r, err)
	case out == nil:
		if bw, ok := w.(interface{ Status() int }); !ok || bw.Status() == 0 {
			w.WriteHeader(http.StatusNoContent)
		}
	case out == streamed:
	default:
		httpx.WriteJSON(w, http.StatusOK, out)
	}
}

// streamed: the handler wrote the response itself.
var streamed = &struct{}{}

type bufferedWriter struct {
	header  http.Header
	status  int
	body    bytes.Buffer
	wrote   bool
	audited bool
}

func (b *bufferedWriter) Header() http.Header { return b.header }
func (b *bufferedWriter) Write(p []byte) (int, error) {
	b.wrote = true
	return b.body.Write(p)
}
func (b *bufferedWriter) WriteHeader(code int) { b.status, b.wrote = code, true }
func (b *bufferedWriter) Status() int {
	if !b.wrote {
		return 0
	}
	return b.status
}
func (b *bufferedWriter) flushTo(w http.ResponseWriter) {
	for k, v := range b.header {
		w.Header()[k] = v
	}
	w.WriteHeader(b.status)
	_, _ = w.Write(b.body.Bytes())
}

// ReauthAction is what a re-auth token is bound to.
func ReauthAction(action, target string) string {
	if target == "" {
		return action
	}
	return action + ":" + target
}

// ---------- middleware ----------

// device reads the verified client certificate (the handshake already
// checked it's an active enrolled device).
func (s *Service) device(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.TLS == nil || len(r.TLS.PeerCertificates) == 0 {
			httpx.WriteError(w, r, errs.Unauthenticated("ops_device_required", "Enrolled device required."))
			return
		}
		d, ok := s.deviceBySerial(r.Context(), pki.SerialHex(r.TLS.PeerCertificates[0].SerialNumber))
		if !ok {
			httpx.WriteError(w, r, errs.Unauthenticated("ops_device_required", "Enrolled device required."))
			return
		}
		if s.now().Sub(s.lastSeen(d.ID)) > time.Minute {
			_, _ = s.d.Platform.Exec(r.Context(), `UPDATE ops_devices SET last_seen_at = now() WHERE id = $1`, d.ID)
		}
		next.ServeHTTP(w, r.WithContext(withDevice(r.Context(), d)))
	})
}

func (s *Service) lastSeen(id uuid.UUID) time.Time {
	s.seenMu.Lock()
	defer s.seenMu.Unlock()
	t := s.seen[id]
	s.seen[id] = s.now()
	return t
}

// session requires a signed-in operator on this device.
func (s *Service) session(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		dev, _ := deviceFrom(r.Context())
		token, _ := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
		o, err := s.Session(r.Context(), dev, strings.TrimSpace(token))
		if err != nil {
			httpx.WriteError(w, r, err)
			return
		}
		next.ServeHTTP(w, r.WithContext(withOperator(r.Context(), o)))
	})
}

// Handler is ops-api's HTTP surface.
func (s *Service) Handler() http.Handler {
	r := chi.NewRouter()
	r.Use(middleware.Recoverer, s.device)
	r.Use(func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Cache-Control", "no-store")
			w.Header().Set("X-Content-Type-Options", "nosniff")
			next.ServeHTTP(w, r)
		})
	})
	r.Route("/v1", func(r chi.Router) {
		s.authRoutes(r)
		r.Group(func(r chi.Router) {
			r.Use(s.session)
			s.routes(r)
		})
	})
	return r
}

// readJSON decodes a request body (already size-limited by wrap).
func readJSON(r *http.Request, v any) error {
	dec := json.NewDecoder(r.Body)
	if err := dec.Decode(v); err != nil && !errors.Is(err, io.EOF) {
		return errs.Invalid("invalid_json", "The request body isn't valid JSON.")
	}
	return nil
}

func uuidArg(r *http.Request, name string) (uuid.UUID, error) {
	id, err := uuid.Parse(chi.URLParam(r, name))
	if err != nil {
		return uuid.Nil, errs.NotFound("not_found", "Not found.")
	}
	return id, nil
}

func ensureDir(dir string) error { return os.MkdirAll(dir, 0o700) }

func chiParam(r *http.Request, name string) string { return chi.URLParam(r, name) }

func itoa(n int) string { return strconv.Itoa(n) }
