package billing

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"html/template"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sooquna/sooquna/internal/platform/errs"
	"github.com/sooquna/sooquna/internal/platform/ids"
	"github.com/sooquna/sooquna/internal/tenancy"
)

// ---------- the merchant's view ----------

// State is everything Settings > Plan and Settings > Billing show.
type State struct {
	Subscription  Subscription     `json:"subscription"`
	Plans         []Plan           `json:"plans"`
	Gateway       string           `json:"gateway,omitempty"` // how the subscription is paid
	OnlinePayment bool             `json:"online_payment"`    // a card checkout is available
	Card          *Card            `json:"card,omitempty"`
	NextCharge    *Charge          `json:"next_charge,omitempty"`
	CreditsMinor  int64            `json:"credits_minor"`
	AmountDue     int64            `json:"amount_due_minor"`
	Currency      string           `json:"currency"`
	PastDueSince  *time.Time       `json:"past_due_since,omitempty"`
	FreezesAt     *time.Time       `json:"freezes_at,omitempty"`
	ClosesAt      *time.Time       `json:"closes_at,omitempty"`
	CancelAt      *time.Time       `json:"cancel_at,omitempty"`
	CanResume     bool             `json:"can_resume"`
	PromoCode     string           `json:"promo_code,omitempty"`
	Usage         Usage            `json:"usage"`
	Limits        map[string]int64 `json:"limits"`
}

type Card struct {
	Brand string `json:"brand"`
	Last4 string `json:"last4"`
}

type Charge struct {
	At     time.Time `json:"at"`
	Amount int64     `json:"amount_minor"`
}

// State reads the store's billing.
func (s *Service) State(ctx context.Context, storeID uuid.UUID) (State, error) {
	out := State{OnlinePayment: s.gateway(ctx) != nil}
	var x sub
	err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		var err error
		x, err = s.loadSub(ctx, tx, storeID, false)
		if err != nil {
			return err
		}
		if out.CreditsMinor, err = s.credits(ctx, tx, x, x.Currency); err != nil {
			return err
		}
		return tx.QueryRow(ctx, `SELECT coalesce(sum(total_minor), 0) FROM platform_invoices WHERE store_id = $1 AND status = 'open'`, storeID).Scan(&out.AmountDue)
	})
	if err != nil {
		return out, err
	}
	if out.Subscription, err = s.Subscription(ctx, storeID); err != nil {
		return out, err
	}
	if out.Plans, err = s.PublicPlans(ctx); err != nil {
		return out, err
	}
	out.Gateway, out.Currency, out.PromoCode = str(x.Gateway), x.Currency, str(x.PromoCode)
	out.Limits = out.Subscription.Plan.Limits
	if x.CardLast4 != nil {
		out.Card = &Card{Brand: str(x.CardBrand), Last4: *x.CardLast4}
	}
	if x.Status == "active" && x.Gateway != nil && x.CancelRequestedAt == nil {
		out.NextCharge = &Charge{At: x.PeriodEnd, Amount: x.PriceMinor + tax(x.PriceMinor, s.cfg.TaxRateBP)}
	}
	if x.PastDueSince != nil {
		f, c := s.due(*x.PastDueSince)
		out.PastDueSince, out.FreezesAt, out.ClosesAt = x.PastDueSince, &f, &c
	}
	if x.CancelRequestedAt != nil && x.Status != "cancelled" {
		end := x.PeriodEnd
		if x.Status == "trialing" && x.TrialEndsAt != nil {
			end = *x.TrialEndsAt
		}
		out.CancelAt = &end
		out.CanResume = x.GatewayCancelledAt == nil
	}
	out.Usage, err = s.Usage(ctx, storeID)
	return out, err
}

// Invoice is a platform invoice as the merchant and ops see it.
type Invoice struct {
	ID        uuid.UUID      `json:"id"`
	Number    string         `json:"number"`
	Kind      string         `json:"kind"`
	Status    string         `json:"status"`
	Currency  string         `json:"currency"`
	Lines     []Line         `json:"lines"`
	Subtotal  int64          `json:"subtotal_minor"`
	Discount  int64          `json:"discount_minor"`
	Credit    int64          `json:"credit_minor"`
	Tax       int64          `json:"tax_minor"`
	Total     int64          `json:"total_minor"`
	Refunded  int64          `json:"refunded_minor"`
	Start     *time.Time     `json:"period_start,omitempty"`
	End       *time.Time     `json:"period_end,omitempty"`
	IssuedAt  *time.Time     `json:"issued_at,omitempty"`
	DueAt     *time.Time     `json:"due_at,omitempty"`
	PaidAt    *time.Time     `json:"paid_at,omitempty"`
	BillTo    map[string]any `json:"bill_to"`
	Note      string         `json:"note,omitempty"`
	StoreID   uuid.UUID      `json:"store_id"`
	StoreName string         `json:"store_name,omitempty"`
}

const invoiceColumns = `i.id, coalesce(i.number, ''), i.kind, i.status::text, i.currency, i.lines, i.subtotal_minor, i.discount_minor, i.credit_minor,
	i.tax_minor, i.total_minor, i.refunded_minor, i.period_start, i.period_end, i.issued_at, i.due_at, i.paid_at, i.bill_to, i.note, i.store_id, st.name
	FROM platform_invoices i JOIN stores st ON st.id = i.store_id`

func scanInvoice(row pgx.Row) (Invoice, error) {
	var v Invoice
	var lines, billTo []byte
	err := row.Scan(&v.ID, &v.Number, &v.Kind, &v.Status, &v.Currency, &lines, &v.Subtotal, &v.Discount, &v.Credit, &v.Tax, &v.Total, &v.Refunded,
		&v.Start, &v.End, &v.IssuedAt, &v.DueAt, &v.PaidAt, &billTo, &v.Note, &v.StoreID, &v.StoreName)
	_ = json.Unmarshal(lines, &v.Lines)
	_ = json.Unmarshal(billTo, &v.BillTo)
	if v.Lines == nil {
		v.Lines = []Line{}
	}
	return v, err
}

// Invoices lists a store's issued invoices, newest first.
func (s *Service) Invoices(ctx context.Context, storeID uuid.UUID) ([]Invoice, error) {
	rows, err := s.pool.Query(ctx, `SELECT `+invoiceColumns+` WHERE i.store_id = $1 AND i.number IS NOT NULL ORDER BY i.issued_at DESC LIMIT 500`, storeID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Invoice{}
	for rows.Next() {
		v, err := scanInvoice(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	return out, rows.Err()
}

var errNoOrg = errs.Conflict("no_organization", "This store has no organization to bill. Contact support.")

var ErrInvoiceNotFound = errs.NotFound("invoice_not_found", "Invoice not found.")

// Invoice reads one issued invoice; storeID scopes it (uuid.Nil: any store, ops).
func (s *Service) Invoice(ctx context.Context, storeID, id uuid.UUID) (Invoice, error) {
	v, err := scanInvoice(s.pool.QueryRow(ctx, `SELECT `+invoiceColumns+` WHERE i.id = $1 AND ($2 = '00000000-0000-0000-0000-000000000000'::uuid OR i.store_id = $2)
		AND i.number IS NOT NULL`, id, storeID))
	if errors.Is(err, pgx.ErrNoRows) {
		return v, ErrInvoiceNotFound
	}
	return v, err
}

// ---------- the invoice document ----------

var invoiceTmpl = template.Must(template.New("invoice").Funcs(template.FuncMap{
	"money": money,
	"date": func(t *time.Time) string {
		if t == nil {
			return ""
		}
		return t.In(doha).Format("2 Jan 2006")
	},
	"get": func(m map[string]any, k string) string {
		if v, ok := m[k].(string); ok {
			return v
		}
		return ""
	},
	"sub": func(m map[string]any, k string) map[string]any {
		v, _ := m[k].(map[string]any)
		return v
	},
}).Parse(`<!doctype html><html lang="en"><head><meta charset="utf-8"><title>Invoice {{.Number}}</title>
<style>
 body{font-family:Helvetica,Arial,sans-serif;color:#111;margin:40px;font-size:13px}
 h1{font-size:22px;margin:0 0 4px} .muted{color:#666} table{width:100%;border-collapse:collapse;margin-top:24px}
 th,td{text-align:left;padding:8px 6px;border-bottom:1px solid #e5e5e5} td.r,th.r{text-align:right}
 .grid{display:flex;justify-content:space-between;gap:24px;margin-top:24px} .tot td{border:0;padding:4px 6px} .big td{font-weight:bold;font-size:15px}
 .badge{display:inline-block;padding:2px 8px;border-radius:10px;background:#eee;font-size:11px;text-transform:uppercase}
</style></head><body>
<div class="grid"><div><h1>Invoice</h1><div class="muted">{{.Number}} · <span class="badge">{{.Status}}</span></div></div>
{{with sub .BillTo "company"}}<div style="text-align:right"><strong>{{get . "name"}}</strong><br>{{get . "address"}}<br>{{if get . "licence"}}QFC Licence No. {{get . "licence"}}<br>{{end}}{{if get . "tax_id"}}Tax ID {{get . "tax_id"}}<br>{{end}}{{get . "email"}}</div>{{end}}</div>
<div class="grid"><div><div class="muted">Billed to</div><strong>{{or (get .BillTo "legal_name") (get .BillTo "organization")}}</strong><br>
{{get .BillTo "email"}}<br>Store: {{get .BillTo "store"}} ({{get .BillTo "store_handle"}}){{if get .BillTo "tax_id"}}<br>Tax ID {{get .BillTo "tax_id"}}{{end}}</div>
<div style="text-align:right"><div><span class="muted">Issued</span> {{date .IssuedAt}}</div>{{if .PaidAt}}<div><span class="muted">Paid</span> {{date .PaidAt}}</div>{{else}}<div><span class="muted">Due</span> {{date .DueAt}}</div>{{end}}
{{if .Start}}<div><span class="muted">Period</span> {{date .Start}} – {{date .End}}</div>{{end}}</div></div>
<table><thead><tr><th>Description</th><th class="r">Qty</th><th class="r">Amount</th></tr></thead><tbody>
{{range .Lines}}<tr><td>{{.Description}}</td><td class="r">{{.Quantity}}</td><td class="r">{{money .AmountMinor $.Currency}}</td></tr>{{end}}
</tbody></table>
<table class="tot" style="width:40%;margin-left:60%"><tr><td>Subtotal</td><td class="r">{{money .Subtotal .Currency}}</td></tr>
{{if .Discount}}<tr><td>Discount</td><td class="r">−{{money .Discount .Currency}}</td></tr>{{end}}
{{if .Credit}}<tr><td>Credit</td><td class="r">−{{money .Credit .Currency}}</td></tr>{{end}}
<tr><td>Tax</td><td class="r">{{money .Tax .Currency}}</td></tr>
<tr class="big"><td>Total</td><td class="r">{{money .Total .Currency}}</td></tr>
{{if .Refunded}}<tr><td>Refunded</td><td class="r">−{{money .Refunded .Currency}}</td></tr>{{end}}</table>
{{if .Note}}<p class="muted">{{.Note}}</p>{{end}}
<p class="muted" style="margin-top:40px">Thank you for selling with Sooquna.</p>
</body></html>`))

// InvoiceHTML renders the invoice document.
func (s *Service) InvoiceHTML(v Invoice) (string, error) {
	var b bytes.Buffer
	err := invoiceTmpl.Execute(&b, v)
	return b.String(), err
}

// InvoicePDF renders the invoice as a PDF (Gotenberg). Invoices never
// change once issued, so the document is the same every time.
func (s *Service) InvoicePDF(ctx context.Context, v Invoice) ([]byte, error) {
	if s.pdf == nil {
		return nil, errs.Unavailable("pdf_unavailable", "PDF invoices aren't available right now. Open the invoice to print it.", nil)
	}
	html, err := s.InvoiceHTML(v)
	if err != nil {
		return nil, err
	}
	return s.pdf.Render(ctx, html)
}

// ---------- billing profile ----------

type Profile struct {
	BillingEmail string         `json:"billing_email"`
	LegalName    string         `json:"legal_name"`
	TaxID        string         `json:"tax_id"`
	Phone        string         `json:"phone"`
	Address      map[string]any `json:"address"`
}

func (s *Service) orgOf(ctx context.Context, storeID uuid.UUID) (uuid.UUID, error) {
	var org *uuid.UUID
	if err := s.pool.QueryRow(ctx, `SELECT org_id FROM stores WHERE id = $1`, storeID).Scan(&org); err != nil {
		return uuid.Nil, err
	}
	if org == nil {
		return uuid.Nil, errNoOrg
	}
	return *org, nil
}

func (s *Service) Profile(ctx context.Context, storeID uuid.UUID) (Profile, error) {
	org, err := s.orgOf(ctx, storeID)
	if errors.Is(err, errNoOrg) {
		return Profile{Address: map[string]any{}}, nil
	}
	if err != nil {
		return Profile{}, err
	}
	p := Profile{Address: map[string]any{}}
	var addr []byte
	err = s.pool.QueryRow(ctx, `SELECT billing_email, legal_name, tax_id, phone, address FROM billing_accounts WHERE org_id = $1`, org).
		Scan(&p.BillingEmail, &p.LegalName, &p.TaxID, &p.Phone, &addr)
	if errors.Is(err, pgx.ErrNoRows) {
		return p, nil
	}
	_ = json.Unmarshal(addr, &p.Address)
	return p, err
}

func (s *Service) SaveProfile(ctx context.Context, storeID uuid.UUID, p Profile, actor string) error {
	p.BillingEmail, p.LegalName, p.TaxID, p.Phone = strings.TrimSpace(p.BillingEmail), strings.TrimSpace(p.LegalName), strings.TrimSpace(p.TaxID), strings.TrimSpace(p.Phone)
	switch {
	case p.BillingEmail != "" && (!strings.Contains(p.BillingEmail, "@") || len(p.BillingEmail) > 254):
		return errs.Invalid("invalid_profile", "Enter a valid email address.", errs.FieldError{Field: "billing_email", Code: "invalid"})
	case len(p.LegalName) > 200:
		return errs.Invalid("invalid_profile", "The legal name is too long.", errs.FieldError{Field: "legal_name", Code: "too_long"})
	case len(p.TaxID) > 60:
		return errs.Invalid("invalid_profile", "The tax ID is too long.", errs.FieldError{Field: "tax_id", Code: "too_long"})
	}
	if p.Address == nil {
		p.Address = map[string]any{}
	}
	org, err := s.orgOf(ctx, storeID)
	if err != nil {
		return err
	}
	return pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `INSERT INTO billing_accounts (org_id, billing_email, legal_name, tax_id, phone, address) VALUES ($1, $2, $3, $4, $5, $6)
			ON CONFLICT (org_id) DO UPDATE SET billing_email = excluded.billing_email, legal_name = excluded.legal_name, tax_id = excluded.tax_id,
			  phone = excluded.phone, address = excluded.address`, org, p.BillingEmail, p.LegalName, p.TaxID, p.Phone, mustJSON(p.Address)); err != nil {
			return err
		}
		return s.event(ctx, tx, storeID, "profile_updated", actor, nil)
	})
}

// ApplyPromo saves a promo code for the store's next payment.
func (s *Service) ApplyPromo(ctx context.Context, storeID uuid.UUID, code, planKey, actor string) error {
	return pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		x, err := s.loadSub(ctx, tx, storeID, true)
		if err != nil {
			return err
		}
		family := x.PlanFamily
		if planKey != "" {
			p, err := loadPlan(ctx, tx, planKey)
			if err != nil {
				return err
			}
			family = p.Family
		}
		if _, err := s.promo(ctx, tx, x, family, code); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `UPDATE subscriptions SET promo_code = $2 WHERE id = $1`, x.ID, strings.TrimSpace(code)); err != nil {
			return err
		}
		return s.event(ctx, tx, storeID, "promo_applied", actor, map[string]any{"code": code})
	})
}

// ---------- ops actions (the console calls these) ----------

// MarkPaid records a bank transfer (or other offline payment) for an open
// invoice: the subscription's period advances like a card renewal.
func (s *Service) MarkPaid(ctx context.Context, invoiceID uuid.UUID, reference, actor string) error {
	now := s.clock.Now()
	var storeID uuid.UUID
	var storeChanged bool
	err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		var status, kind, currency string
		var total int64
		var subID *uuid.UUID
		var end *time.Time
		var orgID uuid.UUID
		if err := tx.QueryRow(ctx, `SELECT store_id, org_id, status::text, kind, currency, total_minor, subscription_id, period_end FROM platform_invoices WHERE id = $1 FOR UPDATE`, invoiceID).
			Scan(&storeID, &orgID, &status, &kind, &currency, &total, &subID, &end); err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return ErrInvoiceNotFound
			}
			return err
		}
		if status != "open" {
			return errs.Conflict("invoice_not_open", "Only an open invoice can be marked paid.")
		}
		if _, err := tx.Exec(ctx, `UPDATE platform_invoices SET status = 'paid', paid_at = $2 WHERE id = $1`, invoiceID, now); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO platform_payments (id, invoice_id, store_id, org_id, gateway, ref, amount_minor, currency, status, created_by)
			VALUES ($1, $2, $3, $4, 'bank_transfer', $5, $6, $7, 'paid', $8)`, ids.New(), invoiceID, storeID, org(orgID), reference, total, currency, actor); err != nil {
			return err
		}
		if kind != "apps" { // developers' shares of an apps bill come from its lines
			if err := s.partnerAccrual(ctx, tx, storeID, invoiceID); err != nil {
				return err
			}
		}
		if err := s.invoicePaid(ctx, tx, invoiceID); err != nil {
			return err
		}
		if subID != nil && kind == "renewal" && end != nil {
			x, err := s.loadSub(ctx, tx, storeID, true)
			if err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, `UPDATE subscriptions SET status = 'active', current_period_start = current_period_end, current_period_end = greatest(current_period_end, $2),
				last_paid_at = $3, past_due_since = NULL, dunning_step = 0, frozen_at = NULL, version = version + 1 WHERE id = $1`, x.ID, *end, now); err != nil {
				return err
			}
			if storeChanged, err = s.setStoreStatus(ctx, tx, x, tenancy.StatusActive); err != nil {
				return err
			}
		}
		return s.event(ctx, tx, storeID, "marked_paid", actor, map[string]any{"invoice_id": invoiceID, "reference": reference})
	})
	if err == nil {
		s.refresh(ctx, storeID, storeChanged)
	}
	return err
}

// Void cancels an open invoice issued by mistake (paid ones are refunded instead).
func (s *Service) Void(ctx context.Context, invoiceID uuid.UUID, reason, actor string) error {
	return pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		var storeID uuid.UUID
		var status string
		if err := tx.QueryRow(ctx, `SELECT store_id, status::text FROM platform_invoices WHERE id = $1 FOR UPDATE`, invoiceID).Scan(&storeID, &status); err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return ErrInvoiceNotFound
			}
			return err
		}
		if status != "open" && status != "uncollectible" {
			return errs.Conflict("invoice_not_open", "Only an unpaid invoice can be voided. Refund a paid one.")
		}
		if _, err := tx.Exec(ctx, `UPDATE platform_invoices SET status = 'void', voided_at = $2, void_reason = $3 WHERE id = $1`, invoiceID, s.clock.Now(), reason); err != nil {
			return err
		}
		return s.event(ctx, tx, storeID, "invoice_voided", actor, map[string]any{"invoice_id": invoiceID, "reason": reason})
	})
}

// RecordRefund records money returned on a paid invoice (refunded in the
// gateway's portal or by transfer) and reverses the partner's share.
func (s *Service) RecordRefund(ctx context.Context, invoiceID uuid.UUID, amount int64, reference, reason, actor string) error {
	return pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		var storeID, orgID uuid.UUID
		var status, currency string
		var total, refunded int64
		if err := tx.QueryRow(ctx, `SELECT store_id, org_id, status::text, currency, total_minor, refunded_minor FROM platform_invoices WHERE id = $1 FOR UPDATE`, invoiceID).
			Scan(&storeID, &orgID, &status, &currency, &total, &refunded); err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return ErrInvoiceNotFound
			}
			return err
		}
		if status != "paid" {
			return errs.Conflict("invoice_not_paid", "Only a paid invoice can be refunded.")
		}
		if amount <= 0 || refunded+amount > total {
			return errs.Invalid("invalid_amount", "The refund is more than what's left on the invoice.", errs.FieldError{Field: "amount_minor", Code: "too_much"})
		}
		if _, err := tx.Exec(ctx, `UPDATE platform_invoices SET refunded_minor = refunded_minor + $2 WHERE id = $1`, invoiceID, amount); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO platform_payments (id, invoice_id, store_id, org_id, gateway, ref, kind, amount_minor, currency, status, failure_reason, created_by)
			VALUES ($1, $2, $3, $4, 'refund', $5, 'refund', $6, $7, 'refunded', $8, $9)`, ids.New(), invoiceID, storeID, org(orgID), reference, amount, currency, reason, actor); err != nil {
			return err
		}
		// The partner's share follows the refund: all of it on a full refund, in proportion otherwise.
		if refunded+amount == total {
			if _, err := tx.Exec(ctx, `UPDATE partner_earnings SET status = 'reversed' WHERE platform_invoice_id = $1 AND status IN ('accrued', 'payable')`, invoiceID); err != nil {
				return err
			}
		} else if _, err := tx.Exec(ctx, `INSERT INTO partner_earnings (id, partner_org_id, store_id, amount_minor, currency, status, created_at)
			SELECT $2, partner_org_id, store_id, -(amount_minor * $3 / $4), currency, 'accrued', $5 FROM partner_earnings
			WHERE platform_invoice_id = $1 AND status IN ('accrued', 'payable')`, invoiceID, ids.New(), amount, total, s.clock.Now()); err != nil {
			return err
		}
		return s.event(ctx, tx, storeID, "refund_recorded", actor, map[string]any{"invoice_id": invoiceID, "amount_minor": amount, "reference": reference, "reason": reason})
	})
}

// ManualInvoice issues an invoice ops writes by hand (Enterprise quotes,
// one-off charges), payable by bank transfer.
func (s *Service) ManualInvoice(ctx context.Context, storeID uuid.UUID, lines []Line, currency, note string, dueDays int, actor string) (Invoice, error) {
	if len(lines) == 0 {
		return Invoice{}, errs.Invalid("invalid_invoice", "Add at least one line.")
	}
	var subtotal int64
	for i, l := range lines {
		if strings.TrimSpace(l.Description) == "" || l.Quantity <= 0 || l.UnitMinor < 0 {
			return Invoice{}, errs.Invalid("invalid_invoice", "Each line needs a description, a quantity and a price.")
		}
		lines[i].Kind, lines[i].AmountMinor = "manual", l.Quantity*l.UnitMinor
		subtotal += lines[i].AmountMinor
	}
	if currency == "" {
		currency = "QAR"
	}
	t := tax(subtotal, s.cfg.TaxRateBP)
	if t > 0 {
		lines = append(lines, Line{Description: "Tax", Kind: "tax", Quantity: 1, UnitMinor: t, AmountMinor: t})
	}
	var id uuid.UUID
	err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		x, err := s.loadSub(ctx, tx, storeID, false)
		if err != nil {
			return err
		}
		if id, err = s.insertInvoice(ctx, tx, x, "manual", x.PlanID, nil, nil, lines, subtotal, 0, 0, t, currency, actor); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `UPDATE platform_invoices SET note = $2 WHERE id = $1`, id, note); err != nil {
			return err
		}
		due := s.clock.Now().AddDate(0, 0, max(dueDays, 0))
		number, err := s.issue(ctx, tx, id, "open", &due)
		if err != nil {
			return err
		}
		return s.event(ctx, tx, storeID, "invoice_issued", actor, map[string]any{"invoice": number, "total_minor": subtotal + t})
	})
	if err != nil {
		return Invoice{}, err
	}
	return s.Invoice(ctx, uuid.Nil, id)
}
