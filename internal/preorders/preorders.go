// Package preorders is specs-v2/52: pre-orders and deposits.
//
// A variant on pre-order sells while it's out of stock, on a selling plan
// (category pre_order) that says what's paid at checkout (all, a deposit,
// or nothing) and when the rest is asked for (on release, or a date), up
// to a maximum quantity. Checkout and orders handle the sale; this package
// is the merchant's settings, the release when stock arrives, the date
// changes, and collecting the balance: charged to the same card where the
// gateway can (payments.PostPurchaseCharger), otherwise a payment link on
// the order page, with reminders.
package preorders

import (
	"context"
	"embed"
	"encoding/json"
	"errors"
	"html/template"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/riverqueue/river"

	"github.com/sooquna/sooquna/internal/account"
	"github.com/sooquna/sooquna/internal/audit"
	"github.com/sooquna/sooquna/internal/authz"
	"github.com/sooquna/sooquna/internal/checkout"
	"github.com/sooquna/sooquna/internal/features"
	"github.com/sooquna/sooquna/internal/notify"
	"github.com/sooquna/sooquna/internal/orders"
	"github.com/sooquna/sooquna/internal/outbox"
	"github.com/sooquna/sooquna/internal/payments"
	"github.com/sooquna/sooquna/internal/platform/address"
	"github.com/sooquna/sooquna/internal/platform/db"
	"github.com/sooquna/sooquna/internal/platform/errs"
	"github.com/sooquna/sooquna/internal/platform/httpx"
	"github.com/sooquna/sooquna/internal/platform/i18n"
	"github.com/sooquna/sooquna/internal/platform/ids"
	"github.com/sooquna/sooquna/internal/platform/money"
	"github.com/sooquna/sooquna/internal/tenancy"
)

//go:embed locales/*.json templates/*.html
var files embed.FS

var msgs = i18n.MustLoad(files, "locales")

var ErrNotFound = errs.NotFound("variant_not_found", "Variant not found.")

type Service struct {
	tdb      *db.TenantDB
	orders   *orders.Service
	payments *payments.Service
	notify   *notify.Service
	features *features.Service
	stores   *tenancy.Resolver
	log      *slog.Logger
}

func NewService(tdb *db.TenantDB, ord *orders.Service, pay *payments.Service, n *notify.Service, feat *features.Service, stores *tenancy.Resolver,
	acct *account.Service, log *slog.Logger) *Service {
	s := &Service{tdb: tdb, orders: ord, payments: pay, notify: n, features: feat, stores: stores, log: log}
	if acct != nil {
		acct.AddOrderPanel(s.panel)
	}
	return s
}

func current(ctx context.Context) tenancy.StoreContext {
	sc, _ := tenancy.FromContext(ctx)
	return sc
}

func (s *Service) inStore(ctx context.Context, fn func(tx db.TenantTx) error) error {
	return s.tdb.WithStore(ctx, current(ctx).ID, fn)
}

func (s *Service) forStore(ctx context.Context, storeID uuid.UUID) (context.Context, error) {
	if sc, ok := tenancy.FromContext(ctx); ok && sc.ID == storeID {
		return ctx, nil
	}
	sc, err := s.stores.ByID(ctx, storeID)
	if err != nil {
		return ctx, err
	}
	return tenancy.NewContext(ctx, sc), nil
}

func fieldErr(field, code, msg string) error {
	return errs.Invalid("invalid_"+code, msg, errs.FieldError{Field: field, Code: code, Message: msg})
}

func decimal(amount int64, currency string) string {
	m, err := money.New(amount, currency)
	if err != nil {
		return ""
	}
	return m.Decimal()
}

func display(amount int64, currency string) string { return currency + " " + decimal(amount, currency) }

// Rules is the store feature for checkout (checkout.PreorderRules).
func (s *Service) Rules(ctx context.Context, tx db.TenantTx) (bool, bool) {
	set, err := s.features.Enabled(ctx, tx)
	if err != nil {
		return false, false
	}
	return set.On(features.Preorders), set.Bool(features.Preorders, "separate_checkout")
}

// ---------- the merchant's settings ----------

type Settings struct {
	VariantID        uuid.UUID  `json:"variant_id"`
	Enabled          bool       `json:"enabled"`
	DepositType      string     `json:"deposit_type"` // full | percentage | fixed | later
	DepositValue     string     `json:"deposit_value"`
	BalanceDue       string     `json:"balance_due"` // fulfillment | date
	BalanceDueAt     *time.Time `json:"balance_due_at"`
	ExpectedShipDate string     `json:"expected_ship_date"`
	MaxQty           *int       `json:"max_qty"`
	SoldQty          int        `json:"sold_qty"`
	Waiting          int        `json:"waiting"` // pre-ordered units not yet released
	StartsAt         *time.Time `json:"starts_at"`
	EndsAt           *time.Time `json:"ends_at"`
	AutoSwitch       bool       `json:"auto_switch"`
	Active           bool       `json:"active"` // selling as a pre-order now
}

func (s *Service) Get(ctx context.Context, variantID uuid.UUID) (Settings, error) {
	if err := authz.Require(ctx, authz.ProductsView); err != nil {
		return Settings{}, err
	}
	var out Settings
	err := s.inStore(ctx, func(tx db.TenantTx) error {
		var err error
		out, err = load(ctx, tx, variantID)
		return err
	})
	return out, err
}

func load(ctx context.Context, tx db.TenantTx, variantID uuid.UUID) (Settings, error) {
	cur := current(ctx).Currency
	out := Settings{VariantID: variantID, DepositType: "full", BalanceDue: "fulfillment", AutoSwitch: true}
	var exists bool
	if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM variants WHERE id = $1)`, variantID).Scan(&exists); err != nil {
		return out, err
	}
	if !exists {
		return out, ErrNotFound
	}
	var value int64
	err := tx.QueryRow(ctx, `SELECT s.enabled, p.deposit_type, p.deposit_value, p.balance_due, p.balance_due_at, coalesce(to_char(s.expected_ship_date, 'YYYY-MM-DD'), ''),
		s.max_qty, s.sold_qty, s.starts_at, s.ends_at, s.auto_switch, preorder_active(s.variant_id)
		FROM preorder_settings s JOIN selling_plans p ON p.store_id = s.store_id AND p.id = s.plan_id WHERE s.variant_id = $1`, variantID).
		Scan(&out.Enabled, &out.DepositType, &value, &out.BalanceDue, &out.BalanceDueAt, &out.ExpectedShipDate, &out.MaxQty, &out.SoldQty,
			&out.StartsAt, &out.EndsAt, &out.AutoSwitch, &out.Active)
	if errors.Is(err, pgx.ErrNoRows) {
		return out, nil
	}
	if err != nil {
		return out, err
	}
	switch out.DepositType {
	case "percentage":
		out.DepositValue = itoa(value)
	case "fixed":
		out.DepositValue = decimal(value, cur)
	}
	if err := tx.QueryRow(ctx, `SELECT coalesce(sum(l.quantity - l.refunded_quantity), 0) FROM order_lines l JOIN orders o ON o.store_id = l.store_id AND o.id = l.order_id
		WHERE l.variant_id = $1 AND l.selling_plan ->> 'category' = 'pre_order' AND l.selling_plan ->> 'released_at' IS NULL AND o.cancelled_at IS NULL`,
		variantID).Scan(&out.Waiting); err != nil {
		return out, err
	}
	return out, nil
}

type Input struct {
	Enabled          bool       `json:"enabled"`
	DepositType      string     `json:"deposit_type"`
	DepositValue     string     `json:"deposit_value"`
	BalanceDue       string     `json:"balance_due"`
	BalanceDueAt     *time.Time `json:"balance_due_at"`
	ExpectedShipDate string     `json:"expected_ship_date"`
	MaxQty           *int       `json:"max_qty"`
	StartsAt         *time.Time `json:"starts_at"`
	EndsAt           *time.Time `json:"ends_at"`
	AutoSwitch       bool       `json:"auto_switch"`
}

// Save sets a variant's pre-order. A new expected ship date tells the
// buyers waiting for it, once.
func (s *Service) Save(ctx context.Context, variantID uuid.UUID, in Input) (Settings, error) {
	if err := authz.Require(ctx, authz.ProductsEdit); err != nil {
		return Settings{}, err
	}
	cur := current(ctx).Currency
	var value int64
	switch in.DepositType {
	case "full", "later":
	case "percentage":
		n, err := atoi(strings.TrimSuffix(strings.TrimSpace(in.DepositValue), "%"))
		if err != nil || n < 1 || n > 99 {
			return Settings{}, fieldErr("deposit_value", "invalid", "Enter a deposit from 1 to 99%.")
		}
		value = n
	case "fixed":
		m, err := money.Parse(strings.TrimSpace(in.DepositValue), cur)
		if err != nil || m.Amount <= 0 {
			return Settings{}, fieldErr("deposit_value", "invalid", "Enter the deposit per item.")
		}
		value = m.Amount
	default:
		return Settings{}, fieldErr("deposit_type", "invalid", "Choose full payment, a deposit, or pay later.")
	}
	if in.BalanceDue == "" {
		in.BalanceDue = "fulfillment"
	}
	if in.BalanceDue != "fulfillment" && in.BalanceDue != "date" {
		return Settings{}, fieldErr("balance_due", "invalid", "Ask for the rest on release or on a date.")
	}
	if in.BalanceDue == "date" && in.DepositType != "full" && in.BalanceDueAt == nil {
		return Settings{}, fieldErr("balance_due_at", "required", "Choose when the rest is due.")
	}
	if in.ExpectedShipDate != "" {
		if _, err := time.Parse("2006-01-02", in.ExpectedShipDate); err != nil {
			return Settings{}, fieldErr("expected_ship_date", "invalid", "Use a date like 2026-12-31.")
		}
	}
	if in.MaxQty != nil && (*in.MaxQty < 1 || *in.MaxQty > 1000000) {
		return Settings{}, fieldErr("max_qty", "invalid", "Use a maximum of at least 1, or none.")
	}
	if in.StartsAt != nil && in.EndsAt != nil && !in.EndsAt.After(*in.StartsAt) {
		return Settings{}, fieldErr("ends_at", "invalid", "Pre-orders must end after they start.")
	}
	var out Settings
	err := s.inStore(ctx, func(tx db.TenantTx) error {
		before, err := load(ctx, tx, variantID)
		if err != nil {
			return err
		}
		var title string
		if err := tx.QueryRow(ctx, `SELECT p.title || CASE WHEN v.title = 'Default Title' THEN '' ELSE ' (' || v.title || ')' END
			FROM variants v JOIN products p ON p.store_id = v.store_id AND p.id = v.product_id WHERE v.id = $1`, variantID).Scan(&title); err != nil {
			return err
		}
		var planID uuid.UUID
		err = tx.QueryRow(ctx, `SELECT plan_id FROM preorder_settings WHERE variant_id = $1 FOR UPDATE`, variantID).Scan(&planID)
		if errors.Is(err, pgx.ErrNoRows) {
			planID = ids.New()
			if _, err := tx.Exec(ctx, `INSERT INTO selling_plans (store_id, id, name, category) VALUES ($1, $2, $3, 'pre_order')`, tx.StoreID(), planID,
				"Pre-order: "+title); err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, `INSERT INTO preorder_settings (store_id, variant_id, plan_id) VALUES ($1, $2, $3)`, tx.StoreID(), variantID, planID); err != nil {
				return err
			}
		} else if err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `UPDATE selling_plans SET deposit_type = $2, deposit_value = $3, balance_due = $4, balance_due_at = $5, updated_at = now() WHERE id = $1`,
			planID, in.DepositType, value, in.BalanceDue, in.BalanceDueAt); err != nil {
			return err
		}
		var ship *string
		if in.ExpectedShipDate != "" {
			ship = &in.ExpectedShipDate
		}
		if _, err := tx.Exec(ctx, `UPDATE preorder_settings SET enabled = $2, expected_ship_date = $3::date, max_qty = $4, starts_at = $5, ends_at = $6,
			auto_switch = $7, updated_at = now() WHERE variant_id = $1`, variantID, in.Enabled, ship, in.MaxQty, in.StartsAt, in.EndsAt, in.AutoSwitch); err != nil {
			return err
		}
		if in.ExpectedShipDate != "" && before.ExpectedShipDate != "" && in.ExpectedShipDate != before.ExpectedShipDate {
			if _, err := s.orders.MovePreorderDate(ctx, tx, variantID, title, in.ExpectedShipDate); err != nil {
				return err
			}
		}
		if err := audit.Write(ctx, tx, audit.Entry{Action: "variant.preorder_updated", ResourceType: "variant", ResourceID: variantID.String(),
			Metadata: map[string]any{"enabled": in.Enabled, "deposit_type": in.DepositType, "expected_ship_date": in.ExpectedShipDate}}); err != nil {
			return err
		}
		out, err = load(ctx, tx, variantID)
		return err
	})
	return out, err
}

// ---------- stock arrives ----------

// Restocked releases a variant's waiting pre-orders while stock lasts, asks
// for the balances they leave, and goes back to normal sale (auto_switch)
// once nobody's waiting.
func (s *Service) Restocked(ctx context.Context, tx db.TenantTx, inventoryItemID uuid.UUID) error {
	var variantID uuid.UUID
	var auto bool
	err := tx.QueryRow(ctx, `SELECT v.id, s.auto_switch FROM variants v JOIN preorder_settings s ON s.store_id = v.store_id AND s.variant_id = v.id
		WHERE v.inventory_item_id = $1`, inventoryItemID).Scan(&variantID, &auto)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	released, err := s.orders.ReleasePreorders(ctx, tx, variantID)
	if err != nil {
		return err
	}
	for _, o := range released {
		if err := s.balanceDue(ctx, tx, o); err != nil {
			return err
		}
	}
	if !auto {
		return nil
	}
	waiting, err := orders.WaitingPreorders(ctx, tx, variantID)
	if err != nil {
		return err
	}
	var available int
	if err := tx.QueryRow(ctx, `SELECT coalesce(sum(available), 0) FROM inventory_levels WHERE inventory_item_id = $1`, inventoryItemID).Scan(&available); err != nil {
		return err
	}
	if len(waiting) == 0 && available > 0 {
		_, err = tx.Exec(ctx, `UPDATE preorder_settings SET enabled = false, updated_at = now() WHERE variant_id = $1 AND enabled`, variantID)
	}
	return err
}

// Cancelled gives back a cancelled order's pre-order quantity and drops
// its balance request.
func (s *Service) Cancelled(ctx context.Context, tx db.TenantTx, orderID uuid.UUID) error {
	if _, err := tx.Exec(ctx, `UPDATE preorder_settings s SET sold_qty = greatest(s.sold_qty - x.q, 0), updated_at = now()
		FROM (SELECT variant_id, sum(quantity)::int AS q FROM order_lines WHERE order_id = $1 AND selling_plan ->> 'category' = 'pre_order'
		      AND selling_plan ->> 'released_at' IS NULL GROUP BY variant_id) x WHERE s.variant_id = x.variant_id`, orderID); err != nil {
		return err
	}
	_, err := tx.Exec(ctx, `UPDATE order_balance_requests SET status = 'cancelled' WHERE order_id = $1 AND status IN ('waiting', 'due')`, orderID)
	return err
}

// ---------- the balance ----------

// balanceDue asks for an order's balance now that its pre-orders shipped
// (requests due on release; those due on a date wait for it).
func (s *Service) balanceDue(ctx context.Context, tx db.TenantTx, orderID uuid.UUID) error {
	rows, err := tx.Query(ctx, `SELECT id FROM order_balance_requests WHERE order_id = $1 AND status = 'waiting' AND due_at IS NULL FOR UPDATE`, orderID)
	if err != nil {
		return err
	}
	list, err := pgx.CollectRows(rows, pgx.RowTo[uuid.UUID])
	if err != nil {
		return err
	}
	for _, id := range list {
		if err := s.collect(ctx, tx, id); err != nil {
			return err
		}
	}
	return nil
}

// collect charges the card that paid the order when the gateway can,
// otherwise sends the payment link.
func (s *Service) collect(ctx context.Context, tx db.TenantTx, requestID uuid.UUID) error {
	var orderID uuid.UUID
	var amount int64
	var currency string
	if err := tx.QueryRow(ctx, `UPDATE order_balance_requests SET status = 'due', due_at = coalesce(due_at, now()) WHERE id = $1
		RETURNING order_id, amount, currency`, requestID).Scan(&orderID, &amount, &currency); err != nil {
		return err
	}
	if s.payments != nil {
		var method string
		_ = tx.QueryRow(ctx, `SELECT payment_method FROM orders WHERE id = $1`, orderID).Scan(&method)
		if s.payments.CanChargeAgain(method) {
			sp, err := tx.PgxTx().Begin(ctx)
			if err != nil {
				return err
			}
			charge, err := s.payments.ChargeAgain(ctx, tx, orderID, amount, currency, "bal_"+requestID.String())
			if err == nil {
				err = s.paid(ctx, tx, requestID, orderID, "balance:"+requestID.String(), orders.ChangePayment{Provider: charge.Provider, Method: charge.Method,
					Reference: charge.Reference, Amount: amount, Test: charge.Test})
			}
			if err == nil {
				return sp.Commit(ctx)
			}
			_ = sp.Rollback(ctx) // declined: the link instead
			s.log.WarnContext(ctx, "pre-order balance charge", "order_id", orderID, "error", err)
		}
	}
	return s.remind(ctx, tx, requestID)
}

// remind sends the balance payment link (and counts it).
func (s *Service) remind(ctx context.Context, tx db.TenantTx, requestID uuid.UUID) error {
	var orderID uuid.UUID
	var amount int64
	var currency string
	var n int
	if err := tx.QueryRow(ctx, `UPDATE order_balance_requests SET reminders_sent = reminders_sent + 1, last_reminded_at = now() WHERE id = $1 AND status = 'due'
		RETURNING order_id, amount, currency, reminders_sent`, requestID).Scan(&orderID, &amount, &currency, &n); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		return err
	}
	o, err := s.orders.LoadSystem(ctx, tx, orderID)
	if err != nil {
		return err
	}
	ph := o.Phone
	return s.notify.Send(ctx, tx, notify.Email{Type: "balance_due", To: o.Email, Phone: ph, Name: firstName(o), Locale: o.Locale,
		EventID: "balance_due:" + requestID.String() + ":" + itoa(int64(n)), RelatedType: "order", RelatedID: o.ID.String(),
		Link: o.StatusURL + "?pay=balance", ButtonPath: "orders/" + o.Token, Vars: map[string]string{"order": o.Name, "amount": display(amount, currency)}})
}

func firstName(o orders.Order) string {
	var a address.Address
	_ = json.Unmarshal(o.ShippingAddress, &a)
	return a.FirstName
}

func (s *Service) paid(ctx context.Context, tx db.TenantTx, requestID, orderID uuid.UUID, key string, p orders.ChangePayment) error {
	if err := s.orders.RecordBalancePayment(ctx, tx, orderID, key, p); err != nil {
		return err
	}
	_, err := tx.Exec(ctx, `UPDATE order_balance_requests SET status = 'paid', paid_at = now() WHERE id = $1`, requestID)
	return err
}

// PayBalance is payments.BalancePayer: the buyer paid the link.
func (s *Service) PayBalance(ctx context.Context, tx db.TenantTx, requestID uuid.UUID, p payments.DraftPaid) (uuid.UUID, error) {
	var orderID uuid.UUID
	var status string
	if err := tx.QueryRow(ctx, `SELECT order_id, status FROM order_balance_requests WHERE id = $1 FOR UPDATE`, requestID).Scan(&orderID, &status); err != nil {
		return orderID, err
	}
	if status == "paid" {
		return orderID, nil
	}
	return orderID, s.paid(ctx, tx, requestID, orderID, "sale:"+p.AttemptID.String(), orders.ChangePayment{Provider: p.Provider, Method: p.Method,
		Reference: p.Reference, Amount: p.Amount, AttemptID: p.AttemptID, Test: p.Test})
}

// RequestNow is the admin's "Send payment link": the balance is asked for
// now (released or not).
func (s *Service) RequestNow(ctx context.Context, orderID uuid.UUID) error {
	if err := authz.Require(ctx, authz.OrdersEdit); err != nil {
		return err
	}
	return s.inStore(ctx, func(tx db.TenantTx) error {
		var id uuid.UUID
		err := tx.QueryRow(ctx, `SELECT id FROM order_balance_requests WHERE order_id = $1 AND status IN ('waiting', 'due') ORDER BY created_at LIMIT 1 FOR UPDATE`,
			orderID).Scan(&id)
		if errors.Is(err, pgx.ErrNoRows) {
			return errs.Conflict("no_balance", "This order has no balance to ask for.")
		}
		if err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `UPDATE order_balance_requests SET status = 'due', due_at = coalesce(due_at, now()) WHERE id = $1`, id); err != nil {
			return err
		}
		if err := s.remind(ctx, tx, id); err != nil {
			return err
		}
		return audit.Write(ctx, tx, audit.Entry{Action: "order.balance_requested", ResourceType: "order", ResourceID: orderID.String()})
	})
}

// ---------- jobs ----------

// Sweep: balances due on a date that came, and reminders every
// reminder_days (3 at most).
func (s *Service) Sweep(ctx context.Context, storeID uuid.UUID) error {
	ctx, err := s.forStore(ctx, storeID)
	if err != nil {
		return err
	}
	return s.tdb.WithStore(ctx, storeID, func(tx db.TenantTx) error {
		set, err := s.features.Enabled(ctx, tx)
		if err != nil {
			return err
		}
		days := max(set.Int(features.Preorders, "reminder_days"), 1)
		rows, err := tx.Query(ctx, `SELECT id FROM order_balance_requests WHERE status = 'waiting' AND due_at IS NOT NULL AND due_at <= now() LIMIT 200`)
		if err != nil {
			return err
		}
		due, err := pgx.CollectRows(rows, pgx.RowTo[uuid.UUID])
		if err != nil {
			return err
		}
		for _, id := range due {
			if err := s.collect(ctx, tx, id); err != nil {
				return err
			}
		}
		rows, err = tx.Query(ctx, `SELECT id FROM order_balance_requests WHERE status = 'due' AND reminders_sent < 3
			AND last_reminded_at < now() - make_interval(days => $1) LIMIT 200`, int(days))
		if err != nil {
			return err
		}
		again, err := pgx.CollectRows(rows, pgx.RowTo[uuid.UUID])
		if err != nil {
			return err
		}
		for _, id := range again {
			if err := s.remind(ctx, tx, id); err != nil {
				return err
			}
		}
		return nil
	})
}

type SweepArgs struct{}

func (SweepArgs) Kind() string { return "preorders.sweep" }

type SweepWorker struct {
	river.WorkerDefaults[SweepArgs]
	Preorders *Service
	Pool      *pgxpool.Pool
}

func (w *SweepWorker) Work(ctx context.Context, _ *river.Job[SweepArgs]) error {
	rows, err := w.Pool.Query(ctx, `SELECT DISTINCT store_id FROM order_balance_requests WHERE status IN ('waiting', 'due')`)
	if err != nil {
		return err
	}
	stores, err := pgx.CollectRows(rows, pgx.RowTo[uuid.UUID])
	if err != nil {
		return err
	}
	for _, id := range stores {
		if err := w.Preorders.Sweep(ctx, id); err != nil {
			w.Preorders.log.WarnContext(ctx, "pre-order sweep", slog.String("store", id.String()), slog.Any("error", err))
		}
	}
	return nil
}

// SweepJob runs hourly.
func SweepJob() *river.PeriodicJob {
	return river.NewPeriodicJob(river.PeriodicInterval(time.Hour),
		func() (river.JobArgs, *river.InsertOpts) { return SweepArgs{}, nil }, &river.PeriodicJobOpts{RunOnStart: true})
}

// Subscribe: stock arriving and orders cancelled.
func (s *Service) Subscribe(bus *outbox.Bus) {
	bus.Subscribe("preorders.restocked", "inventory_level.updated", func(ctx context.Context, tx db.TenantTx, e outbox.Event) error {
		id, err := uuid.Parse(e.Resource.ID)
		if err != nil {
			return nil //nolint:nilerr // not an inventory item id
		}
		ctx, err = s.forStore(ctx, e.StoreID)
		if err != nil {
			return err
		}
		return s.Restocked(ctx, tx, id)
	})
	bus.Subscribe("preorders.cancelled", "order.cancelled", func(ctx context.Context, tx db.TenantTx, e outbox.Event) error {
		id, err := uuid.Parse(e.Resource.ID)
		if err != nil {
			return nil //nolint:nilerr // not an order id
		}
		return s.Cancelled(ctx, tx, id)
	})
}

// ---------- routes ----------

func (s *Service) StoreRoutes(rt *authz.Router) {
	rt.Get("/variants/{id}/preorder", authz.Decl{Permission: authz.ProductsView}, s.httpGet)
	rt.Put("/variants/{id}/preorder", authz.Decl{Permission: authz.ProductsEdit}, s.httpSave)
	rt.Post("/orders/{id}/balance-request", authz.Decl{Permission: authz.OrdersEdit}, s.httpRequestNow)
}

func idParam(r *http.Request) (uuid.UUID, error) {
	id, err := uuid.Parse(chi.URLParam(r, "id"))
	if err != nil {
		return id, ErrNotFound
	}
	return id, nil
}

func (s *Service) httpGet(w http.ResponseWriter, r *http.Request) {
	id, err := idParam(r)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	out, err := s.Get(r.Context(), id)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, out)
}

func (s *Service) httpSave(w http.ResponseWriter, r *http.Request) {
	id, err := idParam(r)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	var in Input
	if err := httpx.DecodeJSON(w, r, &in, 16<<10); err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	out, err := s.Save(r.Context(), id, in)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, out)
}

func (s *Service) httpRequestNow(w http.ResponseWriter, r *http.Request) {
	id, err := idParam(r)
	if err == nil {
		err = s.RequestNow(r.Context(), id)
	}
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// ---------- the order page ----------

type panelData struct {
	Token   string
	Lines   []panelLine
	Balance string
	Status  string // waiting | due | paid
	CanPay  bool
	Payment string // paid | failed | pending (back from paying)
}

type panelLine struct {
	Title    string
	Date     string
	Released bool
}

var tmpl = template.Must(template.New("").Funcs(template.FuncMap{}).ParseFS(files, "templates/*.html"))

type view struct {
	Lang string
	Data panelData
}

func (v view) T(key string, args ...any) string {
	pairs := make([]string, 0, len(args))
	for _, a := range args {
		if str, ok := a.(string); ok {
			pairs = append(pairs, str)
		}
	}
	return msgs.T(v.Lang, key, pairs...)
}

func (s *Service) panel(ctx context.Context, tx db.TenantTx, _ features.Set, o orders.Order, v *account.Viewer) *account.Panel {
	d := panelData{Token: o.Token}
	for _, l := range o.Lines {
		if date, released, ok := orders.PreorderInfo(l.SellingPlan); ok {
			d.Lines = append(d.Lines, panelLine{Title: l.Title, Date: date, Released: released})
		}
	}
	var amount int64
	err := tx.QueryRow(ctx, `SELECT amount, status FROM order_balance_requests WHERE order_id = $1 AND status <> 'cancelled' ORDER BY created_at DESC LIMIT 1`,
		o.ID).Scan(&amount, &d.Status)
	if err == nil {
		d.Balance = display(amount, o.Currency)
		d.CanPay = d.Status == "due" || d.Status == "waiting"
	}
	if len(d.Lines) == 0 && d.Balance == "" {
		return nil
	}
	if v.Request != nil {
		switch p := v.Request.URL.Query().Get("payment"); p {
		case "paid", "failed", "pending":
			d.Payment = p
		}
	}
	var b strings.Builder
	if err := tmpl.ExecuteTemplate(&b, "panel.html", view{Lang: v.Lang, Data: d}); err != nil {
		s.log.WarnContext(ctx, "pre-order panel", "error", err)
		return nil
	}
	return &account.Panel{Key: "preorder", Title: msgs.T(v.Lang, "pre.title"), Body: template.HTML(b.String()), Order: 4} //nolint:gosec // our own escaped template
}

// StorefrontRoutes: paying the balance from the order page.
func (s *Service) StorefrontRoutes(r chi.Router) {
	r.Post("/apps/preorders/{token}/balance", s.httpPay)
}

func (s *Service) httpPay(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	token := chi.URLParam(r, "token")
	var url string
	err := s.inStore(ctx, func(tx db.TenantTx) error {
		var orderID, reqID uuid.UUID
		var amount int64
		var currency string
		err := tx.QueryRow(ctx, `SELECT o.id, b.id, b.amount, b.currency FROM orders o JOIN order_balance_requests b ON b.store_id = o.store_id AND b.order_id = o.id
			WHERE o.token = $1 AND b.status IN ('waiting', 'due') ORDER BY b.created_at LIMIT 1`, token).Scan(&orderID, &reqID, &amount, &currency)
		if errors.Is(err, pgx.ErrNoRows) {
			return errs.NotFound("no_balance", "There's nothing left to pay on this order.")
		}
		if err != nil {
			return err
		}
		o, err := s.orders.LoadSystem(ctx, tx, orderID)
		if err != nil {
			return err
		}
		var a address.Address
		_ = json.Unmarshal(o.ShippingAddress, &a)
		req := checkout.PaymentRequest{BalanceRequestID: &reqID, Token: "bal_" + token, Method: o.PaymentMethod,
			Amount: amount, Currency: currency, Email: o.Email, Phone: o.Phone, Locale: o.Locale, FirstName: a.FirstName, LastName: a.LastName,
			City: a.City, Country: a.CountryCode, Street: strings.TrimSpace(a.Address1 + " " + a.Address2),
			Lines: []checkout.PaymentLine{{Title: "Balance of order " + o.Name, Quantity: 1, UnitPrice: amount, Total: amount}}}
		// The deposit's card, when the buyer saved it (SkipCash on a
		// recurring-payments account): filled in, confirmed with a code.
		if card, ok, err := s.payments.SavedCardFor(ctx, tx, orderID); err != nil {
			return err
		} else if ok && card.Provider == o.PaymentMethod {
			req.CardToken = card.Token
		}
		start, err := s.payments.Start(ctx, tx, req)
		if err != nil {
			return err
		}
		if start.RedirectURL == "" {
			return errs.Unavailable("payment_unavailable", "Paying online isn't available right now. Contact the store.", nil)
		}
		url = start.RedirectURL
		return nil
	})
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	http.Redirect(w, r, url, http.StatusSeeOther)
}

func itoa(n int64) string {
	b, _ := json.Marshal(n)
	return string(b)
}

func atoi(s string) (int64, error) {
	var n int64
	err := json.Unmarshal([]byte(s), &n)
	return n, err
}
