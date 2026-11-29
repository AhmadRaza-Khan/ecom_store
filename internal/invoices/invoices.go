// Package invoices issues tax invoices and credit notes (specs 15 §2–§4):
// one invoice per order when it is paid (or fulfilled, or by hand), a
// credit note per refund, numbered without gaps per series, immutable once
// issued, rendered from a Liquid template to PDF in English and Arabic.
// E-invoicing providers (ZATCA, Peppol) plug in per country.
package invoices

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sooquna/sooquna/internal/audit"
	"github.com/sooquna/sooquna/internal/authz"
	"github.com/sooquna/sooquna/internal/checkout"
	"github.com/sooquna/sooquna/internal/notify"
	"github.com/sooquna/sooquna/internal/orders"
	"github.com/sooquna/sooquna/internal/platform/address"
	"github.com/sooquna/sooquna/internal/platform/db"
	"github.com/sooquna/sooquna/internal/platform/errs"
	"github.com/sooquna/sooquna/internal/platform/i18n"
	"github.com/sooquna/sooquna/internal/platform/ids"
	"github.com/sooquna/sooquna/internal/platform/money"
	"github.com/sooquna/sooquna/internal/storelinks"
	"github.com/sooquna/sooquna/internal/tenancy"
)

var (
	ErrNotFound      = errs.NotFound("invoice_not_found", "Invoice not found.")
	ErrAlreadyIssued = errs.Conflict("invoice_exists", "This order already has an invoice.")
)

type Config struct {
	GotenbergURL string
	// StorefrontURL is a store's public URL (customers download invoices there).
	StorefrontURL func(handle string) string
}

type Service struct {
	cfg       Config
	tdb       *db.TenantDB
	stores    *tenancy.Resolver
	orders    *orders.Service
	notify    *notify.Service
	providers map[string]EInvoiceProvider // by seller country
	log       *slog.Logger
}

func NewService(cfg Config, tdb *db.TenantDB, ord *orders.Service, n *notify.Service, stores *tenancy.Resolver, log *slog.Logger) *Service {
	return &Service{cfg: cfg, tdb: tdb, orders: ord, notify: n, stores: stores, providers: map[string]EInvoiceProvider{}, log: log}
}

// forStore gives event handlers the store's context.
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

func current(ctx context.Context) tenancy.StoreContext {
	sc, _ := tenancy.FromContext(ctx)
	return sc
}

func (s *Service) inStore(ctx context.Context, fn func(tx db.TenantTx) error) error {
	return s.tdb.WithStore(ctx, current(ctx).ID, fn)
}

func fieldErr(field, code, msg string) error {
	return errs.Invalid("invalid_"+code, msg, errs.FieldError{Field: field, Code: code, Message: msg})
}

// ---------- the document ----------

// Party is the seller or the buyer, as printed.
type Party struct {
	Name      string   `json:"name"`
	Address   []string `json:"address"`
	Country   string   `json:"country"`
	TaxNumber string   `json:"tax_number,omitempty"`
	Email     string   `json:"email,omitempty"`
	Phone     string   `json:"phone,omitempty"`
}

// Line is one invoice line; amounts in minor units.
type Line struct {
	Title     string `json:"title"`
	Detail    string `json:"detail,omitempty"` // variant, SKU
	Quantity  int64  `json:"quantity"`
	UnitPrice int64  `json:"unit_price"` // before tax
	Discount  int64  `json:"discount"`   // before tax
	Net       int64  `json:"net"`        // before tax, after discount
	TaxRate   string `json:"tax_rate"`   // percent, "5"
	Tax       int64  `json:"tax"`
	Gross     int64  `json:"gross"` // net + tax
}

// TaxRow is the VAT summary per rate.
type TaxRow struct {
	Rate string `json:"rate"`
	Net  int64  `json:"net"`
	Tax  int64  `json:"tax"`
}

type Totals struct {
	Net      int64    `json:"net"`      // before tax
	Discount int64    `json:"discount"` // included in net
	Tax      int64    `json:"tax"`
	Gross    int64    `json:"gross"` // what was charged (or refunded)
	ByRate   []TaxRow `json:"by_rate"`
	Paid     int64    `json:"paid"`
	Due      int64    `json:"due"`
}

// Invoice is an issued invoice or credit note.
type Invoice struct {
	ID             uuid.UUID  `json:"id"`
	Kind           string     `json:"kind"` // invoice | credit_note
	Number         string     `json:"number"`
	OrderID        uuid.UUID  `json:"order_id"`
	OrderName      string     `json:"order_name"`
	RefundID       *uuid.UUID `json:"refund_id,omitempty"`
	OriginalID     *uuid.UUID `json:"original_id,omitempty"`
	OriginalNumber string     `json:"original_number,omitempty"`
	Type           string     `json:"invoice_type"` // simplified | standard
	IssuedAt       time.Time  `json:"issued_at"`
	SupplyDate     string     `json:"supply_date"`
	Currency       string     `json:"currency"`
	Seller         Party      `json:"seller"`
	Buyer          Party      `json:"buyer"`
	Lines          []Line     `json:"lines"`
	Totals         Totals     `json:"totals"`
	Notes          string     `json:"notes"`
	Hash           string     `json:"hash"`
	EInvoiceStatus string     `json:"einvoice_status"`
	EInvoiceRef    string     `json:"einvoice_ref"`
	CreatedBy      string     `json:"created_by"`
}

// ---------- settings ----------

type Settings struct {
	IssueOn       string `json:"issue_on"` // paid | fulfilled | manual
	EmailCustomer bool   `json:"email_customer"`
	InvoicePrefix string `json:"invoice_prefix"`
	CreditPrefix  string `json:"credit_prefix"`
	Notes         string `json:"notes"`
	Bilingual     bool   `json:"bilingual"`
	Template      string `json:"template"` // "" = the default
	Custom        bool   `json:"custom_template"`
	Version       int32  `json:"version"`
	// Lang: documents are in the store's primary language (not stored).
	Lang string `json:"-"`
}

// Default number prefixes ("{year}" is the issue year).
const (
	defaultInvoicePrefix = "INV-{year}-"
	defaultCreditPrefix  = "CN-{year}-" //nolint:gosec // a document number prefix ("credit" note), not a credential
)

func loadSettings(ctx context.Context, tx db.TenantTx) (Settings, error) {
	st := Settings{IssueOn: "paid", EmailCustomer: true, Bilingual: true, InvoicePrefix: defaultInvoicePrefix, CreditPrefix: defaultCreditPrefix,
		Lang: i18n.Negotiate(current(ctx).PrimaryLocale, "")}
	var tpl *string
	err := tx.QueryRow(ctx, `SELECT issue_on, email_customer, notes, bilingual, template, version FROM invoice_settings`).
		Scan(&st.IssueOn, &st.EmailCustomer, &st.Notes, &st.Bilingual, &tpl, &st.Version)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return st, err
	}
	if tpl != nil {
		st.Template, st.Custom = *tpl, true
	}
	rows, err := tx.Query(ctx, `SELECT kind, prefix FROM invoice_series`)
	if err != nil {
		return st, err
	}
	defer rows.Close()
	for rows.Next() {
		var kind, prefix string
		if err := rows.Scan(&kind, &prefix); err != nil {
			return st, err
		}
		if kind == "invoice" {
			st.InvoicePrefix = prefix
		} else {
			st.CreditPrefix = prefix
		}
	}
	return st, rows.Err()
}

// GetSettings is Settings > Invoices.
func (s *Service) GetSettings(ctx context.Context) (Settings, error) {
	if err := authz.Require(ctx, authz.SettingsTaxes); err != nil {
		return Settings{}, err
	}
	var st Settings
	err := s.inStore(ctx, func(tx db.TenantTx) error {
		var err error
		st, err = loadSettings(ctx, tx)
		return err
	})
	if !st.Custom {
		st.Template = DefaultTemplate
	}
	return st, err
}

func validPrefix(p string) bool {
	if p == "" || len([]rune(p)) > 20 {
		return false
	}
	for _, r := range strings.ReplaceAll(p, "{year}", "") {
		letter := r >= 'A' && r <= 'Z' || r >= 'a' && r <= 'z' || r >= '0' && r <= '9'
		if !letter && !strings.ContainsRune("-/_.", r) {
			return false
		}
	}
	return true
}

func (s *Service) UpdateSettings(ctx context.Context, in Settings) (Settings, error) {
	if err := authz.Require(ctx, authz.SettingsTaxes); err != nil {
		return Settings{}, err
	}
	switch in.IssueOn {
	case "paid", "fulfilled", "manual":
	default:
		return Settings{}, fieldErr("issue_on", "invalid", "Choose when invoices are issued.")
	}
	in.InvoicePrefix, in.CreditPrefix = strings.TrimSpace(in.InvoicePrefix), strings.TrimSpace(in.CreditPrefix)
	if !validPrefix(in.InvoicePrefix) {
		return Settings{}, fieldErr("invoice_prefix", "invalid", "Use letters, numbers, - / _ . and {year}, up to 20 characters.")
	}
	if !validPrefix(in.CreditPrefix) || in.CreditPrefix == in.InvoicePrefix {
		return Settings{}, fieldErr("credit_prefix", "invalid", "Use a prefix different from invoices' (letters, numbers, - / _ . and {year}).")
	}
	in.Notes = strings.TrimSpace(in.Notes)
	if len([]rune(in.Notes)) > 2000 {
		return Settings{}, fieldErr("notes", "too_long", "Keep notes under 2,000 characters.")
	}
	var tpl *string
	if t := strings.TrimSpace(in.Template); t != "" && t != strings.TrimSpace(DefaultTemplate) {
		if len(t) > 200_000 {
			return Settings{}, fieldErr("template", "too_long", "The template is too long.")
		}
		if err := checkTemplate(t); err != nil {
			return Settings{}, fieldErr("template", "invalid", "The template has an error: "+err.Error())
		}
		tpl = &t
	}
	var out Settings
	err := s.inStore(ctx, func(tx db.TenantTx) error {
		before, err := loadSettings(ctx, tx)
		if err != nil {
			return err
		}
		if before.Version != in.Version {
			return errs.Conflict("version_conflict", "This was changed by someone else. Reload to see their changes.")
		}
		if _, err := tx.Exec(ctx, `INSERT INTO invoice_settings (store_id, issue_on, email_customer, template, notes, bilingual) VALUES ($1, $2, $3, $4, $5, $6)
			ON CONFLICT (store_id) DO UPDATE SET issue_on = $2, email_customer = $3, template = $4, notes = $5, bilingual = $6,
			  version = invoice_settings.version + 1`, tx.StoreID(), in.IssueOn, in.EmailCustomer, tpl, in.Notes, in.Bilingual); err != nil {
			return err
		}
		for kind, prefix := range map[string]string{"invoice": in.InvoicePrefix, "credit_note": in.CreditPrefix} {
			if _, err := tx.Exec(ctx, `INSERT INTO invoice_series (store_id, kind, prefix) VALUES ($1, $2, $3)
				ON CONFLICT (store_id, kind) DO UPDATE SET prefix = $3`, tx.StoreID(), kind, prefix); err != nil {
				return err
			}
		}
		if out, err = loadSettings(ctx, tx); err != nil {
			return err
		}
		return audit.Write(ctx, tx, audit.Entry{Action: "invoice_settings.updated", ResourceType: "store", ResourceID: tx.StoreID().String(),
			Metadata: map[string]any{"issue_on": in.IssueOn, "custom_template": tpl != nil}})
	})
	if !out.Custom {
		out.Template = DefaultTemplate
	}
	return out, err
}

// ---------- issuing ----------

// nextNumber takes the series' next number; the row stays locked until the
// transaction ends, so numbers have no gaps or duplicates.
func nextNumber(ctx context.Context, tx db.TenantTx, kind string, at time.Time) (string, int64, error) {
	def := defaultInvoicePrefix
	if kind == "credit_note" {
		def = defaultCreditPrefix
	}
	if _, err := tx.Exec(ctx, `INSERT INTO invoice_series (store_id, kind, prefix) VALUES ($1, $2, $3) ON CONFLICT DO NOTHING`, tx.StoreID(), kind, def); err != nil {
		return "", 0, err
	}
	var prefix string
	var n int64
	if err := tx.QueryRow(ctx, `UPDATE invoice_series SET next_number = next_number + 1 WHERE kind = $1 RETURNING prefix, next_number - 1`, kind).
		Scan(&prefix, &n); err != nil {
		return "", 0, err
	}
	return strings.ReplaceAll(prefix, "{year}", strconv.Itoa(at.Year())) + fmt.Sprintf("%06d", n), n, nil
}

func parseMinor(v, currency string) int64 {
	m, err := money.Parse(strings.TrimSpace(v), currency)
	if err != nil {
		return 0
	}
	return m.Amount
}

type taxLine struct {
	RatePercent string `json:"rate_percent"`
	Amount      int64  `json:"amount"`
}

// rateOf sums a line's tax rates ("5", "15", "0").
func rateOf(raw json.RawMessage) string {
	var tl []taxLine
	_ = json.Unmarshal(raw, &tl)
	total := 0.0
	for _, t := range tl {
		f, _ := strconv.ParseFloat(t.RatePercent, 64)
		total += f
	}
	return strconv.FormatFloat(total, 'f', -1, 64)
}

// seller snapshots the store's legal details.
func seller(ctx context.Context, tx db.TenantTx) (Party, error) {
	sc := current(ctx)
	p := Party{Name: sc.Name, Country: sc.Country}
	var legal, trn, email, phone string
	var raw []byte
	err := tx.QueryRow(ctx, `SELECT coalesce(legal_name, ''), coalesce(tax_registration_no, ''), address, coalesce(contact_email, ''), coalesce(support_phone, '')
		FROM store_settings`).Scan(&legal, &trn, &raw, &email, &phone)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return p, err
	}
	if legal != "" {
		p.Name = legal
	}
	var a address.Address
	if json.Unmarshal(raw, &a) == nil {
		if a.CountryCode == "" {
			a.CountryCode = sc.Country
		}
		p.Country = strings.ToUpper(a.CountryCode)
		p.Address = addressLines(a)
	}
	p.Email, p.Phone, p.TaxNumber = email, phone, trn
	// The registration for the seller's country wins (Settings > Taxes).
	var num string
	if err := tx.QueryRow(ctx, `SELECT number FROM tax_registrations WHERE active AND country = $1 AND effective_from <= now()
		ORDER BY effective_from DESC LIMIT 1`, p.Country).Scan(&num); err == nil && num != "" {
		p.TaxNumber = num
	}
	return p, nil
}

// addressLines prints an address without the name (shown separately).
func addressLines(a address.Address) []string {
	a.FirstName, a.LastName, a.Company = "", "", ""
	return a.Lines("en", countryName)
}

func buyer(o orders.Order) Party {
	var a address.Address
	if len(o.BillingAddress) == 0 || json.Unmarshal(o.BillingAddress, &a) != nil || a.CountryCode == "" {
		_ = json.Unmarshal(o.ShippingAddress, &a)
	}
	p := Party{Name: strings.TrimSpace(a.FirstName + " " + a.LastName), Country: strings.ToUpper(a.CountryCode), Email: o.Email, Phone: o.Phone}
	if a.Company != "" {
		p.Name = strings.TrimSpace(a.Company + "\n" + p.Name)
	}
	if p.Name == "" && o.Customer != nil {
		p.Name = o.Customer.Name
	}
	if a.CountryCode != "" {
		p.Address = addressLines(a)
	}
	return p
}

// orderLines builds the invoice lines and totals from an order.
func orderLines(o orders.Order) ([]Line, Totals) {
	cur := o.Currency
	var lines []Line
	var t Totals
	byRate := map[string]*TaxRow{}
	add := func(l Line) {
		lines = append(lines, l)
		t.Net += l.Net
		t.Tax += l.Tax
		t.Discount += l.Discount
		r := byRate[l.TaxRate]
		if r == nil {
			r = &TaxRow{Rate: l.TaxRate}
			byRate[l.TaxRate] = r
		}
		r.Net += l.Net
		r.Tax += l.Tax
	}
	for _, ol := range o.Lines {
		tax, total := parseMinor(ol.Tax, cur), parseMinor(ol.Total, cur)
		price, disc := parseMinor(ol.Price, cur), parseMinor(ol.TotalDiscount, cur)
		net := total
		unit := price
		if o.TaxesIncluded {
			net = total - tax
			// Unit and discount before tax, in proportion.
			if gross := price*ol.Quantity - disc; gross > 0 && ol.Quantity > 0 {
				unit = (price*net + gross/2) / gross
				disc = unit*ol.Quantity - net
			}
		}
		detail := ol.VariantTitle
		if detail == "Default Title" {
			detail = ""
		}
		if ol.SKU != "" {
			detail = strings.TrimSpace(strings.TrimPrefix(detail+" · SKU "+ol.SKU, " · "))
		}
		add(Line{Title: ol.Title, Detail: detail, Quantity: ol.Quantity, UnitPrice: unit, Discount: max(disc, 0), Net: net, TaxRate: rateOf(ol.TaxLines),
			Tax: tax, Gross: net + tax})
	}
	if ship := parseMinor(o.TotalShipping, cur); ship > 0 || len(o.ShippingLine) > 0 && ship > 0 {
		var sl struct {
			Title string `json:"title"`
			Tax   int64  `json:"tax"`
		}
		_ = json.Unmarshal(o.ShippingLine, &sl)
		net := ship
		if o.TaxesIncluded {
			net = ship - sl.Tax
		}
		rate := "0"
		if net > 0 && sl.Tax > 0 {
			rate = strconv.FormatFloat(float64(sl.Tax)*100/float64(net), 'f', 2, 64)
			rate = strings.TrimRight(strings.TrimRight(rate, "0"), ".")
		}
		add(Line{Title: cmpOr(sl.Title, "Shipping"), Detail: "Shipping", Quantity: 1, UnitPrice: net, Net: net, TaxRate: rate, Tax: sl.Tax, Gross: net + sl.Tax})
	}
	for _, extra := range []struct{ title, v string }{{"Payment fee", o.PaymentFee}, {"Tip", o.Tip}} {
		if v := parseMinor(extra.v, cur); v > 0 {
			add(Line{Title: extra.title, Quantity: 1, UnitPrice: v, Net: v, TaxRate: "0", Gross: v})
		}
	}
	// Rounding: the gross total is what the order charged.
	t.Gross = parseMinor(o.Total, cur)
	if diff := t.Gross - (t.Net + t.Tax); diff != 0 && len(lines) > 0 {
		lines[len(lines)-1].Net += diff
		lines[len(lines)-1].Gross += diff
		byRate[lines[len(lines)-1].TaxRate].Net += diff
		t.Net += diff
	}
	for _, r := range byRate {
		t.ByRate = append(t.ByRate, *r)
	}
	sort.Slice(t.ByRate, func(i, j int) bool { return t.ByRate[i].Rate < t.ByRate[j].Rate })
	t.Paid = parseMinor(o.TotalReceived, cur)
	t.Due = max(0, t.Gross-t.Paid+parseMinor(o.TotalRefunded, cur))
	return lines, t
}

func cmpOr(v, def string) string {
	if strings.TrimSpace(v) == "" {
		return def
	}
	return v
}

// refundLines builds a credit note's lines: the refunded items (their
// share of tax), shipping, and any difference as an adjustment.
func refundLines(o orders.Order, r orders.Refund) ([]Line, Totals) {
	cur := o.Currency
	byID := map[uuid.UUID]orders.Line{}
	for _, l := range o.Lines {
		byID[l.ID] = l
	}
	var lines []Line
	var t Totals
	byRate := map[string]*TaxRow{}
	add := func(l Line) {
		lines = append(lines, l)
		t.Net += l.Net
		t.Tax += l.Tax
		row := byRate[l.TaxRate]
		if row == nil {
			row = &TaxRow{Rate: l.TaxRate}
			byRate[l.TaxRate] = row
		}
		row.Net += l.Net
		row.Tax += l.Tax
	}
	for _, rl := range r.Lines {
		ol, ok := byID[rl.LineID]
		if !ok || rl.Quantity <= 0 {
			continue
		}
		sub, tax := parseMinor(rl.Subtotal, cur), parseMinor(rl.Tax, cur)
		net := sub
		if o.TaxesIncluded {
			net = sub - tax
		}
		unit := int64(0)
		if rl.Quantity > 0 {
			unit = net / rl.Quantity
		}
		add(Line{Title: ol.Title, Detail: strings.TrimSpace(strings.ReplaceAll(ol.VariantTitle, "Default Title", "")), Quantity: rl.Quantity, UnitPrice: unit,
			Net: net, TaxRate: rateOf(ol.TaxLines), Tax: tax, Gross: net + tax})
	}
	if ship := parseMinor(r.Shipping, cur); ship > 0 {
		add(Line{Title: "Shipping", Quantity: 1, UnitPrice: ship, Net: ship, TaxRate: "0", Gross: ship})
	}
	t.Gross = parseMinor(r.Amount, cur)
	if diff := t.Gross - (t.Net + t.Tax); diff != 0 {
		add(Line{Title: "Adjustment", Quantity: 1, UnitPrice: diff, Net: diff, TaxRate: "0", Gross: diff})
	}
	for _, row := range byRate {
		t.ByRate = append(t.ByRate, *row)
	}
	sort.Slice(t.ByRate, func(i, j int) bool { return t.ByRate[i].Rate < t.ByRate[j].Rate })
	t.Paid = t.Gross
	return lines, t
}

// contentHash chains each document to the one before it, so a removed or
// altered invoice shows (ZATCA requires the same chaining).
func contentHash(inv Invoice, previous string) string {
	raw, _ := json.Marshal(struct {
		Number   string    `json:"number"`
		IssuedAt time.Time `json:"issued_at"`
		Seller   Party     `json:"seller"`
		Buyer    Party     `json:"buyer"`
		Lines    []Line    `json:"lines"`
		Totals   Totals    `json:"totals"`
		Previous string    `json:"previous"`
	}{inv.Number, inv.IssuedAt, inv.Seller, inv.Buyer, inv.Lines, inv.Totals, previous})
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

// insert numbers and stores a document inside tx.
func (s *Service) insert(ctx context.Context, tx db.TenantTx, inv *Invoice) error {
	// One document at a time per store: numbers and the hash chain stay in order.
	if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended('invoices:' || $1::text, 0))`, tx.StoreID()); err != nil {
		return err
	}
	inv.IssuedAt = time.Now().UTC().Truncate(time.Microsecond) // after waiting for the lock
	number, seq, err := nextNumber(ctx, tx, inv.Kind, inv.IssuedAt)
	if err != nil {
		return err
	}
	inv.Number = number
	var previous string
	if err := tx.QueryRow(ctx, `SELECT hash FROM invoices ORDER BY issued_at DESC, id DESC LIMIT 1`).Scan(&previous); err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return err
	}
	inv.Hash = contentHash(*inv, previous)
	inv.EInvoiceStatus = "not_required"
	if _, ok := s.providers[inv.Seller.Country]; ok {
		inv.EInvoiceStatus = "pending"
	}
	seller, _ := json.Marshal(inv.Seller)
	buyerJ, _ := json.Marshal(inv.Buyer)
	lines, _ := json.Marshal(inv.Lines)
	totals, _ := json.Marshal(inv.Totals)
	_, err = tx.Exec(ctx, `INSERT INTO invoices (store_id, id, kind, number, sequence, order_id, refund_id, original_id, invoice_type, issued_at, supply_date,
		currency, seller, buyer, lines, totals, notes, hash, previous_hash, einvoice_status, created_by)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14, $15, $16, $17, $18, $19, $20, $21)`,
		tx.StoreID(), inv.ID, inv.Kind, inv.Number, seq, inv.OrderID, inv.RefundID, inv.OriginalID, inv.Type, inv.IssuedAt, inv.SupplyDate,
		inv.Currency, seller, buyerJ, lines, totals, inv.Notes, inv.Hash, previous, inv.EInvoiceStatus, inv.CreatedBy)
	if err != nil {
		return err
	}
	return audit.Write(ctx, tx, audit.Entry{Action: inv.Kind + ".issued", ResourceType: "order", ResourceID: inv.OrderID.String(),
		Metadata: map[string]any{"number": inv.Number, "total": inv.Totals.Gross}})
}

// issue makes the order's invoice inside tx (once: a second call is a no-op
// returning the existing one).
func (s *Service) issue(ctx context.Context, tx db.TenantTx, o orders.Order, by string) (Invoice, bool, error) {
	if existing, err := findInvoice(ctx, tx, `i.kind = 'invoice' AND i.order_id = $1`, o.ID); err == nil {
		return existing, false, nil
	} else if !errors.Is(err, ErrNotFound) {
		return Invoice{}, false, err
	}
	st, err := loadSettings(ctx, tx)
	if err != nil {
		return Invoice{}, false, err
	}
	sel, err := seller(ctx, tx)
	if err != nil {
		return Invoice{}, false, err
	}
	lines, totals := orderLines(o)
	inv := Invoice{ID: ids.New(), Kind: "invoice", OrderID: o.ID, OrderName: o.Name, Type: "simplified", IssuedAt: time.Now().UTC().Truncate(time.Microsecond),
		SupplyDate: o.ProcessedAt.UTC().Format("2006-01-02"), Currency: o.Currency, Seller: sel, Buyer: buyer(o), Lines: lines, Totals: totals,
		Notes: st.Notes, CreatedBy: by}
	if err := s.insert(ctx, tx, &inv); err != nil {
		return Invoice{}, false, err
	}
	return inv, true, nil
}

// creditNote makes a refund's credit note inside tx (once).
func (s *Service) creditNote(ctx context.Context, tx db.TenantTx, o orders.Order, original Invoice, r orders.Refund, by string) error {
	if _, err := findInvoice(ctx, tx, `i.refund_id = $1`, r.ID); err == nil {
		return nil
	} else if !errors.Is(err, ErrNotFound) {
		return err
	}
	lines, totals := refundLines(o, r)
	if totals.Gross <= 0 {
		return nil // items removed without money back: nothing to credit
	}
	sel, err := seller(ctx, tx)
	if err != nil {
		return err
	}
	rid, oid := r.ID, original.ID
	cn := Invoice{ID: ids.New(), Kind: "credit_note", OrderID: o.ID, OrderName: o.Name, RefundID: &rid, OriginalID: &oid, OriginalNumber: original.Number,
		Type: original.Type, IssuedAt: time.Now().UTC().Truncate(time.Microsecond), SupplyDate: r.CreatedAt.UTC().Format("2006-01-02"), Currency: o.Currency,
		Seller: sel, Buyer: original.Buyer, Lines: lines, Totals: totals, Notes: r.Note, CreatedBy: by}
	if err := s.insert(ctx, tx, &cn); err != nil {
		return err
	}
	return nil
}

// due says whether the order should have its invoice now.
func due(st Settings, o orders.Order) bool {
	if o.State == "cancelled" && parseMinor(o.TotalReceived, o.Currency) == 0 {
		return false
	}
	switch st.IssueOn {
	case "paid":
		return o.FinancialStatus == "paid" || o.FinancialStatus == "partially_refunded" || o.FinancialStatus == "refunded"
	case "fulfilled":
		return o.FulfillmentStatus == "fulfilled" || o.FulfillmentStatus == "partially_fulfilled"
	}
	return false
}

// Sync brings an order's documents up to date (the order events): its
// invoice when due, and a credit note for every refund since.
func (s *Service) Sync(ctx context.Context, tx db.TenantTx, orderID uuid.UUID) error {
	o, err := s.orders.LoadSystem(ctx, tx, orderID)
	if errors.Is(err, orders.ErrNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	st, err := loadSettings(ctx, tx)
	if err != nil {
		return err
	}
	// A marketplace that invoices its buyers itself (specs-v2/62, the
	// connection's setting): no invoice of ours.
	if strings.HasPrefix(o.Source, "marketplace_") {
		var theirs bool
		if err := tx.QueryRow(ctx, `SELECT coalesce((cc.settings ->> 'marketplace_invoices')::boolean, true) FROM channel_orders co
			JOIN channel_connections cc ON cc.store_id = co.store_id AND cc.id = co.connection_id WHERE co.order_id = $1`, o.ID).Scan(&theirs); err == nil && theirs {
			return nil
		}
	}
	inv, err := findInvoice(ctx, tx, `i.kind = 'invoice' AND i.order_id = $1`, o.ID)
	if errors.Is(err, ErrNotFound) {
		// A post-purchase offer may still add to the order (specs-v2/61):
		// issued invoices never change, so wait for order.receipt_released.
		if !due(st, o) || s.orders.ReceiptHeld(ctx, tx, o.ID) {
			return nil
		}
		var created bool
		if inv, created, err = s.issue(ctx, tx, o, "Sooquna"); err != nil {
			return err
		}
		if created {
			if err := s.emailCustomer(ctx, tx, st, o, inv); err != nil {
				return err
			}
		}
	} else if err != nil {
		return err
	}
	for _, r := range o.Refunds {
		if err := s.creditNote(ctx, tx, o, inv, r, cmpOr(r.CreatedBy, "Sooquna")); err != nil {
			return err
		}
	}
	return nil
}

// Issue makes an order's invoice by hand (the order page).
func (s *Service) Issue(ctx context.Context, orderID uuid.UUID) (Invoice, error) {
	if err := authz.Require(ctx, authz.OrdersEdit); err != nil {
		return Invoice{}, err
	}
	o, err := s.orders.Get(ctx, orderID)
	if err != nil {
		return Invoice{}, err
	}
	if parseMinor(o.Total, o.Currency) <= 0 && len(o.Lines) == 0 {
		return Invoice{}, errs.Invalid("nothing_to_invoice", "This order has nothing to invoice.")
	}
	var out Invoice
	err = s.inStore(ctx, func(tx db.TenantTx) error {
		inv, created, err := s.issue(ctx, tx, o, actorName(ctx))
		if err != nil {
			return err
		}
		if !created {
			return ErrAlreadyIssued
		}
		for _, r := range o.Refunds {
			if err := s.creditNote(ctx, tx, o, inv, r, cmpOr(r.CreatedBy, actorName(ctx))); err != nil {
				return err
			}
		}
		st, err := loadSettings(ctx, tx)
		if err != nil {
			return err
		}
		out = inv
		return s.emailCustomer(ctx, tx, st, o, inv)
	})
	return out, err
}

func actorName(ctx context.Context) string {
	a := audit.ActorFrom(ctx)
	return cmpOr(a.Name, a.ID)
}

func (s *Service) downloadURL(ctx context.Context, o orders.Order, inv Invoice) string {
	if s.cfg.StorefrontURL == nil || o.Token == "" {
		return ""
	}
	return storelinks.For(current(ctx), s.cfg.StorefrontURL(current(ctx).Handle)).Invoice(o.Token, inv.ID)
}

func (s *Service) emailCustomer(ctx context.Context, tx db.TenantTx, st Settings, o orders.Order, inv Invoice) error {
	if !st.EmailCustomer || o.Email == "" || s.notify == nil {
		return nil
	}
	name := inv.Buyer.Name
	if i := strings.IndexByte(name, '\n'); i >= 0 {
		name = name[i+1:]
	}
	return s.notify.Send(ctx, tx, notify.Email{Type: "invoice_issued", To: o.Email, Name: name, Locale: o.Locale, EventID: "invoice:" + inv.ID.String(),
		RelatedType: "order", RelatedID: o.ID.String(), Link: s.downloadURL(ctx, o, inv),
		Vars: map[string]string{"order": o.Name, "number": inv.Number}})
}

// ---------- reading ----------

const invoiceCols = `i.id, i.kind, i.number, i.order_id, coalesce(o.name, ''), i.refund_id, i.original_id, coalesce(orig.number, ''), i.invoice_type,
	i.issued_at, i.supply_date::text, i.currency, i.seller, i.buyer, i.lines, i.totals, i.notes, i.hash, i.einvoice_status, i.einvoice_ref, i.created_by`

const invoiceFrom = ` FROM invoices i LEFT JOIN orders o ON o.store_id = i.store_id AND o.id = i.order_id
	LEFT JOIN invoices orig ON orig.store_id = i.store_id AND orig.id = i.original_id`

func scanInvoice(row pgx.Row) (Invoice, error) {
	var inv Invoice
	var seller, buyer, lines, totals []byte
	err := row.Scan(&inv.ID, &inv.Kind, &inv.Number, &inv.OrderID, &inv.OrderName, &inv.RefundID, &inv.OriginalID, &inv.OriginalNumber, &inv.Type,
		&inv.IssuedAt, &inv.SupplyDate, &inv.Currency, &seller, &buyer, &lines, &totals, &inv.Notes, &inv.Hash, &inv.EInvoiceStatus, &inv.EInvoiceRef, &inv.CreatedBy)
	if errors.Is(err, pgx.ErrNoRows) {
		return inv, ErrNotFound
	}
	if err != nil {
		return inv, err
	}
	_ = json.Unmarshal(seller, &inv.Seller)
	_ = json.Unmarshal(buyer, &inv.Buyer)
	_ = json.Unmarshal(lines, &inv.Lines)
	_ = json.Unmarshal(totals, &inv.Totals)
	return inv, nil
}

func findInvoice(ctx context.Context, tx db.TenantTx, where string, args ...any) (Invoice, error) {
	return scanInvoice(tx.QueryRow(ctx, `SELECT `+invoiceCols+invoiceFrom+` WHERE `+where+` LIMIT 1`, args...))
}

// OrderInvoices lists an order's invoice and credit notes.
func (s *Service) OrderInvoices(ctx context.Context, orderID uuid.UUID) ([]Invoice, error) {
	if err := authz.Require(ctx, authz.OrdersView); err != nil {
		return nil, err
	}
	if _, err := s.orders.Get(ctx, orderID); err != nil { // the caller may see this order
		return nil, err
	}
	out := []Invoice{}
	err := s.inStore(ctx, func(tx db.TenantTx) error {
		rows, err := tx.Query(ctx, `SELECT `+invoiceCols+invoiceFrom+` WHERE i.order_id = $1 ORDER BY i.issued_at, i.id`, orderID)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			inv, err := scanInvoice(rows)
			if err != nil {
				return err
			}
			out = append(out, inv)
		}
		return rows.Err()
	})
	return out, err
}

type ListFilter struct {
	From, To time.Time
	Kind     string
	Limit    int
}

// List is the invoices register (accountants).
func (s *Service) List(ctx context.Context, f ListFilter) ([]Invoice, error) {
	if err := authz.Require(ctx, authz.OrdersView); err != nil {
		return nil, err
	}
	if f.Limit <= 0 || f.Limit > 5000 {
		f.Limit = 100
	}
	out := []Invoice{}
	err := s.inStore(ctx, func(tx db.TenantTx) error {
		args := []any{}
		where := []string{"true"}
		if !f.From.IsZero() {
			args = append(args, f.From)
			where = append(where, fmt.Sprintf("i.issued_at >= $%d", len(args)))
		}
		if !f.To.IsZero() {
			args = append(args, f.To)
			where = append(where, fmt.Sprintf("i.issued_at < $%d", len(args)))
		}
		if f.Kind == "invoice" || f.Kind == "credit_note" {
			args = append(args, f.Kind)
			where = append(where, fmt.Sprintf("i.kind = $%d", len(args)))
		}
		args = append(args, f.Limit)
		rows, err := tx.Query(ctx, `SELECT `+invoiceCols+invoiceFrom+` WHERE `+strings.Join(where, " AND ")+
			fmt.Sprintf(" ORDER BY i.issued_at DESC, i.id DESC LIMIT $%d", len(args)), args...)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			inv, err := scanInvoice(rows)
			if err != nil {
				return err
			}
			out = append(out, inv)
		}
		return rows.Err()
	})
	return out, err
}

// Get returns one document (admin).
func (s *Service) Get(ctx context.Context, id uuid.UUID) (Invoice, error) {
	if err := authz.Require(ctx, authz.OrdersView); err != nil {
		return Invoice{}, err
	}
	var inv Invoice
	err := s.inStore(ctx, func(tx db.TenantTx) error {
		var err error
		inv, err = scanInvoice(tx.QueryRow(ctx, `SELECT `+invoiceCols+invoiceFrom+` WHERE i.id = $1`, id))
		return err
	})
	if err != nil {
		return inv, err
	}
	if _, err := s.orders.Get(ctx, inv.OrderID); err != nil { // location-scoped staff
		return Invoice{}, ErrNotFound
	}
	return inv, nil
}

// forCustomer returns a document for the order's buyer (the order token).
func (s *Service) forCustomer(ctx context.Context, token string, id uuid.UUID) (Invoice, error) {
	var inv Invoice
	err := s.inStore(ctx, func(tx db.TenantTx) error {
		var err error
		inv, err = scanInvoice(tx.QueryRow(ctx, `SELECT `+invoiceCols+invoiceFrom+` WHERE i.id = $1 AND o.token = $2`, id, token))
		return err
	})
	return inv, err
}

// CustomerInvoices lists the documents of an order by its token (the
// thank-you page links them).
func (s *Service) CustomerInvoices(ctx context.Context, tx db.TenantTx, orderID uuid.UUID) ([]Invoice, error) {
	rows, err := tx.Query(ctx, `SELECT `+invoiceCols+invoiceFrom+` WHERE i.order_id = $1 ORDER BY i.issued_at, i.id`, orderID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Invoice
	for rows.Next() {
		inv, err := scanInvoice(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, inv)
	}
	return out, rows.Err()
}

// CheckoutLinks lists an order's documents for its thank-you page.
func (s *Service) CheckoutLinks(ctx context.Context, tx db.TenantTx, orderID uuid.UUID) []checkout.InvoiceLink {
	list, err := s.CustomerInvoices(ctx, tx, orderID)
	if err != nil {
		s.log.WarnContext(ctx, "invoice links", "order_id", orderID, "error", err)
		return nil
	}
	out := make([]checkout.InvoiceLink, 0, len(list))
	for _, inv := range list {
		out = append(out, checkout.InvoiceLink{ID: inv.ID, Number: inv.Number, CreditNote: inv.Kind == "credit_note"})
	}
	return out
}
