// Package domains is per-store domain management (specs 22): the platform
// subdomain, connecting custom domains (DNS instructions, verification,
// ownership proof), certificates through the Provisioner, the primary
// domain and redirects, and a daily health check.
package domains

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/redis/go-redis/v9"
	"github.com/riverqueue/river"

	"github.com/sooquna/sooquna/internal/audit"
	"github.com/sooquna/sooquna/internal/authz"
	"github.com/sooquna/sooquna/internal/notify"
	"github.com/sooquna/sooquna/internal/outbox"
	"github.com/sooquna/sooquna/internal/platform/cache"
	"github.com/sooquna/sooquna/internal/platform/crypto"
	"github.com/sooquna/sooquna/internal/platform/db"
	"github.com/sooquna/sooquna/internal/platform/errs"
	"github.com/sooquna/sooquna/internal/platform/events"
	"github.com/sooquna/sooquna/internal/platform/ids"
	"github.com/sooquna/sooquna/internal/platform/jobs"
	"github.com/sooquna/sooquna/internal/store"
	"github.com/sooquna/sooquna/internal/store/storedb"
	"github.com/sooquna/sooquna/internal/tenancy"
)

type Config struct {
	StorefrontDomain string // sooquna.store
	StorefrontPort   string // local only
	AdminURL         string
	IngressIPv4      []string // where apex domains point (A)
	IngressIPv6      []string
	CNAMETarget      string // where subdomains point; default shops.{StorefrontDomain}
	DNSServers       []string
	// WarmupInsecure trusts the local Caddy CA during SSL warm-up.
	WarmupInsecure bool
}

const (
	maxDomains     = 20
	verifyFor      = 72 * time.Hour
	disconnectWait = 7 * 24 * time.Hour
	handleEvery    = 30 * 24 * time.Hour
	handleReserved = 90 * 24 * time.Hour
)

type Service struct {
	cfg      Config
	platform *pgxpool.Pool // sooquna_platform: domains_index and stores (02)
	tdb      *db.TenantDB
	rc       redis.Cmdable
	jobs     *jobs.Client
	stores   *tenancy.Resolver
	notify   *notify.Service
	events   outbox.Emitter
	dns      DNS
	prov     Provisioner
	blocks   DomainBlocklist
	log      *slog.Logger
}

// DomainBlocklist is the trust team's domain blocklist (31), and the
// reputation check of newly connected domains (34 T7).
type DomainBlocklist interface {
	DomainBlocked(ctx context.Context, host string) bool
	ScreenDomain(ctx context.Context, storeID uuid.UUID, host string)
}

func (s *Service) SetBlocklist(b DomainBlocklist) { s.blocks = b }

func NewService(cfg Config, platform *pgxpool.Pool, tdb *db.TenantDB, rc redis.Cmdable, jc *jobs.Client, stores *tenancy.Resolver,
	n *notify.Service, log *slog.Logger) *Service {
	nonEmpty := func(xs []string) []string {
		return slices.DeleteFunc(slices.Clone(xs), func(x string) bool { return strings.TrimSpace(x) == "" })
	}
	cfg.IngressIPv4, cfg.IngressIPv6, cfg.DNSServers = nonEmpty(cfg.IngressIPv4), nonEmpty(cfg.IngressIPv6), nonEmpty(cfg.DNSServers)
	if cfg.CNAMETarget == "" && cfg.StorefrontDomain != "" {
		cfg.CNAMETarget = "shops." + cfg.StorefrontDomain
	}
	return &Service{cfg: cfg, platform: platform, tdb: tdb, rc: rc, jobs: jc, stores: stores, notify: n, events: outbox.Emitter{Jobs: jc},
		dns: NewNetDNS(cfg.DNSServers), prov: CaddyOnDemand{Port: cfg.StorefrontPort, Insecure: cfg.WarmupInsecure}, log: log}
}

// SetDNS and SetProvisioner replace the network parts (tests).
func (s *Service) SetDNS(d DNS)                 { s.dns = d }
func (s *Service) SetProvisioner(p Provisioner) { s.prov = p }

var (
	ErrNotFound        = errs.NotFound("domain_not_found", "Domain not found.")
	ErrVersionConflict = errs.Conflict("version_conflict", "This was changed by someone else. Reload to see the changes.")
	ErrPlatform        = errs.Conflict("platform_domain", "Your store's own address can't be removed.")
	ErrPrimary         = errs.Conflict("primary_domain", "Choose another primary domain before removing this one.")
	ErrNotConnected    = errs.Conflict("domain_not_connected", "Connect the domain before making it primary.")
)

func fieldErr(field, code, msg string) error {
	return errs.Invalid("invalid_"+code, msg, errs.FieldError{Field: field, Code: code, Message: msg})
}

func current(ctx context.Context) tenancy.StoreContext {
	sc, _ := tenancy.FromContext(ctx)
	return sc
}

// ---------- model ----------

type Domain struct {
	ID                uuid.UUID  `json:"id"`
	Hostname          string     `json:"hostname"`
	Kind              string     `json:"kind"`
	IsPrimary         bool       `json:"is_primary"`
	RedirectToPrimary bool       `json:"redirect_to_primary"`
	MarketID          *uuid.UUID `json:"market_id"`
	NeedsTXT          bool       `json:"needs_txt"`
	VerifiedAt        *time.Time `json:"verified_at"`
	DNSStatus         string     `json:"dns_status"`
	SSLStatus         string     `json:"ssl_status"`
	SSLExpiresAt      *time.Time `json:"ssl_expires_at"`
	LastCheckedAt     *time.Time `json:"last_checked_at"`
	LastError         string     `json:"last_error"`
	Found             Found      `json:"found"`
	ReservedUntil     *time.Time `json:"reserved_until,omitempty"`
	CreatedAt         time.Time  `json:"created_at"`
	Version           int        `json:"version"`
	// Status is the one-word state the admin shows.
	Status   string `json:"status"` // connected | pending | ssl_pending | misconfigured | proxied | disconnected | redirect_only
	token    string
	misSince *time.Time
}

const cols = `id, hostname, kind, is_primary, redirect_to_primary, market_id, needs_txt, verified_at, dns_status, ssl_status, ssl_expires_at,
	last_checked_at, last_error, dns_found, reserved_until, created_at, version, verification_token, misconfigured_since`

func scan(r pgx.Row) (Domain, error) {
	var d Domain
	var found []byte
	err := r.Scan(&d.ID, &d.Hostname, &d.Kind, &d.IsPrimary, &d.RedirectToPrimary, &d.MarketID, &d.NeedsTXT, &d.VerifiedAt, &d.DNSStatus,
		&d.SSLStatus, &d.SSLExpiresAt, &d.LastCheckedAt, &d.LastError, &found, &d.ReservedUntil, &d.CreatedAt, &d.Version, &d.token, &d.misSince)
	_ = json.Unmarshal(found, &d.Found)
	d.Status = status(d)
	return d, err
}

func status(d Domain) string {
	switch {
	case d.ReservedUntil != nil:
		return "redirect_only"
	case d.DNSStatus == "moved":
		return "disconnected"
	case d.VerifiedAt == nil && d.DNSStatus == "proxied":
		return "proxied"
	case d.VerifiedAt == nil && d.DNSStatus == "misconfigured":
		return "misconfigured"
	case d.VerifiedAt == nil:
		return "pending"
	case d.SSLStatus == "pending" || d.SSLStatus == "failed":
		return "ssl_pending"
	case d.DNSStatus == "misconfigured" || d.DNSStatus == "proxied":
		return "misconfigured"
	default:
		return "connected"
	}
}

func get(ctx context.Context, tx db.TenantTx, id uuid.UUID) (Domain, error) {
	d, err := scan(tx.QueryRow(ctx, `SELECT `+cols+` FROM domains WHERE id = $1`, id))
	if errors.Is(err, pgx.ErrNoRows) {
		return d, ErrNotFound
	}
	return d, err
}

func (s *Service) platformHost(handle string) string { return handle + "." + s.cfg.StorefrontDomain }

// ensurePlatform makes sure the store's own subdomain is listed (stores
// created before this module, or before provisioning reached the step).
func (s *Service) ensurePlatform(ctx context.Context, tx db.TenantTx, handle string) error {
	var n int
	if err := tx.QueryRow(ctx, `SELECT count(*) FROM domains WHERE kind = 'platform' AND reserved_until IS NULL`).Scan(&n); err != nil || n > 0 {
		return err
	}
	_, err := tx.Exec(ctx, `INSERT INTO domains (store_id, id, hostname, kind, is_primary, verification_token, verified_at, dns_status, ssl_status)
		VALUES ($1, $2, $3, 'platform', NOT EXISTS (SELECT 1 FROM domains WHERE is_primary), $4, now(), 'ok', 'active')
		ON CONFLICT (store_id, hostname) DO NOTHING`, tx.StoreID(), ids.New(), s.platformHost(handle), crypto.NewToken())
	return err
}

// ProvisioningStep lists the new store's subdomain (after the core
// "domain" step put it in domains_index).
func (s *Service) ProvisioningStep() store.Step {
	return store.Step{Name: "domains", Run: func(ctx context.Context, st storedb.Store, _ store.ProvisionParams) error {
		return s.tdb.WithStore(ctx, st.ID, func(tx db.TenantTx) error { return s.ensurePlatform(ctx, tx, st.Handle) })
	}}
}

func (s *Service) inStore(ctx context.Context, fn func(tx db.TenantTx) error) error {
	return s.tdb.WithStore(ctx, current(ctx).ID, fn)
}

// List returns the store's domains, primary first.
func (s *Service) List(ctx context.Context) ([]Domain, error) {
	if err := authz.Require(ctx, authz.DomainsManage); err != nil {
		return nil, err
	}
	out := []Domain{}
	err := s.inStore(ctx, func(tx db.TenantTx) error {
		if err := s.ensurePlatform(ctx, tx, current(ctx).Handle); err != nil {
			return err
		}
		rows, err := tx.Query(ctx, `SELECT `+cols+` FROM domains ORDER BY is_primary DESC, reserved_until IS NOT NULL, kind = 'platform' DESC, hostname`)
		if err != nil {
			return err
		}
		out, err = pgx.CollectRows(rows, func(r pgx.CollectableRow) (Domain, error) { return scan(r) })
		return err
	})
	return out, err
}

func (s *Service) Get(ctx context.Context, id uuid.UUID) (Domain, error) {
	if err := authz.Require(ctx, authz.DomainsManage); err != nil {
		return Domain{}, err
	}
	var d Domain
	err := s.inStore(ctx, func(tx db.TenantTx) error {
		var err error
		d, err = get(ctx, tx, id)
		return err
	})
	return d, err
}

// ---------- connect ----------

// blocked: domains that impersonate brands, banks and payment services
// (any label token). The full list belongs to trust & safety (31).
var blocked = []string{"paypal", "apple", "icloud", "google", "microsoft", "amazon", "facebook", "instagram", "whatsapp", "netflix",
	"qnb", "cbq", "qiib", "dohabank", "masraf", "alrayan", "emiratesnbd", "alrajhi", "snb", "visa", "mastercard", "skipcash",
	"ooredoo", "vodafone", "hukoomi", "metrash", "sooquna", "sooqunacdn", "login", "signin", "verify", "wallet", "bank"}

func blockedHost(host string) bool {
	for _, tok := range strings.FieldsFunc(host, func(r rune) bool { return r == '.' || r == '-' }) {
		if slices.Contains(blocked, tok) {
			return true
		}
	}
	return false
}

// platformSuffixes can't be connected: they're ours.
func (s *Service) platformSuffixes() []string {
	out := []string{s.cfg.StorefrontDomain}
	if h := hostOf(s.cfg.AdminURL); h != "" {
		if _, rest, ok := strings.Cut(h, "."); ok {
			out = append(out, rest)
		}
	}
	return out
}

func hostOf(u string) string {
	u = strings.TrimPrefix(strings.TrimPrefix(u, "https://"), "http://")
	u, _, _ = strings.Cut(u, "/")
	u, _, _ = strings.Cut(u, ":")
	return u
}

// Connect adds a custom domain and starts checking its DNS. Connecting an
// apex also adds www (and the other way round), as Sooquna does.
func (s *Service) Connect(ctx context.Context, hostname string) ([]Domain, error) {
	if err := authz.Require(ctx, authz.DomainsManage); err != nil {
		return nil, err
	}
	raw := strings.TrimSpace(strings.ToLower(hostname))
	raw = strings.TrimPrefix(strings.TrimPrefix(raw, "https://"), "http://")
	raw, _, _ = strings.Cut(raw, "/")
	host, err := tenancy.NormalizeHost(raw)
	if err != nil {
		return nil, fieldErr("hostname", "invalid", "Enter a domain like example.com.")
	}
	for _, suf := range s.platformSuffixes() {
		if suf != "" && (host == suf || strings.HasSuffix(host, "."+suf)) {
			return nil, fieldErr("hostname", "platform", "That's one of our own domains. Enter a domain you own.")
		}
	}
	if blockedHost(host) || (s.blocks != nil && s.blocks.DomainBlocked(ctx, host)) {
		return nil, fieldErr("hostname", "blocked", "This domain can't be connected. Contact support if it's yours.")
	}
	hosts := []string{host}
	if IsApex(host) {
		hosts = append(hosts, "www."+host)
	} else if apex, ok := strings.CutPrefix(host, "www."); ok && IsApex(apex) {
		hosts = append(hosts, apex)
	}
	var out []Domain
	sc := current(ctx)
	err = s.inStore(ctx, func(tx db.TenantTx) error {
		var n int
		if err := tx.QueryRow(ctx, `SELECT count(*) FROM domains WHERE kind <> 'platform'`).Scan(&n); err != nil {
			return err
		}
		if n+len(hosts) > maxDomains {
			return fieldErr("hostname", "limit", "A store can connect up to 20 domains.")
		}
		var exists bool
		if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM domains WHERE hostname = $1)`, host).Scan(&exists); err != nil {
			return err
		}
		if exists {
			return fieldErr("hostname", "taken", "This domain is already connected to your store.")
		}
		for i, h := range hosts {
			var already bool
			if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM domains WHERE hostname = $1)`, h).Scan(&already); err != nil {
				return err
			}
			if already && i > 0 {
				continue // the companion is already here
			}
			// Served by another store: the merchant proves ownership (TXT).
			var owner *uuid.UUID
			_ = tx.QueryRow(ctx, `SELECT store_id FROM domain_owner($1)`, h).Scan(&owner)
			needsTXT := owner != nil && *owner != sc.ID
			d, err := scan(tx.QueryRow(ctx, `INSERT INTO domains (store_id, id, hostname, kind, verification_token, needs_txt, created_by)
				VALUES ($1, $2, $3, 'custom', $4, $5, $6) RETURNING `+cols, tx.StoreID(), ids.New(), h, "sooquna-verify="+crypto.NewToken()[:32],
				needsTXT, actorID(ctx)))
			if err != nil {
				return err
			}
			if _, err := jobs.InsertForStore(ctx, s.jobs, tx, VerifyArgs{Store: jobs.Store{ID: tx.StoreID()}, DomainID: d.ID}, nil); err != nil {
				return err
			}
			if err := audit.Write(ctx, tx, audit.Entry{Action: "domain.added", ResourceType: "domain", ResourceID: d.ID.String(),
				Metadata: map[string]any{"hostname": h}}); err != nil {
				return err
			}
			out = append(out, d)
		}
		return s.emit(ctx, tx, "domain.added", out[0].ID)
	})
	if err == nil && s.blocks != nil {
		s.blocks.ScreenDomain(ctx, sc.ID, host)
	}
	return out, err
}

func actorID(ctx context.Context) *uuid.UUID {
	if e, ok := authz.FromContext(ctx); ok && e.UserID != uuid.Nil {
		return &e.UserID
	}
	return nil
}

func (s *Service) emit(ctx context.Context, tx db.TenantTx, typ string, id uuid.UUID) error {
	return s.events.Emit(ctx, tx, typ, outbox.Resource{Type: "domain", ID: id.String()}, nil)
}

// publish tells open admins a domain's status changed (best effort).
func (s *Service) publish(ctx context.Context, storeID, id uuid.UUID) {
	_ = events.Publish(ctx, s.rc, storeID, "domain.updated", map[string]string{"id": id.String()})
}

// ---------- DNS instructions ----------

type Record struct {
	Type    string `json:"type"`
	Name    string `json:"name"` // as registrars show it: @, www, shop
	Host    string `json:"host"` // fully qualified
	Value   string `json:"value"`
	Current string `json:"current"` // what DNS has now ("" = nothing)
	OK      bool   `json:"ok"`
}

type Instructions struct {
	Hostname string   `json:"hostname"`
	Apex     bool     `json:"apex"`
	Records  []Record `json:"records"`
	Status   string   `json:"status"`
	Problem  string   `json:"problem,omitempty"`
}

func (s *Service) Instructions(ctx context.Context, id uuid.UUID) (Instructions, error) {
	d, err := s.Get(ctx, id)
	if err != nil {
		return Instructions{}, err
	}
	return s.instructions(d), nil
}

func (s *Service) instructions(d Domain) Instructions {
	apex := IsApex(d.Hostname)
	root := d.Hostname
	if !apex {
		if a, err := apexOf(d.Hostname); err == nil {
			root = a
		}
	}
	name := func(h string) string {
		if h == root {
			return "@"
		}
		return strings.TrimSuffix(h, "."+root)
	}
	in := Instructions{Hostname: d.Hostname, Apex: apex, Status: d.Status, Problem: d.LastError}
	if apex {
		for _, ip := range s.cfg.IngressIPv4 {
			in.Records = append(in.Records, Record{Type: "A", Name: "@", Host: d.Hostname, Value: ip, Current: strings.Join(d.Found.A, ", "),
				OK: slices.Contains(d.Found.A, ip)})
		}
		for _, ip := range s.cfg.IngressIPv6 {
			in.Records = append(in.Records, Record{Type: "AAAA", Name: "@", Host: d.Hostname, Value: ip, Current: strings.Join(d.Found.AAAA, ", "),
				OK: slices.Contains(d.Found.AAAA, ip)})
		}
	} else {
		cur := d.Found.CNAME
		if cur == "" && len(d.Found.A) > 0 {
			cur = strings.Join(d.Found.A, ", ")
		}
		in.Records = append(in.Records, Record{Type: "CNAME", Name: name(d.Hostname), Host: d.Hostname, Value: s.cfg.CNAMETarget, Current: cur,
			OK: d.Found.CNAME == s.cfg.CNAMETarget || (d.DNSStatus == "ok")})
	}
	if d.NeedsTXT && d.VerifiedAt == nil {
		in.Records = append(in.Records, Record{Type: "TXT", Name: name("_sooquna-challenge." + d.Hostname), Host: "_sooquna-challenge." + d.Hostname,
			Value: d.token, OK: d.Found.TXT})
	}
	return in
}

func apexOf(host string) (string, error) {
	for h := host; strings.Contains(h, "."); {
		if IsApex(h) {
			return h, nil
		}
		_, h, _ = strings.Cut(h, ".")
	}
	return "", errors.New("no registrable domain")
}

// ---------- verification ----------

func (s *Service) expect() Expect {
	return Expect{IPv4: s.cfg.IngressIPv4, IPv6: s.cfg.IngressIPv6, CNAMETarget: s.cfg.CNAMETarget}
}

// VerifyNow is the "Verify now" button: one check, right away.
func (s *Service) VerifyNow(ctx context.Context, id uuid.UUID) (Domain, error) {
	if err := authz.Require(ctx, authz.DomainsManage); err != nil {
		return Domain{}, err
	}
	sc := current(ctx)
	if ok, _ := s.rc.SetNX(ctx, cache.ForStore(sc.ID).Key("domain_verify", id.String()), 1, 5*time.Second).Result(); !ok {
		return Domain{}, errs.RateLimited("slow_down", "Checked a moment ago. Try again in a few seconds.", 5*time.Second)
	}
	if _, err := s.check(ctx, sc.ID, id); err != nil {
		return Domain{}, err
	}
	return s.Get(ctx, id)
}

// check looks the domain up and records the result; returns whether DNS is
// fine. On first success the domain is connected and its SSL warm-up queued.
func (s *Service) check(ctx context.Context, storeID, id uuid.UUID) (bool, error) {
	var d Domain
	if err := s.tdb.WithStore(ctx, storeID, func(tx db.TenantTx) error {
		var err error
		d, err = get(ctx, tx, id)
		return err
	}); err != nil {
		return false, err
	}
	if d.Kind == "platform" {
		return true, nil
	}
	res := Check(ctx, s.dns, d.Hostname, s.expect(), d.token, d.NeedsTXT && d.VerifiedAt == nil)
	connect := res.Status == "ok" && d.VerifiedAt == nil
	var prevOwner *uuid.UUID
	if connect && d.NeedsTXT {
		_ = s.platform.QueryRow(ctx, `SELECT store_id FROM domains_index WHERE hostname = $1 AND store_id <> $2`, d.Hostname, storeID).Scan(&prevOwner)
	}
	// Taking over from another store happens before this store's row says
	// connected: the routing entry moves first.
	if connect {
		if err := s.index(ctx, storeID, d); err != nil {
			return false, err
		}
	}
	disconnected := false
	err := s.tdb.WithStore(ctx, storeID, func(tx db.TenantTx) error {
		found, _ := json.Marshal(res.Found)
		resRaw, _ := json.Marshal(res)
		if _, err := tx.Exec(ctx, `INSERT INTO domain_check_logs (store_id, id, domain_id, result) VALUES ($1, $2, $3, $4)`,
			tx.StoreID(), ids.New(), d.ID, resRaw); err != nil {
			return err
		}
		switch {
		case connect:
			_, err := tx.Exec(ctx, `UPDATE domains SET dns_status = 'ok', dns_found = $2, last_checked_at = now(), last_error = '', verified_at = now(),
				ssl_status = 'pending', misconfigured_since = NULL, version = version + 1 WHERE id = $1`, d.ID, found)
			if err != nil {
				return err
			}
			if _, err := jobs.InsertForStore(ctx, s.jobs, tx, WarmupArgs{Store: jobs.Store{ID: tx.StoreID()}, DomainID: d.ID}, nil); err != nil {
				return err
			}
			if err := audit.Write(ctx, tx, audit.Entry{Action: "domain.verified", ResourceType: "domain", ResourceID: d.ID.String(),
				Metadata: map[string]any{"hostname": d.Hostname, "ownership_proven": d.NeedsTXT}}); err != nil {
				return err
			}
			return s.emit(ctx, tx, "domain.verified", d.ID)
		case d.VerifiedAt != nil && res.Status != "ok":
			// Was connected: DNS moved away. Give it 7 days, then disconnect.
			since := time.Now()
			if d.misSince != nil {
				since = *d.misSince
			}
			disconnected = time.Since(since) >= disconnectWait
			st := res.Status
			if disconnected {
				st = "moved"
			}
			_, err := tx.Exec(ctx, `UPDATE domains SET dns_status = $2, dns_found = $3, last_checked_at = now(), last_error = $4,
				misconfigured_since = $5, is_primary = is_primary AND NOT $6, version = version + 1 WHERE id = $1`,
				d.ID, st, found, res.Problem, since, disconnected)
			return err
		default:
			_, err := tx.Exec(ctx, `UPDATE domains SET dns_status = $2, dns_found = $3, last_checked_at = now(), last_error = $4,
				misconfigured_since = NULL WHERE id = $1`, d.ID, res.Status, found, res.Problem)
			return err
		}
	})
	if err != nil {
		return false, err
	}
	if prevOwner != nil {
		s.moveAway(ctx, *prevOwner, d.Hostname)
	}
	if disconnected {
		if err := s.disconnect(ctx, storeID, d); err != nil {
			return false, err
		}
	}
	s.publish(ctx, storeID, d.ID)
	return res.Status == "ok", nil
}

// index routes the host to the store (taking it over when another store
// had it: ownership was just proven with the TXT record).
func (s *Service) index(ctx context.Context, storeID uuid.UUID, d Domain) error {
	err := pgx.BeginFunc(ctx, s.platform, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `DELETE FROM domains_index WHERE hostname = $1 AND store_id <> $2`, d.Hostname, storeID); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `INSERT INTO domains_index (hostname, store_id, is_primary, redirect) VALUES ($1, $2, false, $3)
			ON CONFLICT (hostname) DO UPDATE SET store_id = excluded.store_id, redirect = excluded.redirect, expires_at = NULL`,
			d.Hostname, storeID, d.RedirectToPrimary || d.MarketID != nil)
		return err
	})
	if err != nil {
		return err
	}
	s.invalidate(ctx, storeID, d.Hostname)
	return nil
}

// moveAway marks the old store's copy of a domain as disconnected after
// another store proved ownership.
func (s *Service) moveAway(ctx context.Context, storeID uuid.UUID, host string) {
	err := s.tdb.WithStore(ctx, storeID, func(tx db.TenantTx) error {
		var id uuid.UUID
		if err := tx.QueryRow(ctx, `UPDATE domains SET dns_status = 'moved', is_primary = false, last_error = 'Connected to another store.',
			version = version + 1 WHERE hostname = $1 RETURNING id`, host).Scan(&id); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `UPDATE domains SET is_primary = true WHERE kind = 'platform' AND reserved_until IS NULL
			AND NOT EXISTS (SELECT 1 FROM domains WHERE is_primary)`); err != nil {
			return err
		}
		if s.notify != nil {
			if err := s.notify.Notify(ctx, tx, notify.AdminNotification{Type: "domain_disconnected", Title: host + " was disconnected",
				Body: "It was connected to another store that proved ownership.", Severity: "warning", Permission: authz.DomainsManage,
				Link: s.adminLink(ctx, storeID), Vars: map[string]string{"domain": host}}); err != nil {
				return err
			}
		}
		return s.emit(ctx, tx, "domain.disconnected", id)
	})
	if err != nil {
		s.log.WarnContext(ctx, "domain move: old store not updated", "store_id", storeID, "host", host, "error", err)
	}
	s.syncPrimary(ctx, storeID)
}

// disconnect stops serving a domain whose DNS left for good.
func (s *Service) disconnect(ctx context.Context, storeID uuid.UUID, d Domain) error {
	if _, err := s.platform.Exec(ctx, `DELETE FROM domains_index WHERE hostname = $1 AND store_id = $2`, d.Hostname, storeID); err != nil {
		return err
	}
	s.invalidate(ctx, storeID, d.Hostname)
	_ = s.prov.Remove(ctx, d.Hostname)
	err := s.tdb.WithStore(ctx, storeID, func(tx db.TenantTx) error {
		if _, err := tx.Exec(ctx, `UPDATE domains SET is_primary = true WHERE kind = 'platform' AND reserved_until IS NULL
			AND NOT EXISTS (SELECT 1 FROM domains WHERE is_primary)`); err != nil {
			return err
		}
		if s.notify == nil {
			return nil
		}
		return s.notify.Notify(ctx, tx, notify.AdminNotification{Type: "domain_disconnected", Title: d.Hostname + " was disconnected",
			Body: "Its DNS hasn't pointed to your store for 7 days. Update the records and connect it again.", Severity: "warning",
			Permission: authz.DomainsManage, Link: s.adminLink(ctx, storeID), Vars: map[string]string{"domain": d.Hostname}})
	})
	if err != nil {
		return err
	}
	s.syncPrimary(ctx, storeID)
	return nil
}

func (s *Service) adminLink(ctx context.Context, storeID uuid.UUID) string {
	if s.cfg.AdminURL == "" {
		return ""
	}
	handle := current(ctx).Handle
	if handle == "" || current(ctx).ID != storeID {
		if sc, err := s.stores.ByID(ctx, storeID); err == nil {
			handle = sc.Handle
		}
	}
	return strings.TrimRight(s.cfg.AdminURL, "/") + "/store/" + handle + "/settings/domains"
}

// syncPrimary copies the store's primary choice to domains_index.
func (s *Service) syncPrimary(ctx context.Context, storeID uuid.UUID) {
	var primary string
	_ = s.tdb.WithStore(ctx, storeID, func(tx db.TenantTx) error {
		return tx.QueryRow(ctx, `SELECT hostname FROM domains WHERE is_primary`).Scan(&primary)
	})
	if primary == "" {
		return
	}
	err := pgx.BeginFunc(ctx, s.platform, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `UPDATE domains_index SET is_primary = false WHERE store_id = $1 AND is_primary AND hostname <> $2`, storeID, primary); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `UPDATE domains_index SET is_primary = true WHERE store_id = $1 AND hostname = $2`, storeID, primary)
		return err
	})
	if err != nil {
		s.log.WarnContext(ctx, "primary domain sync failed", "store_id", storeID, "error", err)
	}
	_ = s.stores.InvalidateStore(ctx, storeID)
	_ = cache.ForStore(storeID).BumpEpoch(ctx, s.rc)
}

func (s *Service) invalidate(ctx context.Context, storeID uuid.UUID, hosts ...string) {
	for _, h := range hosts {
		_ = s.stores.InvalidateHost(ctx, h)
	}
	_ = s.stores.InvalidateStore(ctx, storeID)
	_ = cache.ForStore(storeID).BumpEpoch(ctx, s.rc)
}

// Warmup gets a verified domain's certificate (the warm-up job's work).
func (s *Service) Warmup(ctx context.Context, storeID, id uuid.UUID) (bool, error) {
	var ok bool
	err := s.tdb.WithStore(ctx, storeID, func(tx db.TenantTx) error {
		var err error
		ok, err = s.warmup(ctx, tx, id)
		return err
	})
	s.publish(ctx, storeID, id)
	return ok, err
}

// warmup asks for the certificate and records it.
func (s *Service) warmup(ctx context.Context, tx db.TenantTx, id uuid.UUID) (bool, error) {
	d, err := get(ctx, tx, id)
	if err != nil || d.VerifiedAt == nil || d.DNSStatus == "moved" {
		return true, err // nothing to do
	}
	cert, perr := s.prov.Status(ctx, d.Hostname)
	if perr == nil && cert.Valid {
		_, err := tx.Exec(ctx, `UPDATE domains SET ssl_status = 'active', ssl_expires_at = $2, last_error = '', version = version + 1 WHERE id = $1`,
			id, cert.ExpiresAt)
		if err == nil {
			err = s.emit(ctx, tx, "domain.updated", id)
		}
		if err == nil && s.notify != nil && d.SSLStatus != "active" {
			err = s.notify.Notify(ctx, tx, notify.AdminNotification{Type: "domain_connected", Title: d.Hostname + " is connected",
				Body: "Visitors can now reach your store at " + d.Hostname + ".", Permission: authz.DomainsManage,
				Link: s.adminLink(ctx, tx.StoreID()), Vars: map[string]string{"domain": d.Hostname}})
		}
		return true, err
	}
	msg := "We're getting the SSL certificate."
	if perr != nil {
		msg = "SSL certificate not ready yet: " + perr.Error()
	}
	_, err = tx.Exec(ctx, `UPDATE domains SET last_error = $2 WHERE id = $1`, id, msg)
	return false, err
}

// ---------- update / remove ----------

type UpdateInput struct {
	Version           int        `json:"version"`
	IsPrimary         *bool      `json:"is_primary"`
	RedirectToPrimary *bool      `json:"redirect_to_primary"`
	MarketID          *uuid.UUID `json:"market_id"`
}

// Update sets the primary domain or a domain's redirect behaviour.
func (s *Service) Update(ctx context.Context, id uuid.UUID, in UpdateInput) (Domain, error) {
	if err := authz.Require(ctx, authz.DomainsManage); err != nil {
		return Domain{}, err
	}
	sc := current(ctx)
	var d Domain
	err := s.inStore(ctx, func(tx db.TenantTx) error {
		var err error
		if d, err = get(ctx, tx, id); err != nil {
			return err
		}
		if d.Version != in.Version {
			return ErrVersionConflict
		}
		if in.IsPrimary != nil && *in.IsPrimary && !d.IsPrimary {
			if d.ReservedUntil != nil || d.Status != "connected" && d.Kind != "platform" {
				return ErrNotConnected
			}
			if _, err := tx.Exec(ctx, `UPDATE domains SET is_primary = false, version = version + 1 WHERE is_primary`); err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, `UPDATE domains SET is_primary = true WHERE id = $1`, id); err != nil {
				return err
			}
		}
		if in.RedirectToPrimary != nil {
			if _, err := tx.Exec(ctx, `UPDATE domains SET redirect_to_primary = $2 WHERE id = $1`, id, *in.RedirectToPrimary); err != nil {
				return err
			}
		}
		if _, err := tx.Exec(ctx, `UPDATE domains SET version = version + 1 WHERE id = $1`, id); err != nil {
			return err
		}
		if d, err = get(ctx, tx, id); err != nil {
			return err
		}
		if err := audit.Write(ctx, tx, audit.Entry{Action: "domain.updated", ResourceType: "domain", ResourceID: id.String(),
			Metadata: map[string]any{"hostname": d.Hostname, "is_primary": d.IsPrimary, "redirect_to_primary": d.RedirectToPrimary}}); err != nil {
			return err
		}
		return s.emit(ctx, tx, "domain.updated", id)
	})
	if err != nil {
		return d, err
	}
	if d.VerifiedAt != nil {
		if _, err := s.platform.Exec(ctx, `UPDATE domains_index SET redirect = $3 WHERE hostname = $1 AND store_id = $2`,
			d.Hostname, sc.ID, d.RedirectToPrimary || d.MarketID != nil); err != nil {
			return d, err
		}
	}
	s.syncPrimary(ctx, sc.ID)
	return d, nil
}

// Remove disconnects and deletes a custom domain.
func (s *Service) Remove(ctx context.Context, id uuid.UUID) error {
	if err := authz.Require(ctx, authz.DomainsManage); err != nil {
		return err
	}
	sc := current(ctx)
	var d Domain
	err := s.inStore(ctx, func(tx db.TenantTx) error {
		var err error
		if d, err = get(ctx, tx, id); err != nil {
			return err
		}
		if d.Kind == "platform" && d.ReservedUntil == nil {
			return ErrPlatform
		}
		if d.IsPrimary {
			return ErrPrimary
		}
		if _, err := tx.Exec(ctx, `DELETE FROM domains WHERE id = $1`, id); err != nil {
			return err
		}
		if err := audit.Write(ctx, tx, audit.Entry{Action: "domain.removed", ResourceType: "domain", ResourceID: id.String(),
			Metadata: map[string]any{"hostname": d.Hostname}}); err != nil {
			return err
		}
		return s.emit(ctx, tx, "domain.removed", id)
	})
	if err != nil {
		return err
	}
	if _, err := s.platform.Exec(ctx, `DELETE FROM domains_index WHERE hostname = $1 AND store_id = $2`, d.Hostname, sc.ID); err != nil {
		return err
	}
	_ = s.prov.Remove(ctx, d.Hostname)
	s.invalidate(ctx, sc.ID, d.Hostname)
	return nil
}

// ---------- platform handle ----------

// RenameHandle changes the store's {handle}.sooquna.store address (once per
// 30 days). The old address keeps redirecting, and stays reserved, for 90
// days.
func (s *Service) RenameHandle(ctx context.Context, handle string) (Domain, error) {
	if err := authz.Require(ctx, authz.DomainsManage); err != nil {
		return Domain{}, err
	}
	sc := current(ctx)
	handle = strings.ToLower(strings.TrimSpace(handle))
	if handle == sc.Handle {
		return Domain{}, fieldErr("handle", "same", "That's already your store's address.")
	}
	if p := store.HandleProblem(handle); p != "" {
		msg := map[string]string{"reserved": "That address is reserved.", "not_allowed": "That address isn't allowed."}[p]
		return Domain{}, fieldErr("handle", p, cmpOr(msg, "Use 3–63 lowercase letters, numbers and hyphens, not starting or ending with a hyphen."))
	}
	oldHost, newHost := s.platformHost(sc.Handle), s.platformHost(handle)
	if err := s.inStore(ctx, func(tx db.TenantTx) error { return s.ensurePlatform(ctx, tx, sc.Handle) }); err != nil {
		return Domain{}, err
	}
	var wasPrimary bool
	err := pgx.BeginFunc(ctx, s.platform, func(tx pgx.Tx) error {
		var changed *time.Time
		if err := tx.QueryRow(ctx, `SELECT handle_changed_at FROM stores WHERE id = $1 FOR UPDATE`, sc.ID).Scan(&changed); err != nil {
			return err
		}
		if changed != nil && time.Since(*changed) < handleEvery {
			return errs.Conflict("handle_recently_changed", "You can change your store's address once every 30 days. Next change possible on "+
				changed.Add(handleEvery).Format("January 2, 2006")+".")
		}
		var taken bool
		if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM stores WHERE handle = $1)
			OR EXISTS (SELECT 1 FROM domains_index WHERE hostname = $2 AND store_id <> $3 AND (expires_at IS NULL OR expires_at > now()))`,
			handle, newHost, sc.ID).Scan(&taken); err != nil {
			return err
		}
		if taken {
			return fieldErr("handle", "taken", "That address is taken.")
		}
		if err := tx.QueryRow(ctx, `SELECT coalesce((SELECT is_primary FROM domains_index WHERE hostname = $1), false)`, oldHost).Scan(&wasPrimary); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `UPDATE stores SET handle = $2, handle_changed_at = now(), version = version + 1 WHERE id = $1`, sc.ID, handle); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `UPDATE domains_index SET is_primary = false, redirect = true, expires_at = now() + $2::interval
			WHERE hostname = $1`, oldHost, "90 days"); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `INSERT INTO domains_index (hostname, store_id, is_primary) VALUES ($1, $2, $3)
			ON CONFLICT (hostname) DO UPDATE SET store_id = excluded.store_id, is_primary = excluded.is_primary, expires_at = NULL, redirect = true`,
			newHost, sc.ID, wasPrimary)
		return err
	})
	if err != nil {
		return Domain{}, err
	}
	var d Domain
	err = s.inStore(ctx, func(tx db.TenantTx) error {
		if _, err := tx.Exec(ctx, `UPDATE domains SET is_primary = false, reserved_until = now() + interval '90 days', version = version + 1
			WHERE hostname = $1`, oldHost); err != nil {
			return err
		}
		var err error
		d, err = scan(tx.QueryRow(ctx, `INSERT INTO domains (store_id, id, hostname, kind, is_primary, verification_token, verified_at, dns_status, ssl_status)
			VALUES ($1, $2, $3, 'platform', $4, $5, now(), 'ok', 'active')
			ON CONFLICT (store_id, hostname) DO UPDATE SET reserved_until = NULL, is_primary = excluded.is_primary RETURNING `+cols,
			tx.StoreID(), ids.New(), newHost, wasPrimary, crypto.NewToken()))
		if err != nil {
			return err
		}
		if err := audit.Write(ctx, tx, audit.Entry{Action: "store.handle_changed", ResourceType: "store", ResourceID: sc.ID.String(),
			Metadata: map[string]any{"from": sc.Handle, "to": handle}}); err != nil {
			return err
		}
		return s.emit(ctx, tx, "domain.updated", d.ID)
	})
	if err != nil {
		return d, err
	}
	s.invalidate(ctx, sc.ID, oldHost, newHost)
	return d, nil
}

func cmpOr(a, b string) string {
	if a != "" {
		return a
	}
	return b
}

// ---------- jobs ----------

// VerifyArgs checks a new domain's DNS: every minute for 15 minutes, then
// every 15 minutes up to 72 hours (22 §2.3).
type VerifyArgs struct {
	jobs.Store
	DomainID uuid.UUID `json:"domain_id"`
	Attempt  int       `json:"attempt"`
}

func (VerifyArgs) Kind() string { return "domains.verify" }

func (VerifyArgs) InsertOpts() river.InsertOpts { return river.InsertOpts{MaxAttempts: 3} }

// WarmupArgs gets a verified domain its certificate.
type WarmupArgs struct {
	jobs.Store
	DomainID uuid.UUID `json:"domain_id"`
	Attempt  int       `json:"attempt"`
}

func (WarmupArgs) Kind() string { return "domains.warmup" }

func (WarmupArgs) InsertOpts() river.InsertOpts { return river.InsertOpts{MaxAttempts: 3} }

var warmupBackoff = []time.Duration{time.Minute, 2 * time.Minute, 5 * time.Minute, 10 * time.Minute, 30 * time.Minute, time.Hour}

// Workers registers the domain jobs.
func (s *Service) Workers(workers *river.Workers) {
	river.AddWorker(workers, &verifyWorker{s: s})
	river.AddWorker(workers, &warmupWorker{s: s})
	river.AddWorker(workers, &MonitorWorker{s: s})
}

type verifyWorker struct {
	river.WorkerDefaults[VerifyArgs]
	s *Service
}

func (w *verifyWorker) Work(ctx context.Context, job *river.Job[VerifyArgs]) error {
	a := job.Args
	var d Domain
	if err := w.s.tdb.WithStore(ctx, a.StoreID(), func(tx db.TenantTx) error {
		var err error
		d, err = get(ctx, tx, a.DomainID)
		return err
	}); err != nil {
		if errors.Is(err, ErrNotFound) {
			return nil // removed meanwhile
		}
		return err
	}
	if d.VerifiedAt != nil {
		return nil
	}
	if time.Since(d.CreatedAt) > verifyFor {
		return w.s.tdb.WithStore(ctx, a.StoreID(), func(tx db.TenantTx) error {
			_, err := tx.Exec(ctx, `UPDATE domains SET last_error = $2 WHERE id = $1`, d.ID,
				"We stopped checking automatically after 72 hours. Fix the records and click Verify now.")
			return err
		})
	}
	ok, err := w.s.check(ctx, a.StoreID(), a.DomainID)
	if err != nil || ok {
		return err
	}
	next := time.Minute
	if a.Attempt >= 15 {
		next = 15 * time.Minute
	}
	return w.s.tdb.WithStore(ctx, a.StoreID(), func(tx db.TenantTx) error {
		_, err := jobs.InsertForStore(ctx, w.s.jobs, tx, VerifyArgs{Store: a.Store, DomainID: a.DomainID, Attempt: a.Attempt + 1},
			&river.InsertOpts{ScheduledAt: time.Now().Add(next)})
		return err
	})
}

type warmupWorker struct {
	river.WorkerDefaults[WarmupArgs]
	s *Service
}

func (w *warmupWorker) Work(ctx context.Context, job *river.Job[WarmupArgs]) error {
	a := job.Args
	err := w.s.tdb.WithStore(ctx, a.StoreID(), func(tx db.TenantTx) error {
		ok, err := w.s.warmup(ctx, tx, a.DomainID)
		if err != nil || ok {
			return err
		}
		if a.Attempt >= len(warmupBackoff) {
			_, err := tx.Exec(ctx, `UPDATE domains SET ssl_status = 'failed' WHERE id = $1`, a.DomainID)
			return err
		}
		_, err = jobs.InsertForStore(ctx, w.s.jobs, tx, WarmupArgs{Store: a.Store, DomainID: a.DomainID, Attempt: a.Attempt + 1},
			&river.InsertOpts{ScheduledAt: time.Now().Add(warmupBackoff[a.Attempt])})
		return err
	})
	w.s.publish(ctx, a.StoreID(), a.DomainID)
	return err
}

// MonitorArgs: the daily health check (22 §3).
type MonitorArgs struct{}

func (MonitorArgs) Kind() string { return "domains.monitor" }

func MonitorJob() *river.PeriodicJob {
	return river.NewPeriodicJob(river.PeriodicInterval(24*time.Hour),
		func() (river.JobArgs, *river.InsertOpts) { return MonitorArgs{}, nil }, &river.PeriodicJobOpts{})
}

type MonitorWorker struct {
	river.WorkerDefaults[MonitorArgs]
	s *Service
}

func (w *MonitorWorker) Timeout(*river.Job[MonitorArgs]) time.Duration { return 2 * time.Hour }

// Work re-checks every connected custom domain: DNS still pointing here,
// certificate valid for more than 14 days. It also drops old handles past
// their reservation and check logs past 30 days.
func (w *MonitorWorker) Work(ctx context.Context, _ *river.Job[MonitorArgs]) error {
	return w.s.Monitor(ctx)
}

func (s *Service) Monitor(ctx context.Context) error {
	if _, err := s.platform.Exec(ctx, `DELETE FROM domains_index WHERE expires_at <= now()`); err != nil {
		return err
	}
	rows, err := s.platform.Query(ctx, `SELECT id FROM stores WHERE status NOT IN ('closed', 'provisioning')`)
	if err != nil {
		return err
	}
	storeIDs, err := pgx.CollectRows(rows, pgx.RowTo[uuid.UUID])
	if err != nil {
		return err
	}
	for _, sid := range storeIDs {
		var list []Domain
		err := s.tdb.WithStore(ctx, sid, func(tx db.TenantTx) error {
			if _, err := tx.Exec(ctx, `DELETE FROM domain_check_logs WHERE checked_at < now() - interval '30 days'`); err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, `DELETE FROM domains WHERE reserved_until <= now()`); err != nil {
				return err
			}
			rows, err := tx.Query(ctx, `SELECT `+cols+` FROM domains WHERE kind <> 'platform' AND verified_at IS NOT NULL AND dns_status <> 'moved'`)
			if err != nil {
				return err
			}
			list, err = pgx.CollectRows(rows, func(r pgx.CollectableRow) (Domain, error) { return scan(r) })
			return err
		})
		if err != nil {
			s.log.WarnContext(ctx, "domain monitor", "store_id", sid, "error", err)
			continue
		}
		for _, d := range list {
			if _, err := s.check(ctx, sid, d.ID); err != nil {
				s.log.WarnContext(ctx, "domain check", "store_id", sid, "host", d.Hostname, "error", err)
				continue
			}
			cert, err := s.prov.Status(ctx, d.Hostname)
			state := "active"
			switch {
			case err != nil || !cert.Valid:
				state = "failed"
			case time.Until(cert.ExpiresAt) < 14*24*time.Hour:
				state = "expiring"
			}
			_ = s.tdb.WithStore(ctx, sid, func(tx db.TenantTx) error {
				_, err := tx.Exec(ctx, `UPDATE domains SET ssl_status = $2, ssl_expires_at = coalesce($3, ssl_expires_at) WHERE id = $1`,
					d.ID, state, nilTime(cert.ExpiresAt))
				return err
			})
		}
	}
	return nil
}

func nilTime(t time.Time) *time.Time {
	if t.IsZero() {
		return nil
	}
	return &t
}

// Served reports whether a live store serves host (the TLS ask endpoint).
// q is any pool allowed to call domain_owner.
func Served(ctx context.Context, q interface {
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}, rawHost string) (bool, error) {
	host, err := tenancy.NormalizeHost(rawHost)
	if err != nil {
		return false, nil //nolint:nilerr // an invalid host is simply not served
	}
	var st string
	err = q.QueryRow(ctx, `SELECT status::text FROM domain_owner($1)`, host).Scan(&st)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return st == "trial" || st == "active" || st == "paused" || st == "frozen", nil
}

// HasCustomDomain reports whether a domain the merchant owns (connected or
// bought) is verified: the setup guide's "Add a custom domain".
func (s *Service) HasCustomDomain(ctx context.Context, storeID uuid.UUID) (bool, error) {
	var ok bool
	err := s.tdb.WithStore(ctx, storeID, func(tx db.TenantTx) error {
		return tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM domains WHERE kind IN ('custom', 'purchased') AND verified_at IS NOT NULL)`).Scan(&ok)
	})
	return ok, err
}
