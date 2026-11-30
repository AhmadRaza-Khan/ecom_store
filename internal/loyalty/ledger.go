package loyalty

import (
	"context"
	"crypto/rand"
	"errors"
	"log/slog"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sooquna/sooquna/internal/account"
	"github.com/sooquna/sooquna/internal/authz"
	"github.com/sooquna/sooquna/internal/catalog"
	"github.com/sooquna/sooquna/internal/customers"
	"github.com/sooquna/sooquna/internal/discounts"
	"github.com/sooquna/sooquna/internal/notify"
	"github.com/sooquna/sooquna/internal/outbox"
	"github.com/sooquna/sooquna/internal/platform/db"
	"github.com/sooquna/sooquna/internal/platform/errs"
	"github.com/sooquna/sooquna/internal/platform/httpx"
	"github.com/sooquna/sooquna/internal/platform/ids"
	"github.com/sooquna/sooquna/internal/platform/jobs"
	"github.com/sooquna/sooquna/internal/platform/ratelimit"
	"github.com/sooquna/sooquna/internal/tenancy"
)

type Config struct {
	StorefrontURL  func(handle string) string // the store's storefront base URL (links in emails)
	ClientIPSource httpx.ClientIPSource
}

type Service struct {
	cfg       Config
	tdb       *db.TenantDB
	platform  *pgxpool.Pool
	stores    *tenancy.Resolver
	discounts *discounts.Service
	customers *customers.Service
	catalog   *catalog.Service
	notify    *notify.Service
	account   *account.Service
	jobs      *jobs.Client
	events    outbox.Emitter
	limiter   *ratelimit.Limiter
	log       *slog.Logger
	now       func() time.Time
}

func NewService(cfg Config, tdb *db.TenantDB, platform *pgxpool.Pool, stores *tenancy.Resolver, disc *discounts.Service, cust *customers.Service,
	cat *catalog.Service, n *notify.Service, acct *account.Service, jc *jobs.Client, limiter *ratelimit.Limiter, log *slog.Logger) *Service {
	s := &Service{cfg: cfg, tdb: tdb, platform: platform, stores: stores, discounts: disc, customers: cust, catalog: cat, notify: n, account: acct,
		jobs: jc, events: outbox.Emitter{Jobs: jc}, limiter: limiter, log: log, now: time.Now}
	if acct != nil {
		acct.AddNav(account.NavItem{Label: "nav.rewards", Href: "/account/rewards", Show: s.navShown})
	}
	return s
}

// SetClock replaces the clock (tests).
func (s *Service) SetClock(now func() time.Time) { s.now = now }

func current(ctx context.Context) tenancy.StoreContext {
	sc, _ := tenancy.FromContext(ctx)
	return sc
}

func (s *Service) inStore(ctx context.Context, fn func(tx db.TenantTx) error) error {
	return s.tdb.WithStore(ctx, current(ctx).ID, fn)
}

// system acts for the platform (points from events and jobs).
func system(ctx context.Context, storeID uuid.UUID) context.Context {
	return authz.WithEffective(ctx, authz.Effective{StoreID: storeID, Kind: "system", ActorName: "Sooquna",
		Permissions: []authz.Permission{authz.CustomersView, authz.CustomersEdit, authz.DiscountsManage}})
}

// Account is a customer's points.
type Account struct {
	CustomerID     uuid.UUID  `json:"customer_id"`
	Available      int64      `json:"points_available"`
	Pending        int64      `json:"points_pending"`
	Lifetime       int64      `json:"lifetime_points"`
	Tier           string     `json:"tier"`
	TierSince      *time.Time `json:"tier_since"`
	TierExpiresAt  *time.Time `json:"tier_expires_at"`
	ReferralCode   string     `json:"referral_code"`
	JoinedAt       *time.Time `json:"joined_at"`
	LastActivityAt time.Time  `json:"last_activity_at"`
	CreatedAt      time.Time  `json:"created_at"`
}

const accountCols = `customer_id, points_available, points_pending, lifetime_points, tier, tier_since, tier_expires_at, referral_code, joined_at,
	last_activity_at, created_at`

func scanAccount(r pgx.Row) (Account, error) {
	var a Account
	err := r.Scan(&a.CustomerID, &a.Available, &a.Pending, &a.Lifetime, &a.Tier, &a.TierSince, &a.TierExpiresAt, &a.ReferralCode, &a.JoinedAt,
		&a.LastActivityAt, &a.CreatedAt)
	return a, err
}

var ErrNoAccount = errs.NotFound("loyalty_account_not_found", "This customer has no points yet.")

func accountIn(ctx context.Context, tx db.TenantTx, customerID uuid.UUID, lock bool) (Account, error) {
	q := `SELECT ` + accountCols + ` FROM loyalty_accounts WHERE customer_id = $1`
	if lock {
		q += ` FOR UPDATE`
	}
	a, err := scanAccount(tx.QueryRow(ctx, q, customerID))
	if errors.Is(err, pgx.ErrNoRows) {
		return a, ErrNoAccount
	}
	return a, err
}

const codeAlphabet = "ABCDEFGHJKLMNPQRSTUVWXYZ23456789"

func referralCode() string {
	b := make([]byte, 8)
	_, _ = rand.Read(b)
	for i := range b {
		b[i] = codeAlphabet[int(b[i])%len(codeAlphabet)]
	}
	return string(b)
}

// ensureAccount returns the customer's account, opening one if needed.
func (s *Service) ensureAccount(ctx context.Context, tx db.TenantTx, customerID uuid.UUID) (Account, error) {
	a, err := accountIn(ctx, tx, customerID, true)
	if !errors.Is(err, ErrNoAccount) {
		return a, err
	}
	for range 5 {
		tag, err := tx.Exec(ctx, `INSERT INTO loyalty_accounts (store_id, customer_id, referral_code) VALUES ($1, $2, $3)
			ON CONFLICT DO NOTHING`, tx.StoreID(), customerID, referralCode())
		if err != nil {
			return a, err
		}
		if tag.RowsAffected() == 1 {
			break
		}
		// A code clash (rare) or a concurrent open: look again.
		if a, err = accountIn(ctx, tx, customerID, true); err == nil {
			return a, nil
		}
	}
	return accountIn(ctx, tx, customerID, true)
}

// Txn is one ledger row to post.
type Txn struct {
	CustomerID  uuid.UUID
	Kind        string // earn | pending | release | redeem | reverse | expire | adjust
	Bucket      string // available | pending
	Points      int64
	Source      string
	SourceKey   string // "" = no idempotency
	OrderID     *uuid.UUID
	RewardID    string
	RewardCode  string
	ReferralID  *uuid.UUID
	Note        string
	Actor       string
	AvailableAt *time.Time
}

// Transaction is a ledger row as shown.
type Transaction struct {
	ID          uuid.UUID  `json:"id"`
	Kind        string     `json:"kind"`
	Bucket      string     `json:"bucket"`
	Points      int64      `json:"points"`
	Source      string     `json:"source"`
	OrderID     *uuid.UUID `json:"order_id"`
	RewardID    string     `json:"reward_id,omitempty"`
	RewardCode  string     `json:"reward_code,omitempty"`
	Note        string     `json:"note,omitempty"`
	Actor       string     `json:"actor,omitempty"`
	AvailableAt *time.Time `json:"available_at"`
	CreatedAt   time.Time  `json:"created_at"`
}

// post writes a row and moves the account's balances, in tx. With a
// SourceKey a row is written once; posted says whether it was.
func (s *Service) post(ctx context.Context, tx db.TenantTx, t Txn) (bool, error) {
	if t.Points == 0 {
		return false, nil
	}
	var key *string
	if t.SourceKey != "" {
		key = &t.SourceKey
	}
	id := ids.New()
	tag, err := tx.Exec(ctx, `INSERT INTO loyalty_transactions (store_id, id, customer_id, kind, bucket, points, source, source_key, order_id, reward_id,
		reward_code, referral_id, note, actor, available_at)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, nullif($10, ''), nullif($11, ''), $12, $13, $14, $15) ON CONFLICT DO NOTHING`,
		tx.StoreID(), id, t.CustomerID, t.Kind, t.Bucket, t.Points, t.Source, key, t.OrderID, t.RewardID, t.RewardCode, t.ReferralID, t.Note, t.Actor,
		t.AvailableAt)
	if err != nil || tag.RowsAffected() == 0 {
		return false, err
	}
	lifetime := int64(0)
	if t.Bucket == "available" && t.Points > 0 && (t.Kind == "earn" || t.Kind == "release" || t.Kind == "adjust") {
		lifetime = t.Points
	}
	col := "points_available"
	if t.Bucket == "pending" {
		col = "points_pending"
	}
	activity := t.Kind == "earn" || t.Kind == "release" || t.Kind == "redeem" || t.Kind == "adjust" || t.Kind == "pending"
	if _, err := tx.Exec(ctx, `UPDATE loyalty_accounts SET `+col+` = `+col+` + $2, lifetime_points = lifetime_points + $3,
		last_activity_at = CASE WHEN $4 THEN now() ELSE last_activity_at END WHERE customer_id = $1`, t.CustomerID, t.Points, lifetime, activity); err != nil {
		return false, err
	}
	if err := s.events.Emit(ctx, tx, "loyalty.transaction_created", outbox.Resource{Type: "loyalty_account", ID: t.CustomerID.String()},
		map[string]any{"transaction_id": id.String(), "kind": t.Kind, "bucket": t.Bucket, "points": t.Points, "source": t.Source}); err != nil {
		return false, err
	}
	return true, nil
}

func transactionsIn(ctx context.Context, tx db.TenantTx, customerID uuid.UUID, limit int) ([]Transaction, error) {
	rows, err := tx.Query(ctx, `SELECT id, kind, bucket, points, source, order_id, coalesce(reward_id, ''), coalesce(reward_code, ''), note, actor,
		available_at, created_at FROM loyalty_transactions WHERE customer_id = $1 ORDER BY created_at DESC, id LIMIT $2`, customerID, limit)
	if err != nil {
		return nil, err
	}
	out, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (Transaction, error) {
		var t Transaction
		return t, r.Scan(&t.ID, &t.Kind, &t.Bucket, &t.Points, &t.Source, &t.OrderID, &t.RewardID, &t.RewardCode, &t.Note, &t.Actor,
			&t.AvailableAt, &t.CreatedAt)
	})
	if out == nil {
		out = []Transaction{}
	}
	return out, err
}

// pointsName is the points' name in a language.
func (p Program) pointsName(lang string) string {
	if strings.HasPrefix(lang, "ar") && p.Earn.PointsNameAR != "" {
		return p.Earn.PointsNameAR
	}
	return p.Earn.PointsName
}

// tierOf finds a tier by key.
func (p Program) tierOf(key string) (Tier, bool) {
	for _, t := range p.Tiers {
		if t.Key == key {
			return t, true
		}
	}
	return Tier{}, false
}

func (p Program) tierRank(key string) int {
	for i, t := range p.Tiers {
		if t.Key == key {
			return i
		}
	}
	return -1
}

// multiplier is the earn multiplier (percent) of an account's tier.
func (p Program) multiplier(a Account) int64 {
	if t, ok := p.tierOf(a.Tier); ok && t.Multiplier >= 100 {
		return t.Multiplier
	}
	return 100
}
