package analytics

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"

	"github.com/sooquna/sooquna/internal/platform/cache"
	"github.com/sooquna/sooquna/internal/platform/db"
	"github.com/sooquna/sooquna/internal/platform/events"
	"github.com/sooquna/sooquna/internal/platform/httpx"
	"github.com/sooquna/sooquna/internal/platform/ids"
)

// First-party collection: the storefront script posts to /.sooquna/e on the
// store's own domain (not a third-party tracker, so not blocked as often,
// no third-party cookies). Sessions last 30 idle minutes; the visitor id a
// year. Without analytics consent (where the store's banner asks for it)
// nothing is stored in the browser: the session is a daily hash.

const (
	SessionCookie = "_sooquna_s"
	VisitorCookie = "_sooquna_v"
	ConsentCookie = "_sooquna_consent"
	sessionIdle   = 30 * time.Minute
)

// consentRegions need opt-in consent before analytics cookies ("regions").
var consentRegions = map[string]bool{"AT": true, "BE": true, "BG": true, "HR": true, "CY": true, "CZ": true, "DK": true, "EE": true, "FI": true,
	"FR": true, "DE": true, "GR": true, "HU": true, "IE": true, "IT": true, "LV": true, "LT": true, "LU": true, "MT": true, "NL": true, "PL": true,
	"PT": true, "RO": true, "SK": true, "SI": true, "ES": true, "SE": true, "GB": true, "CH": true, "NO": true, "IS": true, "LI": true}

var botRe = regexp.MustCompile(`(?i)bot|crawl|spider|slurp|headless|lighthouse|pagespeed|preview|facebookexternalhit|whatsapp|telegram|python|curl|wget|go-http|java/|okhttp|phantom|puppeteer|playwright|monitor|uptime|pingdom|scan`)

// Event is one thing a shopper did.
type Event struct {
	Type         string         `json:"type"`
	Path         string         `json:"path"`
	URL          string         `json:"url"`
	PageType     string         `json:"page_type"`
	Referrer     string         `json:"referrer"`
	ProductID    string         `json:"product_id"`
	VariantID    string         `json:"variant_id"`
	CollectionID string         `json:"collection_id"`
	Query        string         `json:"query"`
	Quantity     int            `json:"quantity"`
	Value        int64          `json:"value"`
	Currency     string         `json:"currency"`
	Data         map[string]any `json:"data"`
}

var eventTypes = map[string]bool{"page_viewed": true, "product_viewed": true, "collection_viewed": true, "search_submitted": true,
	"cart_viewed": true, "product_added_to_cart": true, "product_removed_from_cart": true, "checkout_started": true,
	"checkout_contact_info_submitted": true, "checkout_shipping_info_submitted": true, "payment_info_submitted": true,
	"checkout_completed": true, "web_vitals": true}

// row is an event ready for the database, with its session's details.
type row struct {
	store    uuid.UUID
	tz       string
	ts       time.Time
	id       uuid.UUID
	session  uuid.UUID
	visitor  *uuid.UUID
	newSess  bool
	returner bool
	ev       Event
	meta     sessionMeta
}

type sessionMeta struct {
	landing, referrer, refHost                  string
	source, medium, campaign, term, content     string
	channel, device, browser, os, country, city string
	locale                                      string
}

// visitorOf reads (or starts) the shopper's session and visitor; it sets
// the cookies on w when consent allows them.
func (s *Service) visitorOf(w http.ResponseWriter, r *http.Request, allowCookies bool) (session uuid.UUID, visitor *uuid.UUID, isNew, returning bool) {
	now := time.Now()
	if !allowCookies {
		h := sha256.Sum256([]byte(current(r.Context()).ID.String() + "|" + httpx.ClientIP(r, s.cfg.ClientIPSource).String() + "|" + r.UserAgent() + "|" + now.UTC().Format("2006-01-02")))
		id, _ := uuid.FromBytes(h[:16])
		return id, nil, false, false
	}
	if c, err := r.Cookie(VisitorCookie); err == nil {
		if id, err := uuid.Parse(c.Value); err == nil {
			visitor = &id
			returning = true
		}
	}
	if visitor == nil {
		id := ids.New()
		visitor = &id
	}
	if c, err := r.Cookie(SessionCookie); err == nil {
		if sid, last, ok := strings.Cut(c.Value, "."); ok {
			if id, err := uuid.Parse(sid); err == nil {
				if t, err := strconv.ParseInt(last, 10, 64); err == nil && now.Sub(time.Unix(t, 0)) < sessionIdle {
					session = id
				}
			}
		}
	}
	if session == uuid.Nil {
		session, isNew = ids.New(), true
	}
	if w != nil {
		http.SetCookie(w, &http.Cookie{Name: SessionCookie, Value: session.String() + "." + strconv.FormatInt(now.Unix(), 10), Path: "/",
			MaxAge: int(sessionIdle.Seconds()), Secure: true, HttpOnly: true, SameSite: http.SameSiteLaxMode})
		http.SetCookie(w, &http.Cookie{Name: VisitorCookie, Value: visitor.String(), Path: "/", MaxAge: 365 * 24 * 3600, Secure: true,
			HttpOnly: true, SameSite: http.SameSiteLaxMode})
	}
	return session, visitor, isNew, returning && isNew
}

// SessionOf is the shopper's analytics session (checkout attribution).
func SessionOf(r *http.Request) *uuid.UUID {
	c, err := r.Cookie(SessionCookie)
	if err != nil {
		return nil
	}
	sid, _, _ := strings.Cut(c.Value, ".")
	id, err := uuid.Parse(sid)
	if err != nil {
		return nil
	}
	return &id
}

// consentAllows: analytics cookies are fine for this visitor (no banner
// applies, or they accepted analytics).
func (s *Service) consentAllows(r *http.Request, mode string) bool {
	if c, err := r.Cookie(ConsentCookie); err == nil {
		return strings.Contains(c.Value, "a1")
	}
	switch mode {
	case "always":
		return false
	case "regions":
		return !consentRegions[strings.ToUpper(r.Header.Get("CF-IPCountry"))]
	}
	return true
}

func (s *Service) consentMode(ctx context.Context) string {
	key := consentKey(current(ctx).ID)
	if s.rc != nil {
		if v, err := s.rc.Get(ctx, key).Result(); err == nil {
			return v
		}
	}
	mode := "regions"
	_ = s.inStore(ctx, func(tx db.TenantTx) error {
		st, err := loadSettings(ctx, tx)
		mode = st.ConsentBanner
		return err
	})
	if s.rc != nil {
		_ = s.rc.Set(ctx, key, mode, time.Minute).Err()
	}
	return mode
}

func isBot(r *http.Request) bool {
	if botRe.MatchString(r.UserAgent()) || r.UserAgent() == "" {
		return true
	}
	if v := r.Header.Get("CF-Bot-Score"); v != "" {
		if n, err := strconv.Atoi(v); err == nil && n < 30 {
			return true
		}
	}
	return false
}

// httpCollect is POST /.sooquna/e: a batch of events from the storefront
// script (sendBeacon posts text/plain; that's fine).
func (s *Service) httpCollect(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if isBot(r) {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	raw, err := io.ReadAll(io.LimitReader(r.Body, 64<<10))
	if err != nil {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	var in struct {
		Events []Event `json:"events"`
	}
	if json.Unmarshal(raw, &in) != nil || len(in.Events) == 0 {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	if len(in.Events) > 50 {
		in.Events = in.Events[:50]
	}
	ctx := r.Context()
	if s.limited(ctx, r) {
		w.WriteHeader(http.StatusTooManyRequests)
		return
	}
	allow := s.consentAllows(r, s.consentMode(ctx))
	session, visitor, isNew, returning := s.visitorOf(w, r, allow)
	first := true
	for _, e := range in.Events {
		if !eventTypes[e.Type] || strings.HasPrefix(e.Type, "checkout_") {
			continue // checkout events are recorded by the server
		}
		s.enqueue(r, e, session, visitor, isNew && first, returning)
		first = false
	}
	w.WriteHeader(http.StatusNoContent)
}

// limited caps one visitor's events (a runaway page can't flood us).
func (s *Service) limited(ctx context.Context, r *http.Request) bool {
	if s.rc == nil {
		return false
	}
	key := cache.GlobalKey("rl", "collect", current(ctx).ID.String(), httpx.ClientIP(r, s.cfg.ClientIPSource).String(), time.Now().Format("1504"))
	n, err := s.rc.Incr(ctx, key).Result()
	if err == nil && n == 1 {
		_ = s.rc.Expire(ctx, key, 2*time.Minute).Err()
	}
	return err == nil && n > 600
}

// Track records a server-side event for the request's shopper (cart and
// checkout steps: exact even when the script is blocked).
func (s *Service) Track(w http.ResponseWriter, r *http.Request, e Event) {
	if s == nil || !eventTypes[e.Type] || (r.UserAgent() != "" && isBot(r)) {
		return
	}
	ctx := r.Context()
	if _, ok := tenancyStore(ctx); !ok {
		return
	}
	allow := s.consentAllows(r, s.consentMode(ctx))
	session, visitor, isNew, returning := s.visitorOf(w, r, allow)
	if e.Path == "" {
		e.Path = r.URL.Path
	}
	s.enqueue(r, e, session, visitor, isNew, returning)
}

func (s *Service) enqueue(r *http.Request, e Event, session uuid.UUID, visitor *uuid.UUID, isNew, returning bool) {
	sc := current(r.Context())
	e.Path = clip(e.Path, 500)
	e.Query = clip(e.Query, 200)
	if e.Quantity < 0 || e.Quantity > 10000 {
		e.Quantity = 0
	}
	if e.Value < 0 || e.Value > 1e12 {
		e.Value = 0
	}
	rw := row{store: sc.ID, tz: sc.Timezone, ts: time.Now().UTC(), id: ids.New(), session: session, visitor: visitor, newSess: isNew, returner: returning, ev: e}
	rw.meta = s.meta(r, e)
	s.batch.add(rw)
	s.live(r.Context(), sc.ID, rw)
}

func clip(s string, n int) string {
	if len(s) > n {
		return s[:n]
	}
	return s
}

// meta: where the session came from and on what (taken from its first event).
func (s *Service) meta(r *http.Request, e Event) sessionMeta {
	m := sessionMeta{landing: e.Path, referrer: clip(e.Referrer, 500), country: strings.ToUpper(r.Header.Get("CF-IPCountry")),
		city: clip(r.Header.Get("CF-IPCity"), 80)}
	if m.country == "XX" || m.country == "T1" {
		m.country = ""
	}
	if u, err := url.Parse(e.URL); err == nil {
		q := u.Query()
		m.source, m.medium, m.campaign = clip(q.Get("utm_source"), 120), clip(q.Get("utm_medium"), 120), clip(q.Get("utm_campaign"), 160)
		m.term, m.content = clip(q.Get("utm_term"), 120), clip(q.Get("utm_content"), 120)
		if q.Get("gclid") != "" && m.source == "" {
			m.source, m.medium = "google", "cpc"
		}
		if q.Get("fbclid") != "" && m.source == "" {
			m.source, m.medium = "facebook", "social"
		}
		if q.Get("ttclid") != "" && m.source == "" {
			m.source, m.medium = "tiktok", "paid_social"
		}
		if q.Get("ScCid") != "" && m.source == "" {
			m.source, m.medium = "snapchat", "paid_social"
		}
	}
	if ref, err := url.Parse(m.referrer); err == nil && ref.Host != "" && !strings.EqualFold(ref.Hostname(), hostOnly(r.Host)) {
		m.refHost = strings.TrimPrefix(strings.ToLower(ref.Hostname()), "www.")
	} else {
		m.referrer = ""
	}
	m.channel = channelOf(m)
	m.device, m.browser, m.os = parseUA(r.UserAgent())
	m.locale = clip(r.Header.Get("Accept-Language"), 5)
	if i := strings.IndexAny(m.locale, ",;"); i > 0 {
		m.locale = m.locale[:i]
	}
	return m
}

func hostOnly(h string) string {
	if i := strings.LastIndex(h, ":"); i > 0 {
		return h[:i]
	}
	return h
}

var searchHosts = []string{"google.", "bing.", "yahoo.", "duckduckgo.", "yandex.", "baidu.", "ecosia.", "naver."}
var socialHosts = []string{"facebook.", "instagram.", "t.co", "twitter.", "x.com", "tiktok.", "snapchat.", "linkedin.", "pinterest.", "youtube.", "reddit.", "l.facebook", "lm.facebook"}

// channelOf groups a session's source the way merchants think about it.
func channelOf(m sessionMeta) string {
	med := strings.ToLower(m.medium)
	src := strings.ToLower(m.source + " " + m.refHost)
	switch {
	case med == "email" || strings.Contains(src, "mail."):
		return "email"
	case strings.Contains(src, "whatsapp") || strings.Contains(src, "wa.me"):
		return "whatsapp"
	case med == "sms":
		return "sms"
	case med == "cpc" || med == "ppc" || med == "paid_search" || med == "paidsearch":
		return "paid_search"
	case med == "paid_social" || med == "paidsocial" || (med == "cpc" && containsAny(src, socialHosts)):
		return "paid_social"
	case med == "social" || containsAny(src, socialHosts):
		return "social"
	case containsAny(src, searchHosts):
		return "organic_search"
	case m.refHost != "" || m.source != "":
		return "referral"
	}
	return "direct"
}

func containsAny(s string, list []string) bool {
	for _, x := range list {
		if strings.Contains(s, x) {
			return true
		}
	}
	return false
}

// parseUA: device class, browser and OS (enough for reports).
func parseUA(ua string) (device, browser, os string) {
	l := strings.ToLower(ua)
	switch {
	case strings.Contains(l, "ipad") || strings.Contains(l, "tablet") || (strings.Contains(l, "android") && !strings.Contains(l, "mobile")):
		device = "tablet"
	case strings.Contains(l, "mobi") || strings.Contains(l, "iphone") || strings.Contains(l, "android"):
		device = "mobile"
	default:
		device = "desktop"
	}
	switch {
	case strings.Contains(l, "edg/"):
		browser = "Edge"
	case strings.Contains(l, "opr/") || strings.Contains(l, "opera"):
		browser = "Opera"
	case strings.Contains(l, "samsungbrowser"):
		browser = "Samsung Internet"
	case strings.Contains(l, "chrome/") || strings.Contains(l, "crios/"):
		browser = "Chrome"
	case strings.Contains(l, "firefox/") || strings.Contains(l, "fxios/"):
		browser = "Firefox"
	case strings.Contains(l, "safari/"):
		browser = "Safari"
	default:
		browser = "Other"
	}
	switch {
	case strings.Contains(l, "iphone") || strings.Contains(l, "ipad") || strings.Contains(l, "ios"):
		os = "iOS"
	case strings.Contains(l, "android"):
		os = "Android"
	case strings.Contains(l, "windows"):
		os = "Windows"
	case strings.Contains(l, "mac os") || strings.Contains(l, "macintosh"):
		os = "macOS"
	case strings.Contains(l, "linux"):
		os = "Linux"
	default:
		os = "Other"
	}
	return
}

// ---------- the write buffer ----------

// batcher collects events in memory and writes them every second (or every
// 1000), so the collector answers at once and the database sees few,
// large writes. A crash loses at most a second of analytics.
type batcher struct {
	s    *Service
	mu   sync.Mutex
	rows []row
	wake chan struct{}
	stop chan struct{}
	done chan struct{}
}

func newBatcher(s *Service) *batcher {
	return &batcher{s: s, wake: make(chan struct{}, 1), stop: make(chan struct{}), done: make(chan struct{})}
}

func (b *batcher) add(r row) {
	b.mu.Lock()
	if len(b.rows) < 200000 { // shed load rather than run out of memory
		b.rows = append(b.rows, r)
	}
	n := len(b.rows)
	b.mu.Unlock()
	if n >= 1000 {
		select {
		case b.wake <- struct{}{}:
		default:
		}
	}
}

// Run writes buffered events until ctx ends (storefront process).
func (s *Service) Run(ctx context.Context) {
	t := time.NewTicker(time.Second)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			_ = s.Flush(context.WithoutCancel(ctx))
			return
		case <-t.C:
		case <-s.batch.wake:
		}
		_ = s.Flush(ctx)
	}
}

// Flush writes what's buffered now (tests, shutdown); it reports the
// first failure (the rest are still tried).
func (s *Service) Flush(ctx context.Context) error {
	b := s.batch
	b.mu.Lock()
	rows := b.rows
	b.rows = nil
	b.mu.Unlock()
	if len(rows) == 0 {
		return nil
	}
	var first error
	byStore := map[uuid.UUID][]row{}
	for _, r := range rows {
		byStore[r.store] = append(byStore[r.store], r)
	}
	for store, list := range byStore {
		if err := s.write(ctx, store, list); err != nil {
			s.log.WarnContext(ctx, "analytics write failed", "store", store, "events", len(list), "error", err)
			if first == nil {
				first = err
			}
		}
	}
	return first
}

func (s *Service) write(ctx context.Context, store uuid.UUID, list []row) error {
	return s.tdb.WithStore(ctx, store, func(tx db.TenantTx) error {
		// Server-side cart events know the variant; find its product.
		var variants []uuid.UUID
		for _, r := range list {
			if r.ev.ProductID == "" && r.ev.VariantID != "" {
				if id, err := uuid.Parse(r.ev.VariantID); err == nil {
					variants = append(variants, id)
				}
			}
		}
		if len(variants) > 0 {
			rows, err := tx.Query(ctx, `SELECT id::text, product_id::text FROM variants WHERE id = ANY($1)`, variants)
			if err != nil {
				return err
			}
			product := map[string]string{}
			for rows.Next() {
				var v, p string
				if rows.Scan(&v, &p) == nil {
					product[v] = p
				}
			}
			rows.Close()
			for i := range list {
				if list[i].ev.ProductID == "" {
					list[i].ev.ProductID = product[list[i].ev.VariantID]
				}
			}
		}
		// One multi-row insert from column arrays (COPY isn't allowed under
		// row-level security).
		n := len(list)
		var (
			tss                      = make([]time.Time, n)
			idsCol, sessionIDs       = make([]uuid.UUID, n), make([]uuid.UUID, n)
			visitors, products       = make([]*uuid.UUID, n), make([]*uuid.UUID, n)
			variantsCol, collections = make([]*uuid.UUID, n), make([]*uuid.UUID, n)
			types, paths, pageTypes  = make([]string, n), make([]string, n), make([]string, n)
			queries, currencies      = make([]*string, n), make([]*string, n)
			quantities               = make([]*int32, n)
			values                   = make([]*int64, n)
			datas                    = make([]string, n)
		)
		for i, r := range list {
			e := r.ev
			data, _ := json.Marshal(e.Data)
			if e.Data == nil {
				data = []byte("{}")
			}
			tss[i], idsCol[i], sessionIDs[i], visitors[i] = r.ts, r.id, r.session, r.visitor
			types[i], paths[i], pageTypes[i], datas[i] = e.Type, e.Path, clip(e.PageType, 40), string(data)
			products[i], variantsCol[i], collections[i] = uuidPtr(e.ProductID), uuidPtr(e.VariantID), uuidPtr(e.CollectionID)
			if e.Query != "" {
				q := e.Query
				queries[i] = &q
			}
			if e.Currency != "" {
				c := clip(e.Currency, 3)
				currencies[i] = &c
			}
			if e.Quantity != 0 {
				q := int32(e.Quantity) //nolint:gosec // bounded above
				quantities[i] = &q
			}
			if e.Value != 0 {
				v := e.Value
				values[i] = &v
			}
		}
		if _, err := tx.Exec(ctx, `INSERT INTO analytics_events (store_id, ts, id, session_id, visitor_id, type, path, page_type, product_id, variant_id,
			  collection_id, search_query, quantity, value, currency, data)
			SELECT $1, * FROM unnest($2::timestamptz[], $3::uuid[], $4::uuid[], $5::uuid[], $6::text[], $7::text[], $8::text[], $9::uuid[], $10::uuid[],
			  $11::uuid[], $12::text[], $13::int[], $14::bigint[], $15::text[], $16::jsonb[])`,
			store, tss, idsCol, sessionIDs, visitors, types, paths, pageTypes, products, variantsCol, collections, queries, quantities, values, currencies, datas); err != nil {
			return err
		}
		// Sessions: one upsert per session in the batch.
		type agg struct {
			first                     row
			last                      time.Time
			views, events             int
			cart, checkout, completed bool
			order                     *uuid.UUID
		}
		sessions := map[uuid.UUID]*agg{}
		var order []uuid.UUID
		for _, r := range list {
			a := sessions[r.session]
			if a == nil {
				a = &agg{first: r}
				sessions[r.session] = a
				order = append(order, r.session)
			}
			if r.newSess {
				a.first = r
			}
			a.last = r.ts
			a.events++
			switch r.ev.Type {
			case "page_viewed":
				a.views++
			case "product_added_to_cart":
				a.cart = true
			case "checkout_started", "checkout_contact_info_submitted", "checkout_shipping_info_submitted", "payment_info_submitted":
				a.checkout = true
			case "checkout_completed":
				a.checkout, a.completed = true, true
				if id, err := uuid.Parse(str(r.ev.Data["order_id"])); err == nil {
					a.order = &id
				}
			}
		}
		for _, id := range order {
			a := sessions[id]
			m, f := a.first.meta, a.first
			day := f.ts.In(location(f.tz)).Format("2006-01-02")
			if _, err := tx.Exec(ctx, `INSERT INTO analytics_sessions (store_id, id, visitor_id, started_at, last_seen_at, day, landing_path, referrer, referrer_host,
				  utm_source, utm_medium, utm_campaign, utm_term, utm_content, channel, device, browser, os, country, city, locale, is_returning, pageviews, events,
				  added_to_cart, reached_checkout, converted, order_id)
				VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15, $16, $17, $18, $19, $20, $21, $22, $23, $24, $25, $26, $27, $28)
				ON CONFLICT (store_id, id) DO UPDATE SET last_seen_at = greatest(analytics_sessions.last_seen_at, excluded.last_seen_at),
				  pageviews = analytics_sessions.pageviews + excluded.pageviews, events = analytics_sessions.events + excluded.events,
				  added_to_cart = analytics_sessions.added_to_cart OR excluded.added_to_cart,
				  reached_checkout = analytics_sessions.reached_checkout OR excluded.reached_checkout,
				  converted = analytics_sessions.converted OR excluded.converted, order_id = coalesce(excluded.order_id, analytics_sessions.order_id)`,
				store, id, f.visitor, f.ts, a.last, day, m.landing, m.referrer, m.refHost, m.source, m.medium, m.campaign, m.term, m.content, m.channel,
				m.device, m.browser, m.os, m.country, m.city, m.locale, f.returner, a.views, a.events, a.cart, a.checkout, a.completed, a.order); err != nil {
				return err
			}
		}
		return nil
	})
}

func str(v any) string {
	s, _ := v.(string)
	return s
}

func uuidPtr(s string) *uuid.UUID {
	if id, err := uuid.Parse(s); err == nil {
		return &id
	}
	return nil
}

// ---------- live view ----------

// live keeps the last 10 minutes in sorted sets (members expire by score)
// and nudges open live views at most every 2 seconds.
func (s *Service) live(ctx context.Context, store uuid.UUID, r row) {
	if s.rc == nil {
		return
	}
	k := cache.ForStore(store)
	now := float64(time.Now().Unix())
	pipe := s.rc.Pipeline()
	pipe.ZAdd(ctx, k.Key("live", "visitors"), redisZ(now, r.session.String()))
	if r.meta.country != "" {
		pipe.ZAdd(ctx, k.Key("live", "geo"), redisZ(now, r.session.String()+"|"+r.meta.country+"|"+r.meta.city))
	}
	switch r.ev.Type {
	case "product_added_to_cart":
		pipe.ZAdd(ctx, k.Key("live", "carts"), redisZ(now, r.session.String()))
	case "checkout_started", "checkout_contact_info_submitted", "checkout_shipping_info_submitted", "payment_info_submitted":
		pipe.ZAdd(ctx, k.Key("live", "checkout"), redisZ(now, r.session.String()))
	case "checkout_completed":
		pipe.ZAdd(ctx, k.Key("live", "purchased"), redisZ(now, r.session.String()))
	}
	for _, name := range []string{"visitors", "geo", "carts", "checkout", "purchased"} {
		pipe.ZRemRangeByScore(ctx, k.Key("live", name), "-inf", strconv.FormatFloat(now-600, 'f', 0, 64))
		pipe.Expire(ctx, k.Key("live", name), 15*time.Minute)
	}
	_, _ = pipe.Exec(ctx)
	if ok, err := s.rc.SetNX(ctx, k.Key("live", "tick"), "1", 2*time.Second).Result(); err == nil && ok {
		_ = events.Publish(ctx, s.rc, store, "analytics.live", map[string]string{"type": r.ev.Type})
	}
}

func consentKey(store uuid.UUID) string { return cache.ForStore(store).Key("analytics_consent") }
