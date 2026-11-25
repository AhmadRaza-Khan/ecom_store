// Package customers owns customer records, addresses, marketing consent,
// segments, merge/dedupe, privacy requests and storefront customer accounts
// (specs 10, 01 §4).
package customers

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"strconv"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/redis/go-redis/v9"

	"github.com/sooquna/sooquna/internal/audit"
	"github.com/sooquna/sooquna/internal/authz"
	"github.com/sooquna/sooquna/internal/catalog"
	"github.com/sooquna/sooquna/internal/customers/customersdb"
	"github.com/sooquna/sooquna/internal/identity"
	"github.com/sooquna/sooquna/internal/media"
	"github.com/sooquna/sooquna/internal/notify"
	"github.com/sooquna/sooquna/internal/outbox"
	"github.com/sooquna/sooquna/internal/platform/address"
	"github.com/sooquna/sooquna/internal/platform/db"
	"github.com/sooquna/sooquna/internal/platform/errs"
	"github.com/sooquna/sooquna/internal/platform/httpx"
	"github.com/sooquna/sooquna/internal/platform/ids"
	"github.com/sooquna/sooquna/internal/platform/jobs"
	"github.com/sooquna/sooquna/internal/platform/money"
	"github.com/sooquna/sooquna/internal/tenancy"
)

const resourceCustomer = "customer"

var (
	ErrNotFound        = errs.NotFound("customer_not_found", "Customer not found.")
	ErrVersionConflict = errs.Conflict("version_conflict", "This customer was changed by someone else. Reload to see their changes.")
	ErrPIIRequired     = errs.Forbidden("pii_required", "You need permission to see customer contact details to change them.")
)

type Config struct {
	// StorefrontURL is the store's public base URL (account invites).
	StorefrontURL func(handle string) string
	Argon2        identity.Argon2Params
	// ClientIPSource: where the buyer's IP comes from (rate limits).
	ClientIPSource httpx.ClientIPSource
}

type Service struct {
	cfg        Config
	tdb        *db.TenantDB
	pool       *pgxpool.Pool // sooquna_platform: platform-wide sweeps
	jobs       *jobs.Client
	rc         redis.Cmdable
	events     outbox.Emitter
	catalog    *catalog.Service
	media      *media.Service
	notify     *notify.Service
	ids        *identity.Service // step-up checks (admin); nil on the storefront
	hasherOnce sync.Once
	hasher     *identity.Hasher
	throttle   *identity.Throttle
	log        *slog.Logger
}

func NewService(cfg Config, tdb *db.TenantDB, pool *pgxpool.Pool, jc *jobs.Client, rc redis.Cmdable, cat *catalog.Service, ms *media.Service,
	nt *notify.Service, idsvc *identity.Service, log *slog.Logger) *Service {
	return &Service{cfg: cfg, tdb: tdb, pool: pool, jobs: jc, rc: rc, events: outbox.Emitter{Jobs: jc}, catalog: cat, media: ms, notify: nt,
		ids: idsvc, throttle: identity.NewThrottle(rc), log: log}
}

// passwords returns the customer password hasher, built on first use (only
// the storefront hashes passwords; api and worker never pay for it).
func (s *Service) passwords() *identity.Hasher {
	s.hasherOnce.Do(func() {
		p := s.cfg.Argon2
		if p.Iterations == 0 || p.MemoryKiB == 0 || p.Parallelism == 0 {
			p = identity.Argon2Params{MemoryKiB: 64 * 1024, Iterations: 3, Parallelism: 2} // specs 01 §7
		}
		s.hasher = identity.NewHasher(p)
	})
	return s.hasher
}

func current(ctx context.Context) tenancy.StoreContext {
	sc, _ := tenancy.FromContext(ctx)
	return sc
}

func (s *Service) inStore(ctx context.Context, fn func(tx db.TenantTx, q *customersdb.Queries) error) error {
	return s.tdb.WithStore(ctx, current(ctx).ID, func(tx db.TenantTx) error {
		return fn(tx, customersdb.New(tx))
	})
}

func fieldErr(field, code, msg string) error {
	return errs.Invalid("invalid_"+code, msg, errs.FieldError{Field: field, Code: code, Message: msg})
}

func isUnique(err error, constraint string) bool {
	var pg *pgconn.PgError
	return errors.As(err, &pg) && pg.Code == "23505" && pg.ConstraintName == constraint
}

// ---------- views ----------

type Consent struct {
	State      string     `json:"state"` // not_subscribed | pending | subscribed | unsubscribed
	OptInLevel string     `json:"opt_in_level"`
	UpdatedAt  *time.Time `json:"updated_at"`
}

type Address struct {
	ID uuid.UUID `json:"id"`
	address.Address
	IsDefault bool `json:"is_default"`
}

type Customer struct {
	ID                    uuid.UUID  `json:"id"`
	Email                 *string    `json:"email"`
	Phone                 *string    `json:"phone"`
	FirstName             string     `json:"first_name"`
	LastName              string     `json:"last_name"`
	DisplayName           string     `json:"display_name"`
	Locale                string     `json:"locale"`
	State                 string     `json:"state"`
	Note                  string     `json:"note"`
	Tags                  []string   `json:"tags"`
	TaxExempt             bool       `json:"tax_exempt"`
	TaxExemptions         []string   `json:"tax_exemptions"`
	EmailMarketing        Consent    `json:"email_marketing"`
	SMSMarketing          Consent    `json:"sms_marketing"`
	WhatsAppMarketing     Consent    `json:"whatsapp_marketing"`
	AcceptsEmailMarketing bool       `json:"accepts_email_marketing"`
	AcceptsSMSMarketing   bool       `json:"accepts_sms_marketing"`
	OrdersCount           int        `json:"orders_count"`
	AmountSpent           string     `json:"amount_spent"`
	AverageOrderValue     string     `json:"average_order_value"`
	Currency              string     `json:"currency"`
	FirstOrderAt          *time.Time `json:"first_order_at"`
	LastOrderAt           *time.Time `json:"last_order_at"`
	DefaultAddress        *Address   `json:"default_address"`
	Addresses             []Address  `json:"addresses,omitempty"` // detail only
	PIIMasked             bool       `json:"pii_masked"`
	ErasedAt              *time.Time `json:"erased_at,omitempty"`
	CreatedAt             time.Time  `json:"created_at"`
	UpdatedAt             time.Time  `json:"updated_at"`
	Version               int32      `json:"version"`
}

func displayName(first, last string, email, phone *string) string {
	if n := joinName(first, last); n != "" {
		return n
	}
	if email != nil {
		return *email
	}
	if phone != nil {
		return *phone
	}
	return ""
}

func joinName(first, last string) string {
	switch {
	case first == "":
		return last
	case last == "":
		return first
	}
	return first + " " + last
}

func decimal(amount int64, currency string) string {
	m, err := money.New(amount, currency)
	if err != nil {
		return strconv.FormatInt(amount, 10)
	}
	return m.Decimal()
}

func customerView(c customersdb.Customer, tags []string, def *customersdb.CustomerAddress, pii bool) Customer {
	out := Customer{ID: c.ID, Email: c.Email, Phone: c.Phone, FirstName: c.FirstName, LastName: c.LastName,
		DisplayName: displayName(c.FirstName, c.LastName, c.Email, c.Phone), Locale: c.Locale, State: string(c.State), Note: c.Note,
		Tags: tags, TaxExempt: c.TaxExempt, TaxExemptions: c.TaxExemptions,
		EmailMarketing:        Consent{State: c.EmailMarketingState, OptInLevel: c.EmailOptInLevel, UpdatedAt: c.EmailConsentUpdatedAt},
		SMSMarketing:          Consent{State: c.SmsMarketingState, OptInLevel: c.SmsOptInLevel, UpdatedAt: c.SmsConsentUpdatedAt},
		WhatsAppMarketing:     Consent{State: c.WhatsappMarketingState, OptInLevel: "single_opt_in", UpdatedAt: c.WhatsappConsentUpdatedAt},
		AcceptsEmailMarketing: c.EmailMarketingState == "subscribed", AcceptsSMSMarketing: c.SmsMarketingState == "subscribed",
		OrdersCount: int(c.OrdersCount), AmountSpent: decimal(c.TotalSpent, c.Currency), Currency: c.Currency,
		FirstOrderAt: c.FirstOrderAt, LastOrderAt: c.LastOrderAt, ErasedAt: c.ErasedAt, CreatedAt: c.CreatedAt, UpdatedAt: c.UpdatedAt, Version: c.Version}
	out.AverageOrderValue = decimal(0, c.Currency)
	if c.OrdersCount > 0 {
		out.AverageOrderValue = decimal(c.TotalSpent/int64(c.OrdersCount), c.Currency)
	}
	if out.Tags == nil {
		out.Tags = []string{}
	}
	if def != nil {
		a := addressView(*def, pii)
		out.DefaultAddress = &a
	}
	if !pii {
		maskCustomer(&out)
	}
	return out
}

// maskCustomer hides contact details from staff without customers.view_pii
// (specs 10 §5): a***@example.com, ••••••34.
func maskCustomer(c *Customer) {
	c.PIIMasked = true
	if c.Email != nil {
		m := authz.MaskEmail(*c.Email)
		c.Email = &m
	}
	if c.Phone != nil {
		m := authz.MaskPhone(*c.Phone)
		c.Phone = &m
	}
	if c.DisplayName != "" && joinName(c.FirstName, c.LastName) == "" {
		c.DisplayName = "•••"
		if c.Email != nil {
			c.DisplayName = *c.Email
		}
	}
}

func numericFloat(n pgtype.Numeric) *float64 {
	if !n.Valid {
		return nil
	}
	f, err := n.Float64Value()
	if err != nil || !f.Valid {
		return nil
	}
	return &f.Float64
}

func floatNumeric(f *float64) pgtype.Numeric {
	var n pgtype.Numeric
	if f != nil {
		_ = n.Scan(strconv.FormatFloat(*f, 'f', 6, 64))
	}
	return n
}

func addressView(a customersdb.CustomerAddress, pii bool) Address {
	extra := map[string]string{}
	_ = json.Unmarshal(a.Extra, &extra)
	out := Address{ID: a.ID, IsDefault: a.IsDefault, Address: address.Address{FirstName: a.FirstName, LastName: a.LastName, Company: a.Company,
		Address1: a.Address1, Address2: a.Address2, City: a.City, ProvinceCode: a.ProvinceCode, Zip: a.Zip, CountryCode: a.CountryCode,
		Phone: a.Phone, Extra: extra, Latitude: numericFloat(a.Latitude), Longitude: numericFloat(a.Longitude)}}
	if !pii {
		// City, region and country stay: they place the customer without
		// identifying them.
		out.Address1, out.Address2, out.Zip, out.Latitude, out.Longitude = "•••", "", "", nil, nil
		if out.Phone != "" {
			out.Phone = authz.MaskPhone(out.Phone)
		}
		for k := range out.Extra {
			out.Extra[k] = "•••"
		}
	}
	return out
}

// load returns the full customer (tags, addresses) inside tx.
func (s *Service) load(ctx context.Context, q *customersdb.Queries, c customersdb.Customer) (Customer, error) {
	tags, err := q.CustomerTags(ctx, c.ID)
	if err != nil {
		return Customer{}, err
	}
	addrs, err := q.ListAddresses(ctx, c.ID)
	if err != nil {
		return Customer{}, err
	}
	pii := authz.CanSeePII(ctx)
	var def *customersdb.CustomerAddress
	if len(addrs) > 0 && addrs[0].IsDefault {
		def = &addrs[0]
	}
	out := customerView(c, tags, def, pii)
	out.Addresses = make([]Address, len(addrs))
	for i, a := range addrs {
		out.Addresses[i] = addressView(a, pii)
	}
	return out, nil
}

// Get returns a customer. A merged customer's id resolves to the customer it
// was merged into (specs 10 §4: the old id redirects).
func (s *Service) Get(ctx context.Context, id uuid.UUID) (Customer, error) {
	if err := authz.Require(ctx, authz.CustomersView); err != nil {
		return Customer{}, err
	}
	var out Customer
	err := s.inStore(ctx, func(_ db.TenantTx, q *customersdb.Queries) error {
		c, err := s.resolve(ctx, q, id)
		if err != nil {
			return err
		}
		out, err = s.load(ctx, q, c)
		return err
	})
	return out, err
}

func (s *Service) resolve(ctx context.Context, q *customersdb.Queries, id uuid.UUID) (customersdb.Customer, error) {
	for range 10 { // merge chains are short; the bound stops cycles
		c, err := q.GetCustomerAny(ctx, id)
		if errors.Is(err, pgx.ErrNoRows) {
			return c, ErrNotFound
		}
		if err != nil {
			return c, err
		}
		if c.MergedIntoID != nil {
			id = *c.MergedIntoID
			continue
		}
		if c.DeletedAt != nil {
			return c, ErrNotFound
		}
		return c, nil
	}
	return customersdb.Customer{}, ErrNotFound
}

// mustGet loads a live customer for writes.
func mustGet(ctx context.Context, q *customersdb.Queries, id uuid.UUID) (customersdb.Customer, error) {
	c, err := q.GetCustomerForUpdate(ctx, id)
	if errors.Is(err, pgx.ErrNoRows) {
		return c, ErrNotFound
	}
	return c, err
}

// ---------- timeline ----------

// record writes a timeline event for the current actor.
func (s *Service) record(ctx context.Context, tx db.TenantTx, customerID uuid.UUID, verb string, data map[string]any) error {
	a := audit.ActorFrom(ctx)
	raw, _ := json.Marshal(data)
	if data == nil {
		raw = []byte("{}")
	}
	typ := a.Type
	if typ == "" {
		typ = "system"
	}
	_, err := customersdb.New(tx).InsertEvent(ctx, customersdb.InsertEventParams{StoreID: tx.StoreID(), ID: ids.New(), CustomerID: customerID,
		Kind: "event", Verb: verb, Data: raw, AuthorType: typ, AuthorID: a.ID, AuthorName: a.Name})
	return err
}

func (s *Service) emit(ctx context.Context, tx db.TenantTx, typ string, id uuid.UUID, data map[string]any) error {
	return s.events.Emit(ctx, tx, typ, outbox.Resource{Type: resourceCustomer, ID: id.String()}, data)
}
