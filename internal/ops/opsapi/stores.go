package opsapi

import (
	"context"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sooquna/sooquna/internal/audit"
	"github.com/sooquna/sooquna/internal/authz"
	"github.com/sooquna/sooquna/internal/platform/cache"
	"github.com/sooquna/sooquna/internal/platform/crypto"
	"github.com/sooquna/sooquna/internal/platform/db"
	"github.com/sooquna/sooquna/internal/platform/errs"
	"github.com/sooquna/sooquna/internal/platform/ids"
	"github.com/sooquna/sooquna/internal/platform/jobs"
	"github.com/sooquna/sooquna/internal/search"
	"github.com/sooquna/sooquna/internal/store"
	"github.com/sooquna/sooquna/internal/tenancy"
)

var errStoreNotFound = errs.NotFound("store_not_found", "Store not found.")

// ---------- search ----------

type storeHit struct {
	ID          uuid.UUID `json:"id"`
	Handle      string    `json:"handle"`
	Name        string    `json:"name"`
	Status      string    `json:"status"`
	Country     string    `json:"country"`
	Development bool      `json:"is_development"`
	OwnerEmail  string    `json:"owner_email"`
	Plan        string    `json:"plan"`
	CreatedAt   time.Time `json:"created_at"`
	Match       string    `json:"match"` // what matched: handle, name, domain, owner, order
	OrderName   string    `json:"order_name,omitempty"`
	OpenFlags   int       `json:"open_flags"`
}

const storeHitCols = `st.id, st.handle::text, st.name, st.status::text, st.country, st.is_development,
	coalesce((SELECT u.email::text FROM store_members m JOIN users u ON u.id = m.user_id WHERE m.store_id = st.id AND m.kind = 'owner' LIMIT 1), ''),
	coalesce((SELECT p.name FROM subscriptions su JOIN plans p ON p.id = su.plan_id WHERE su.store_id = st.id), ''),
	st.created_at,
	(SELECT count(*) FROM trust_flags f WHERE f.store_id = st.id AND f.status IN ('open', 'reviewing'))`

func scanStoreHit(r pgx.CollectableRow) (storeHit, error) {
	var h storeHit
	return h, r.Scan(&h.ID, &h.Handle, &h.Name, &h.Status, &h.Country, &h.Development, &h.OwnerEmail, &h.Plan, &h.CreatedAt, &h.OpenFlags)
}

// httpSearchStores finds stores by handle, name, domain, owner email or
// order number ("#1001" or "1001"); empty: newest stores.
func (s *Service) httpSearchStores(_ http.ResponseWriter, r *http.Request, _ Operator) (any, error) {
	ctx := r.Context()
	q := strings.TrimSpace(r.URL.Query().Get("q"))
	status := r.URL.Query().Get("status")
	out := []storeHit{}
	add := func(match string, rows pgx.Rows, err error) error {
		if err != nil {
			return err
		}
		list, err := pgx.CollectRows(rows, scanStoreHit)
		if err != nil {
			return err
		}
		for _, h := range list {
			if !containsStore(out, h.ID) {
				h.Match = match
				out = append(out, h)
			}
		}
		return nil
	}
	if q == "" {
		rows, err := s.d.Platform.Query(ctx, `SELECT `+storeHitCols+` FROM stores st WHERE ($1 = '' OR st.status::text = $1)
			ORDER BY st.created_at DESC LIMIT 50`, status)
		if err := add("recent", rows, err); err != nil {
			return nil, err
		}
		return map[string]any{"data": out}, nil
	}
	if id, err := uuid.Parse(q); err == nil {
		rows, err := s.d.Platform.Query(ctx, `SELECT `+storeHitCols+` FROM stores st WHERE st.id = $1`, id)
		if err := add("id", rows, err); err != nil {
			return nil, err
		}
	}
	like := "%" + strings.NewReplacer(`\`, `\\`, "%", `\%`, "_", `\_`).Replace(strings.ToLower(q)) + "%"
	rows, err := s.d.Platform.Query(ctx, `SELECT `+storeHitCols+` FROM stores st
		WHERE lower(st.handle::text) LIKE $1 OR lower(st.name) LIKE $1 ORDER BY st.created_at DESC LIMIT 25`, like)
	if err := add("store", rows, err); err != nil {
		return nil, err
	}
	rows, err = s.d.Platform.Query(ctx, `SELECT `+storeHitCols+` FROM stores st WHERE st.id IN
		(SELECT store_id FROM domains_index WHERE hostname LIKE $1 LIMIT 25)`, like)
	if err := add("domain", rows, err); err != nil {
		return nil, err
	}
	if strings.Contains(q, "@") || len(q) >= 3 {
		rows, err = s.d.Platform.Query(ctx, `SELECT `+storeHitCols+` FROM stores st WHERE st.id IN
			(SELECT m.store_id FROM store_members m JOIN users u ON u.id = m.user_id WHERE lower(u.email::text) LIKE $1 LIMIT 25)`, like)
		if err := add("member", rows, err); err != nil {
			return nil, err
		}
	}
	if num := strings.TrimPrefix(q, "#"); num != "" {
		if n, err := strconv.ParseInt(num, 10, 64); err == nil {
			rows, err := s.d.Platform.Query(ctx, `SELECT `+storeHitCols+`, o.name FROM orders o JOIN stores st ON st.id = o.store_id
				WHERE o.number = $1 ORDER BY o.created_at DESC LIMIT 25`, n)
			if err != nil {
				return nil, err
			}
			list, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (storeHit, error) {
				var h storeHit
				return h, r.Scan(&h.ID, &h.Handle, &h.Name, &h.Status, &h.Country, &h.Development, &h.OwnerEmail, &h.Plan, &h.CreatedAt,
					&h.OpenFlags, &h.OrderName)
			})
			if err != nil {
				return nil, err
			}
			for _, h := range list {
				h.Match = "order"
				out = append(out, h)
			}
		}
	}
	return map[string]any{"data": out}, nil
}

func containsStore(list []storeHit, id uuid.UUID) bool {
	for _, h := range list {
		if h.ID == id && h.OrderName == "" {
			return true
		}
	}
	return false
}

// ---------- profile ----------

type gmvLine struct {
	Currency string `json:"currency"`
	Amount   int64  `json:"amount"` // minor units
	Orders   int64  `json:"orders"`
}

type storeProfile struct {
	ID            uuid.UUID        `json:"id"`
	Handle        string           `json:"handle"`
	Name          string           `json:"name"`
	Status        string           `json:"status"`
	Country       string           `json:"country"`
	Currency      string           `json:"currency"`
	Development   bool             `json:"is_development"`
	CreatedAt     time.Time        `json:"created_at"`
	ClosedAt      *time.Time       `json:"closed_at"`
	LaunchedAt    *time.Time       `json:"launched_at"`
	OrgID         *uuid.UUID       `json:"org_id"`
	OrgName       string           `json:"org_name"`
	Owner         map[string]any   `json:"owner"`
	Subscription  map[string]any   `json:"subscription"`
	MRRMinor      int64            `json:"mrr_minor"` // plan price per month, plan currency
	MRRCurrency   string           `json:"mrr_currency"`
	GMV30         []gmvLine        `json:"gmv_30d"`
	GMVAll        []gmvLine        `json:"gmv_all"`
	Domains       []map[string]any `json:"domains"`
	Gateways      []map[string]any `json:"gateways"`
	Couriers      []map[string]any `json:"couriers"`
	Theme         string           `json:"theme"`
	SupportAccess map[string]any   `json:"support_access"`
	TrustFlags    []map[string]any `json:"trust_flags"`
	Deletion      map[string]any   `json:"deletion"`
	Counts        map[string]int64 `json:"counts"`
}

func (s *Service) loadStore(ctx context.Context, id uuid.UUID) (tenancy.StoreContext, error) {
	sc, err := s.d.Stores.ByID(ctx, id)
	if err != nil {
		return sc, errStoreNotFound
	}
	return sc, nil
}

func (s *Service) httpStore(_ http.ResponseWriter, r *http.Request, _ Operator) (any, error) {
	ctx := r.Context()
	id, err := uuidArg(r, "id")
	if err != nil {
		return nil, err
	}
	p := storeProfile{ID: id, Counts: map[string]int64{}}
	err = s.d.Platform.QueryRow(ctx, `SELECT st.handle::text, st.name, st.status::text, st.country, st.currency::text, st.is_development,
		st.created_at, st.closed_at, st.launched_at, st.org_id, coalesce(o.name, '')
		FROM stores st LEFT JOIN organizations o ON o.id = st.org_id WHERE st.id = $1`, id).
		Scan(&p.Handle, &p.Name, &p.Status, &p.Country, &p.Currency, &p.Development, &p.CreatedAt, &p.ClosedAt, &p.LaunchedAt, &p.OrgID, &p.OrgName)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, errStoreNotFound
	}
	if err != nil {
		return nil, err
	}
	pool := s.d.Platform
	var ownerID uuid.UUID
	var ownerEmail, ownerName string
	if err := pool.QueryRow(ctx, `SELECT u.id, u.email::text, u.name FROM store_members m JOIN users u ON u.id = m.user_id
		WHERE m.store_id = $1 AND m.kind = 'owner'`, id).Scan(&ownerID, &ownerEmail, &ownerName); err == nil {
		p.Owner = map[string]any{"id": ownerID, "email": ownerEmail, "name": ownerName}
	}
	var planKey, planName, interval, status, currency string
	var price int64
	var trialEnds *time.Time
	var periodEnd time.Time
	if err := pool.QueryRow(ctx, `SELECT p.key, p.name, p.interval, p.price_minor, p.currency, su.status::text, su.trial_ends_at, su.current_period_end
		FROM subscriptions su JOIN plans p ON p.id = su.plan_id WHERE su.store_id = $1`, id).
		Scan(&planKey, &planName, &interval, &price, &currency, &status, &trialEnds, &periodEnd); err == nil {
		p.Subscription = map[string]any{"plan_key": planKey, "plan": planName, "interval": interval, "price_minor": price, "currency": currency,
			"status": status, "trial_ends_at": trialEnds, "current_period_end": periodEnd}
		if status == "active" || status == "past_due" {
			p.MRRMinor, p.MRRCurrency = monthly(price, interval), currency
		}
	}
	gmv := func(where string) ([]gmvLine, error) {
		rows, err := pool.Query(ctx, `SELECT currency, coalesce(sum(total), 0), count(*) FROM orders
			WHERE store_id = $1 AND cancelled_at IS NULL AND NOT is_sample `+where+` GROUP BY currency ORDER BY 2 DESC`, id)
		if err != nil {
			return nil, err
		}
		return pgx.CollectRows(rows, func(r pgx.CollectableRow) (gmvLine, error) {
			var m gmvLine
			return m, r.Scan(&m.Currency, &m.Amount, &m.Orders)
		})
	}
	if p.GMV30, err = gmv(`AND processed_at > now() - interval '30 days'`); err != nil {
		return nil, err
	}
	if p.GMVAll, err = gmv(``); err != nil {
		return nil, err
	}
	maps := func(q string, args ...any) []map[string]any {
		rows, err := pool.Query(ctx, q, args...)
		if err != nil {
			return []map[string]any{}
		}
		out, _ := pgx.CollectRows(rows, pgx.RowToMap)
		if out == nil {
			out = []map[string]any{}
		}
		return out
	}
	p.Domains = maps(`SELECT hostname, kind, is_primary, dns_status, ssl_status, ssl_expires_at FROM domains WHERE store_id = $1 ORDER BY is_primary DESC, hostname`, id)
	p.Gateways = maps(`SELECT provider, enabled, test_mode, updated_at FROM payment_providers WHERE store_id = $1 ORDER BY provider`, id)
	p.Couriers = maps(`SELECT carrier, enabled, test_mode, updated_at FROM carrier_accounts WHERE store_id = $1 ORDER BY carrier`, id)
	p.TrustFlags = maps(`SELECT id, source, score, status, details, created_at FROM trust_flags WHERE store_id = $1 ORDER BY created_at DESC LIMIT 20`, id)
	_ = pool.QueryRow(ctx, `SELECT name FROM themes WHERE store_id = $1 AND role = 'main'`, id).Scan(&p.Theme)
	var setting string
	if err := pool.QueryRow(ctx, `SELECT support_access FROM store_settings WHERE store_id = $1`, id).Scan(&setting); err != nil {
		setting = authz.SupportAccessDefault
	}
	p.SupportAccess = map[string]any{"setting": setting,
		"allowed": authz.SupportAccessAllowedFor(setting, tenancy.Status(p.Status), p.Development)}
	if d := maps(`SELECT status, purge_after, export_bytes, error, report FROM store_deletions WHERE store_id = $1`, id); len(d) > 0 {
		p.Deletion = d[0]
	}
	for k, q := range map[string]string{
		"products":  `SELECT count(*) FROM products WHERE store_id = $1 AND deleted_at IS NULL AND NOT is_sample`,
		"orders":    `SELECT count(*) FROM orders WHERE store_id = $1 AND NOT is_sample`,
		"customers": `SELECT count(*) FROM customers WHERE store_id = $1 AND NOT is_sample`,
		"staff":     `SELECT count(*) FROM store_members WHERE store_id = $1 AND status = 'active'`,
		"notes":     `SELECT count(*) FROM store_notes WHERE store_id = $1`,
	} {
		var n int64
		if err := pool.QueryRow(ctx, q, id).Scan(&n); err == nil {
			p.Counts[k] = n
		}
	}
	return p, nil
}

// monthly normalises a plan price to a month.
func monthly(price int64, interval string) int64 {
	if interval == "year" {
		return price / 12
	}
	return price
}

// httpStoreTimeline merges the store's own activity log with ops actions on it.
func (s *Service) httpStoreTimeline(_ http.ResponseWriter, r *http.Request, _ Operator) (any, error) {
	id, err := uuidArg(r, "id")
	if err != nil {
		return nil, err
	}
	rows, err := s.d.Platform.Query(r.Context(), `
		(SELECT occurred_at, 'store' AS source, action, actor_type, actor_name_snapshot AS actor, resource_type, resource_id, '' AS reason
		   FROM audit_events WHERE store_id = $1 ORDER BY occurred_at DESC LIMIT 100)
		UNION ALL
		(SELECT a.occurred_at, 'ops', a.action, 'ops', coalesce(u.name, ''), a.target_type, a.target_id, a.reason
		   FROM ops_audit_events a LEFT JOIN ops_users u ON u.id = a.ops_user_id
		  WHERE a.target_type = 'store' AND a.target_id = $1::text AND a.outcome IN ('succeeded', 'failed')
		    AND a.action NOT IN ('stores.view', 'stores.timeline', 'stores.staff', 'stores.webhooks', 'stores.messages', 'stores.notes')
		  ORDER BY a.occurred_at DESC LIMIT 100)
		ORDER BY occurred_at DESC LIMIT 150`, id)
	if err != nil {
		return nil, err
	}
	list, err := pgx.CollectRows(rows, pgx.RowToMap)
	if list == nil {
		list = []map[string]any{}
	}
	return map[string]any{"data": list}, err
}

func (s *Service) httpStoreStaff(_ http.ResponseWriter, r *http.Request, _ Operator) (any, error) {
	id, err := uuidArg(r, "id")
	if err != nil {
		return nil, err
	}
	rows, err := s.d.Platform.Query(r.Context(), `SELECT m.user_id, u.email::text, u.name, m.kind::text, coalesce(m.role_key, ''), m.status::text,
		EXISTS (SELECT 1 FROM user_mfa_totp t WHERE t.user_id = u.id AND t.confirmed_at IS NOT NULL) OR EXISTS (SELECT 1 FROM user_webauthn_credentials w WHERE w.user_id = u.id) AS mfa
		FROM store_members m JOIN users u ON u.id = m.user_id WHERE m.store_id = $1 ORDER BY m.kind, u.email`, id)
	if err != nil {
		return nil, err
	}
	list, err := pgx.CollectRows(rows, pgx.RowToMap)
	return map[string]any{"data": list}, err
}

func (s *Service) httpStoreWebhooks(_ http.ResponseWriter, r *http.Request, _ Operator) (any, error) {
	id, err := uuidArg(r, "id")
	if err != nil {
		return nil, err
	}
	rows, err := s.d.Platform.Query(r.Context(), `SELECT w.id, w.topic, w.endpoint, w.status, w.failure_since, w.disabled_at, coalesce(a.name, '') AS app,
		(SELECT count(*) FROM webhook_deliveries d WHERE d.store_id = w.store_id AND d.subscription_id = w.id AND NOT d.success
		   AND d.created_at > now() - interval '7 days') AS failures_7d,
		(SELECT max(d.created_at) FROM webhook_deliveries d WHERE d.store_id = w.store_id AND d.subscription_id = w.id AND NOT d.success) AS last_failure
		FROM webhook_subscriptions w LEFT JOIN apps a ON a.store_id = w.store_id AND a.id = w.app_id
		WHERE w.store_id = $1 ORDER BY (w.failure_since IS NULL), w.created_at`, id)
	if err != nil {
		return nil, err
	}
	list, err := pgx.CollectRows(rows, pgx.RowToMap)
	return map[string]any{"data": list}, err
}

func (s *Service) httpStoreMessages(_ http.ResponseWriter, r *http.Request, _ Operator) (any, error) {
	id, err := uuidArg(r, "id")
	if err != nil {
		return nil, err
	}
	rows, err := s.d.Platform.Query(r.Context(), `SELECT id, type, channel, recipient, subject, provider, status::text, coalesce(error, '') AS error,
		created_at, sent_at FROM messages WHERE store_id = $1 ORDER BY created_at DESC LIMIT 200`, id)
	if err != nil {
		return nil, err
	}
	list, err := pgx.CollectRows(rows, pgx.RowToMap)
	return map[string]any{"data": list}, err
}

// ---------- lifecycle ----------

// opsCtx marks writes made on the platform's behalf so the merchant's
// activity log shows "Sooquna" (actor_type ops).
func opsCtx(ctx context.Context, o Operator) context.Context {
	return audit.WithActor(ctx, audit.Actor{Type: "ops", ID: o.SessionID.String(), Name: "Sooquna"})
}

// storeAudit writes an entry in the store's own activity log.
func (s *Service) storeAudit(ctx context.Context, o Operator, storeID uuid.UUID, e audit.Entry) error {
	return s.d.Tenant.WithStore(opsCtx(ctx, o), storeID, func(tx db.TenantTx) error {
		return audit.Write(opsCtx(ctx, o), tx, e)
	})
}

// invalidate makes a change visible everywhere at once: the store context
// cache and the store's cache epoch (every cached storefront page).
func (s *Service) invalidate(ctx context.Context, storeID uuid.UUID) error {
	if err := s.d.Stores.InvalidateStore(ctx, storeID); err != nil {
		return err
	}
	return cache.ForStore(storeID).BumpEpoch(ctx, s.d.Cache)
}

func (s *Service) setStatus(ctx context.Context, o Operator, id uuid.UUID, to tenancy.Status, reason string, allowFromClosed bool) (string, error) {
	var from string
	err := pgx.BeginFunc(ctx, s.d.Platform, func(tx pgx.Tx) error {
		if err := tx.QueryRow(ctx, `SELECT status::text FROM stores WHERE id = $1 FOR UPDATE`, id).Scan(&from); err != nil {
			return errStoreNotFound
		}
		cur := tenancy.Status(from)
		if !cur.CanTransitionTo(to) && (!allowFromClosed || cur != tenancy.StatusClosed) {
			return errs.Conflict("invalid_transition", "A "+from+" store can't become "+string(to)+".")
		}
		_, err := tx.Exec(ctx, `UPDATE stores SET status = $2::store_status,
			closed_at = CASE WHEN $2 = 'closed' THEN now() WHEN status = 'closed' THEN NULL ELSE closed_at END, version = version + 1
			WHERE id = $1`, id, string(to))
		return err
	})
	if err != nil {
		return "", err
	}
	if err := s.invalidate(ctx, id); err != nil {
		return from, err
	}
	return from, s.storeAudit(ctx, o, id, audit.Entry{Action: "store.status_changed", ResourceType: "store", ResourceID: id.String(),
		Changes: map[string]audit.Change{"status": {From: from, To: string(to)}}, Metadata: map[string]any{"reason": reason}})
}

type reasonBody struct {
	Reason    string `json:"reason"`
	TicketRef string `json:"ticket_ref"`
}

func (s *Service) storeStatus(to tenancy.Status) handlerFunc {
	return func(_ http.ResponseWriter, r *http.Request, o Operator) (any, error) {
		id, err := uuidArg(r, "id")
		if err != nil {
			return nil, err
		}
		var in reasonBody
		if err := readJSON(r, &in); err != nil {
			return nil, err
		}
		target := to
		if to == tenancy.StatusActive {
			// Unfreezing returns a store to trial while its trial runs.
			var sub string
			_ = s.d.Platform.QueryRow(r.Context(), `SELECT status::text FROM subscriptions WHERE store_id = $1`, id).Scan(&sub)
			if sub == "trialing" {
				target = tenancy.StatusTrial
			}
		}
		from, err := s.setStatus(r.Context(), o, id, target, in.Reason, false)
		if err != nil {
			return nil, err
		}
		return map[string]any{"from": from, "to": target}, nil
	}
}

// httpRestoreStore reopens a closed store within its retention period.
func (s *Service) httpRestoreStore(_ http.ResponseWriter, r *http.Request, o Operator) (any, error) {
	ctx := r.Context()
	id, err := uuidArg(r, "id")
	if err != nil {
		return nil, err
	}
	var in reasonBody
	if err := readJSON(r, &in); err != nil {
		return nil, err
	}
	var closedAt *time.Time
	var deletion string
	err = s.d.Platform.QueryRow(ctx, `SELECT st.closed_at, coalesce(d.status, '') FROM stores st LEFT JOIN store_deletions d ON d.store_id = st.id
		WHERE st.id = $1 AND st.status = 'closed'`, id).Scan(&closedAt, &deletion)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, errs.Conflict("not_closed", "Only closed stores can be restored.")
	}
	if err != nil {
		return nil, err
	}
	if deletion == "purging" || deletion == "purged" || (closedAt != nil && s.now().Sub(*closedAt) > s.cfg.StoreRetention) {
		return nil, errs.Conflict("retention_passed", "This store's data has been or is being purged; it can't be restored.")
	}
	var sub string
	_ = s.d.Platform.QueryRow(ctx, `SELECT status::text FROM subscriptions WHERE store_id = $1`, id).Scan(&sub)
	to := tenancy.StatusActive
	if sub == "trialing" {
		to = tenancy.StatusTrial
	}
	if _, err := s.d.Platform.Exec(ctx, `UPDATE store_deletions SET status = 'cancelled', updated_at = now()
		WHERE store_id = $1 AND status IN ('scheduled', 'exporting', 'exported')`, id); err != nil {
		return nil, err
	}
	from, err := s.setStatus(ctx, o, id, to, in.Reason, true)
	if err != nil {
		return nil, err
	}
	return map[string]any{"from": from, "to": to}, nil
}

func (s *Service) httpPurgeCache(_ http.ResponseWriter, r *http.Request, _ Operator) (any, error) {
	id, err := uuidArg(r, "id")
	if err != nil {
		return nil, err
	}
	if _, err := s.loadStore(r.Context(), id); err != nil {
		return nil, err
	}
	return nil, s.invalidate(r.Context(), id)
}

func (s *Service) httpReindex(_ http.ResponseWriter, r *http.Request, _ Operator) (any, error) {
	id, err := uuidArg(r, "id")
	if err != nil {
		return nil, err
	}
	if _, err := s.loadStore(r.Context(), id); err != nil {
		return nil, err
	}
	res, err := s.d.Jobs.Insert(r.Context(), search.ReindexArgs{Store: jobs.Store{ID: id}}, nil)
	if err != nil {
		return nil, err
	}
	return map[string]any{"job_id": res.Job.ID}, nil
}

// httpReprovision re-runs provisioning; finished steps are skipped (06 §8).
func (s *Service) httpReprovision(_ http.ResponseWriter, r *http.Request, _ Operator) (any, error) {
	id, err := uuidArg(r, "id")
	if err != nil {
		return nil, err
	}
	if _, err := s.loadStore(r.Context(), id); err != nil {
		return nil, err
	}
	res, err := s.d.Jobs.Insert(r.Context(), store.ProvisionArgs{Store: jobs.Store{ID: id}}, nil)
	if err != nil {
		return nil, err
	}
	return map[string]any{"job_id": res.Job.ID, "skipped_duplicate": res.UniqueSkippedAsDuplicate}, nil
}

// httpResetStorefrontPassword sets a new storefront password (the store
// stays behind its password page) and shows it once, for the merchant.
func (s *Service) httpResetStorefrontPassword(_ http.ResponseWriter, r *http.Request, o Operator) (any, error) {
	ctx := r.Context()
	id, err := uuidArg(r, "id")
	if err != nil {
		return nil, err
	}
	var in reasonBody
	if err := readJSON(r, &in); err != nil {
		return nil, err
	}
	pw := strings.ToLower(crypto.NewToken()[:12])
	err = s.d.Tenant.WithStore(opsCtx(ctx, o), id, func(tx db.TenantTx) error {
		tag, err := tx.Exec(ctx, `UPDATE store_settings SET storefront_password_hash = $1, password_protected = true`, s.d.Hasher.Hash(pw))
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 {
			return errStoreNotFound
		}
		return audit.Write(opsCtx(ctx, o), tx, audit.Entry{Action: "store.storefront_password_reset", ResourceType: "store", ResourceID: id.String(),
			Metadata: map[string]any{"reason": in.Reason}})
	})
	if err != nil {
		return nil, err
	}
	return map[string]any{"password": pw}, s.invalidate(ctx, id)
}

// ---------- billing actions on a store ----------

func (s *Service) httpChangePlan(_ http.ResponseWriter, r *http.Request, o Operator) (any, error) {
	ctx := r.Context()
	id, err := uuidArg(r, "id")
	if err != nil {
		return nil, err
	}
	var in struct {
		reasonBody
		PlanID uuid.UUID `json:"plan_id"`
	}
	if err := readJSON(r, &in); err != nil {
		return nil, err
	}
	var from, to string
	err = pgx.BeginFunc(ctx, s.d.Platform, func(tx pgx.Tx) error {
		if err := tx.QueryRow(ctx, `SELECT p.key FROM subscriptions su JOIN plans p ON p.id = su.plan_id WHERE su.store_id = $1 FOR UPDATE OF su`, id).
			Scan(&from); err != nil {
			return errs.NotFound("no_subscription", "This store has no subscription.")
		}
		if err := tx.QueryRow(ctx, `SELECT key FROM plans WHERE id = $1 AND active`, in.PlanID).Scan(&to); err != nil {
			return errs.Invalid("invalid_plan", "Choose an active plan.")
		}
		_, err := tx.Exec(ctx, `UPDATE subscriptions SET plan_id = $2, version = version + 1 WHERE store_id = $1`, id, in.PlanID)
		return err
	})
	if err != nil {
		return nil, err
	}
	s.d.Services.Billing.InvalidatePlan(ctx, id)
	if err := s.invalidate(ctx, id); err != nil {
		return nil, err
	}
	return map[string]any{"from": from, "to": to}, s.storeAudit(ctx, o, id, audit.Entry{Action: "subscription.plan_changed", ResourceType: "store",
		ResourceID: id.String(), Changes: map[string]audit.Change{"plan": {From: from, To: to}}, Metadata: map[string]any{"by": "Sooquna", "reason": in.Reason}})
}

func (s *Service) httpExtendTrial(_ http.ResponseWriter, r *http.Request, o Operator) (any, error) {
	ctx := r.Context()
	id, err := uuidArg(r, "id")
	if err != nil {
		return nil, err
	}
	var in struct {
		reasonBody
		Days int `json:"days"`
	}
	if err := readJSON(r, &in); err != nil {
		return nil, err
	}
	if in.Days < 1 || in.Days > 60 {
		return nil, errs.Invalid("invalid_days", "Extend by 1 to 60 days.")
	}
	var ends time.Time
	err = s.d.Platform.QueryRow(ctx, `UPDATE subscriptions SET trial_ends_at = greatest(trial_ends_at, now()) + make_interval(days => $2),
		current_period_end = greatest(trial_ends_at, now()) + make_interval(days => $2), trial_reminders_sent = 0, version = version + 1
		WHERE store_id = $1 AND status = 'trialing' RETURNING trial_ends_at`, id, in.Days).Scan(&ends)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, errs.Conflict("not_trialing", "Only stores on a trial can have it extended.")
	}
	if err != nil {
		return nil, err
	}
	s.d.Services.Billing.InvalidatePlan(ctx, id)
	return map[string]any{"trial_ends_at": ends}, s.storeAudit(ctx, o, id, audit.Entry{Action: "subscription.trial_extended", ResourceType: "store",
		ResourceID: id.String(), Metadata: map[string]any{"days": in.Days, "trial_ends_at": ends}})
}

func (s *Service) httpAddCredit(_ http.ResponseWriter, r *http.Request, o Operator) (any, error) {
	ctx := r.Context()
	id, err := uuidArg(r, "id")
	if err != nil {
		return nil, err
	}
	var in struct {
		reasonBody
		AmountMinor int64      `json:"amount_minor"`
		Currency    string     `json:"currency"`
		ExpiresAt   *time.Time `json:"expires_at"`
	}
	if err := readJSON(r, &in); err != nil {
		return nil, err
	}
	if in.AmountMinor <= 0 || in.AmountMinor > 1_000_000_00 || len(in.Currency) != 3 {
		return nil, errs.Invalid("invalid_credit", "Give a positive amount and a currency.")
	}
	cid := ids.New()
	_, err = s.d.Platform.Exec(ctx, `INSERT INTO billing_credits (id, org_id, store_id, amount_minor, currency, reason, expires_at, created_by)
		SELECT $1, org_id, id, $3, upper($4), $5, $6, $7 FROM stores WHERE id = $2`, cid, id, in.AmountMinor, in.Currency, in.Reason, in.ExpiresAt, o.Email)
	if err != nil {
		return nil, err
	}
	return map[string]any{"id": cid}, s.storeAudit(ctx, o, id, audit.Entry{Action: "billing.credit_added", ResourceType: "store", ResourceID: id.String(),
		Metadata: map[string]any{"amount_minor": in.AmountMinor, "currency": strings.ToUpper(in.Currency)}})
}

// ---------- notes ----------

func (s *Service) httpNotes(_ http.ResponseWriter, r *http.Request, _ Operator) (any, error) {
	id, err := uuidArg(r, "id")
	if err != nil {
		return nil, err
	}
	rows, err := s.d.Platform.Query(r.Context(), `SELECT n.id, n.body, n.pinned, n.created_at, u.name AS author FROM store_notes n
		JOIN ops_users u ON u.id = n.ops_user_id WHERE n.store_id = $1 ORDER BY n.pinned DESC, n.created_at DESC`, id)
	if err != nil {
		return nil, err
	}
	list, err := pgx.CollectRows(rows, pgx.RowToMap)
	if list == nil {
		list = []map[string]any{}
	}
	return map[string]any{"data": list}, err
}

func (s *Service) httpAddNote(_ http.ResponseWriter, r *http.Request, o Operator) (any, error) {
	id, err := uuidArg(r, "id")
	if err != nil {
		return nil, err
	}
	var in struct {
		Body   string `json:"body"`
		Pinned bool   `json:"pinned"`
	}
	if err := readJSON(r, &in); err != nil {
		return nil, err
	}
	in.Body = strings.TrimSpace(in.Body)
	if in.Body == "" || len(in.Body) > 10000 {
		return nil, errs.Invalid("invalid_note", "Write a note (up to 10,000 characters).")
	}
	nid := ids.New()
	_, err = s.d.Platform.Exec(r.Context(), `INSERT INTO store_notes (store_id, id, ops_user_id, body, pinned) VALUES ($1, $2, $3, $4, $5)`,
		id, nid, o.UserID, in.Body, in.Pinned)
	return map[string]any{"id": nid}, err
}
