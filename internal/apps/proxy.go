package apps

// App proxy (specs-v2/43): /apps/<subpath>/… on the store's own domain is
// forwarded to the URL the app's manifest names, with a signed query so the
// app knows which store (and which signed-in customer) is asking. Cookies
// never pass either way.

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sooquna/sooquna/internal/platform/db"
	"github.com/sooquna/sooquna/internal/platform/netsafe"
	"github.com/sooquna/sooquna/internal/platform/ratelimit"
)

const (
	proxyTimeout  = 10 * time.Second
	proxyMaxBody  = 5 << 20
	proxyPrefix   = "/apps/"
	proxyRequests = 600 // a store's proxied requests per minute
)

// CustomerOf is the signed-in customer of a storefront request (nil if none).
type CustomerOf func(r *http.Request) *uuid.UUID

// ProxyMiddleware serves app proxies on the storefront. Sooquna's own
// pages under /apps/ (wishlist, reviews, back-in-stock…) keep their paths:
// their names are reserved (an app can't declare them), and a path no
// installed app declares goes on to the storefront's routes.
func (s *Service) ProxyMiddleware(customer CustomerOf) func(http.Handler) http.Handler {
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			rest, ok := strings.CutPrefix(r.URL.Path, proxyPrefix)
			if !ok {
				next.ServeHTTP(w, r)
				return
			}
			subpath, _, _ := strings.Cut(rest, "/")
			if subpath == "" || slices.Contains(reservedSubpaths, subpath) || !subpathRe.MatchString(subpath) {
				next.ServeHTTP(w, r)
				return
			}
			if !s.httpProxy(w, r, subpath, customer) {
				next.ServeHTTP(w, r)
			}
		})
	}
}

type proxyTarget struct {
	url      string
	partner  uuid.UUID
	clientID string
}

// proxyFor finds the installed app whose version declares the subpath.
func (s *Service) proxyFor(ctx context.Context, tx db.TenantTx, subpath string) (*proxyTarget, error) {
	rows, err := tx.Query(ctx, `SELECT partner_app_id, app_version_id FROM apps
		WHERE status = 'active' AND partner_app_id IS NOT NULL AND app_version_id IS NOT NULL`)
	if err != nil {
		return nil, err
	}
	type inst struct{ partner, version uuid.UUID }
	list, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (inst, error) {
		var i inst
		return i, r.Scan(&i.partner, &i.version)
	})
	if err != nil {
		return nil, err
	}
	for _, i := range list {
		m, err := s.installedManifest(ctx, &i.version)
		if err != nil {
			return nil, err
		}
		if m == nil || m.AppProxy == nil || m.AppProxy.Subpath != subpath {
			continue
		}
		var clientID string
		var disabled bool
		err = s.platform.QueryRow(ctx, `SELECT client_id, disabled_at IS NOT NULL FROM partner_apps WHERE id = $1`, i.partner).Scan(&clientID, &disabled)
		if errors.Is(err, pgx.ErrNoRows) || disabled {
			continue
		}
		if err != nil {
			return nil, err
		}
		return &proxyTarget{url: m.AppProxy.URL, partner: i.partner, clientID: clientID}, nil
	}
	return nil, nil
}

// ProxySignature signs an app proxy query: hex HMAC-SHA256, with the app's
// client secret, of the parameters sorted by name as name=value (several
// values joined with commas), concatenated without separators.
func ProxySignature(secret string, q url.Values) string {
	keys := make([]string, 0, len(q))
	for k := range q {
		if k != "signature" {
			keys = append(keys, k)
		}
	}
	slices.Sort(keys)
	var b strings.Builder
	for _, k := range keys {
		b.WriteString(k + "=" + strings.Join(q[k], ","))
	}
	m := hmac.New(sha256.New, []byte(secret))
	m.Write([]byte(b.String()))
	return hex.EncodeToString(m.Sum(nil))
}

func (s *Service) proxyClient() *netsafe.Client {
	return netsafe.New(netsafe.Options{Timeout: proxyTimeout, NoRedirects: true, AllowPrivate: s.allowPrivate, AnyPort: s.allowPrivate,
		TLS: s.testTLS})
}

// httpProxy answers for the app that declares subpath; false if none does.
func (s *Service) httpProxy(w http.ResponseWriter, r *http.Request, subpath string, customer CustomerOf) bool {
	ctx := r.Context()
	sc := current(ctx)
	if sc.ID == uuid.Nil {
		return false
	}
	var t *proxyTarget
	err := s.tdb.WithStore(ctx, sc.ID, func(tx db.TenantTx) error {
		var err error
		t, err = s.proxyFor(ctx, tx, subpath)
		return err
	})
	if err != nil {
		s.log.WarnContext(ctx, "app proxy", "error", err)
		http.Error(w, "The app isn't responding.", http.StatusBadGateway)
		return true
	}
	if t == nil {
		return false
	}
	if s.limiter != nil {
		if res, err := s.limiter.Allow(ctx, "app_proxy:"+sc.ID.String(), ratelimit.PerMinute(proxyRequests, proxyRequests/4)); err == nil && !res.Allowed {
			w.Header().Set("Retry-After", "60")
			http.Error(w, "Too many requests.", http.StatusTooManyRequests)
			return true
		}
	}
	secret, err := s.partnerSecret(ctx, t.partner)
	if err != nil {
		http.Error(w, "The app isn't responding.", http.StatusBadGateway)
		return true
	}
	// The target: the app's URL plus whatever follows /apps/<subpath>.
	rest := strings.TrimPrefix(r.URL.Path, proxyPrefix+subpath)
	target, err := url.Parse(strings.TrimRight(t.url, "/") + rest)
	if err != nil {
		http.Error(w, "The app isn't responding.", http.StatusBadGateway)
		return true
	}
	q := r.URL.Query()
	for _, k := range []string{"shop", "store_id", "path_prefix", "timestamp", "logged_in_customer_id", "signature"} {
		q.Del(k) // set by the platform only
	}
	q.Set("shop", sc.Handle)
	q.Set("store_id", sc.ID.String())
	q.Set("path_prefix", proxyPrefix+subpath)
	q.Set("timestamp", strconv.FormatInt(s.now().Unix(), 10))
	q.Set("logged_in_customer_id", "")
	if customer != nil {
		if id := customer(r); id != nil {
			q.Set("logged_in_customer_id", id.String())
		}
	}
	q.Set("signature", ProxySignature(secret, q))
	target.RawQuery = q.Encode()

	var body io.Reader
	if r.Body != nil && r.Method != http.MethodGet && r.Method != http.MethodHead {
		b, err := io.ReadAll(http.MaxBytesReader(w, r.Body, proxyMaxBody))
		if err != nil {
			http.Error(w, "The request is too large.", http.StatusRequestEntityTooLarge)
			return true
		}
		body = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, r.Method, target.String(), body) //nolint:gosec // G704: sent through netsafe (public addresses only, checked at every dial)
	if err != nil {
		http.Error(w, "The app isn't responding.", http.StatusBadGateway)
		return true
	}
	for _, h := range []string{"Accept", "Accept-Language", "Content-Type", "User-Agent", "If-None-Match", "If-Modified-Since"} {
		if v := r.Header.Get(h); v != "" {
			req.Header.Set(h, v)
		}
	}
	req.Header.Set("X-Forwarded-Host", r.Host)
	req.Header.Set("X-Sooquna-Shop", sc.Handle)
	resp, err := s.proxyClient().Do(req)
	if err != nil {
		s.log.InfoContext(ctx, "app proxy: upstream", "client_id", t.clientID, "error", err)
		http.Error(w, "The app isn't responding.", http.StatusBadGateway)
		return true
	}
	defer resp.Body.Close()
	out, err := io.ReadAll(io.LimitReader(resp.Body, proxyMaxBody+1))
	if err != nil || len(out) > proxyMaxBody {
		http.Error(w, "The app's answer is too large.", http.StatusBadGateway)
		return true
	}
	h := w.Header()
	for _, k := range []string{"Content-Type", "Cache-Control", "ETag", "Last-Modified", "Content-Language"} {
		if v := resp.Header.Get(k); v != "" {
			h.Set(k, v)
		}
	}
	// A redirect stays on the store's domain or goes to https.
	if loc := resp.Header.Get("Location"); loc != "" {
		if u, err := url.Parse(loc); err == nil && (u.Host == "" && strings.HasPrefix(loc, "/") && !strings.HasPrefix(loc, "//") || u.Scheme == "https") {
			h.Set("Location", loc)
		}
	}
	h.Set("X-Content-Type-Options", "nosniff")
	// The app's page can't run as the store (its cookies, its checkout).
	h.Set("Content-Security-Policy", "sandbox allow-scripts allow-forms allow-popups allow-top-navigation-by-user-activation")
	w.WriteHeader(resp.StatusCode)
	_, _ = w.Write(out)
	return true
}
