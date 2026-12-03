package discounts

import (
	"context"
	"encoding/base64"
	"encoding/csv"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sooquna/sooquna/internal/audit"
	"github.com/sooquna/sooquna/internal/authz"
	"github.com/sooquna/sooquna/internal/discounts/discountsdb"
	"github.com/sooquna/sooquna/internal/platform/crypto"
	"github.com/sooquna/sooquna/internal/platform/db"
	"github.com/sooquna/sooquna/internal/platform/errs"
	"github.com/sooquna/sooquna/internal/platform/ids"
)

// ---------- list ----------

type Filter struct {
	Query  string // title or code
	Status string // active | scheduled | expired
	Method string
	Type   string
	Limit  int
	After  string
}

type PageInfo struct {
	HasNextPage bool   `json:"has_next_page"`
	EndCursor   string `json:"end_cursor,omitempty"`
}

type cursor struct {
	At time.Time `json:"t"`
	ID uuid.UUID `json:"i"`
}

func (s *Service) List(ctx context.Context, f Filter) ([]Discount, PageInfo, error) {
	if err := authz.Require(ctx, authz.DiscountsView); err != nil {
		return nil, PageInfo{}, err
	}
	limit := f.Limit
	if limit <= 0 || limit > 250 {
		limit = 50
	}
	var args []any
	arg := func(v any) string { args = append(args, v); return "$" + strconv.Itoa(len(args)) }
	where := []string{"true"}
	if q := strings.TrimSpace(f.Query); q != "" {
		like := "%" + strings.NewReplacer(`\`, `\\`, "%", `\%`, "_", `\_`).Replace(strings.ToLower(q)) + "%"
		p := arg(like)
		where = append(where, "(lower(d.title) LIKE "+p+" OR EXISTS (SELECT 1 FROM discount_codes c WHERE c.store_id = d.store_id AND c.discount_id = d.id AND lower(c.code::text) LIKE "+p+"))")
	}
	switch f.Status {
	case "":
	case "active":
		where = append(where, "d.starts_at <= now() AND (d.ends_at IS NULL OR d.ends_at > now())")
	case "scheduled":
		where = append(where, "d.starts_at > now()")
	case "expired":
		where = append(where, "d.ends_at <= now()")
	default:
		return nil, PageInfo{}, errs.Invalid("invalid_status", "Unknown status.")
	}
	if f.Method != "" {
		if f.Method != "code" && f.Method != "automatic" {
			return nil, PageInfo{}, errs.Invalid("invalid_method", "Unknown method.")
		}
		where = append(where, "d.method::text = "+arg(f.Method))
	}
	if f.Type != "" {
		where = append(where, "d.type::text = "+arg(f.Type))
	}
	if f.After != "" {
		raw, err := base64.RawURLEncoding.DecodeString(f.After)
		var c cursor
		if err != nil || json.Unmarshal(raw, &c) != nil {
			return nil, PageInfo{}, errs.Invalid("invalid_cursor", "The page cursor is invalid.")
		}
		where = append(where, fmt.Sprintf("(d.created_at, d.id) < (%s, %s)", arg(c.At), arg(c.ID)))
	}
	var out []Discount
	var info PageInfo
	err := s.inStore(ctx, func(tx db.TenantTx, q *discountsdb.Queries) error {
		rows, err := tx.Query(ctx, "SELECT d.* FROM discounts d WHERE "+strings.Join(where, " AND ")+
			fmt.Sprintf(" ORDER BY d.created_at DESC, d.id DESC LIMIT %d", limit+1), args...)
		if err != nil {
			return err
		}
		list, err := pgx.CollectRows(rows, pgx.RowToStructByPos[discountsdb.Discount])
		if err != nil {
			return err
		}
		if len(list) > limit {
			list, info.HasNextPage = list[:limit], true
			raw, _ := json.Marshal(cursor{At: list[limit-1].CreatedAt, ID: list[limit-1].ID})
			info.EndCursor = base64.RawURLEncoding.EncodeToString(raw)
		}
		now := time.Now()
		for _, d := range list {
			v, err := view(d, now, current(ctx).Currency)
			if err != nil {
				return err
			}
			out = append(out, v)
		}
		return s.decorate(ctx, tx, q, out)
	})
	if out == nil {
		out = []Discount{}
	}
	return out, info, err
}

// ---------- codes ----------

type Code struct {
	ID         uuid.UUID `json:"id"`
	Code       string    `json:"code"`
	UsageCount int32     `json:"usage_count"`
	CreatedAt  time.Time `json:"created_at"`
}

func (s *Service) codeDiscount(ctx context.Context, q *discountsdb.Queries, id uuid.UUID) error {
	d, err := q.GetDiscount(ctx, id)
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrNotFound
	}
	if err != nil {
		return err
	}
	if d.Method != discountsdb.DiscountMethodCode {
		return errs.Invalid("automatic_discount", "Automatic discounts don't have codes.")
	}
	return nil
}

// Codes lists a discount's codes (Sooquna "codes" tab), 100 per page.
func (s *Service) Codes(ctx context.Context, id uuid.UUID, query string, page int) ([]Code, int64, error) {
	if err := authz.Require(ctx, authz.DiscountsView); err != nil {
		return nil, 0, err
	}
	out := []Code{}
	var total int64
	err := s.inStore(ctx, func(_ db.TenantTx, q *discountsdb.Queries) error {
		if err := s.codeDiscount(ctx, q, id); err != nil {
			return err
		}
		var err error
		if total, err = q.CountCodes(ctx, id); err != nil {
			return err
		}
		rows, err := q.ListCodes(ctx, discountsdb.ListCodesParams{DiscountID: id, Q: strings.TrimSpace(query), Lim: 100, Off: int32(max(page, 0) * 100)}) //nolint:gosec // bounded
		for _, c := range rows {
			out = append(out, Code{ID: c.ID, Code: c.Code, UsageCount: c.UsageCount, CreatedAt: c.CreatedAt})
		}
		return err
	})
	return out, total, err
}

// AddCodes adds codes typed by the merchant (one or many).
func (s *Service) AddCodes(ctx context.Context, id uuid.UUID, codes []string) (int64, error) {
	if err := authz.Require(ctx, authz.DiscountsManage); err != nil {
		return 0, err
	}
	if len(codes) == 0 || len(codes) > 1000 {
		return 0, fieldErr("codes", "invalid", "Add 1 to 1,000 codes at a time (or generate them).")
	}
	norm := make([]string, 0, len(codes))
	for _, c := range codes {
		n, err := normalizeCode(c)
		if err != nil {
			return 0, err
		}
		norm = append(norm, n)
	}
	var added int64
	err := s.inStore(ctx, func(tx db.TenantTx, q *discountsdb.Queries) error {
		if err := s.codeDiscount(ctx, q, id); err != nil {
			return err
		}
		var err error
		if added, err = q.InsertCodes(ctx, discountsdb.InsertCodesParams{StoreID: tx.StoreID(), DiscountID: id, Codes: norm}); err != nil {
			return err
		}
		if added < int64(len(norm)) {
			return fieldErr("codes", "taken", "Some codes are already used by a discount.")
		}
		return audit.Write(ctx, tx, audit.Entry{Action: "discount.codes_added", ResourceType: "discount", ResourceID: id.String(),
			Metadata: map[string]any{"count": added}})
	})
	return added, err
}

// codeAlphabet avoids look-alikes (0/O, 1/I/L).
const codeAlphabet = "ABCDEFGHJKMNPQRSTUVWXYZ23456789"

func randomCode(prefix string, n int) string {
	raw := crypto.RandomBytes(n)
	b := make([]byte, n)
	for i := range b {
		b[i] = codeAlphabet[int(raw[i])%len(codeAlphabet)]
	}
	return prefix + string(b)
}

// MaxGenerated is the bulk limit per discount (specs 16 §1).
const MaxGenerated = 100_000

// GenerateCodes creates count unique random codes ("SUMMER-K4M9TX2P").
func (s *Service) GenerateCodes(ctx context.Context, id uuid.UUID, count int, prefix string, length int) (int64, error) {
	if err := authz.Require(ctx, authz.DiscountsManage); err != nil {
		return 0, err
	}
	if count < 1 || count > MaxGenerated {
		return 0, fieldErr("count", "invalid", "Generate 1 to 100,000 codes.")
	}
	if length == 0 {
		length = 8
	}
	if length < 6 || length > 16 {
		return 0, fieldErr("length", "invalid", "Codes are 6 to 16 characters long.")
	}
	prefix = strings.ToUpper(strings.TrimSpace(prefix))
	if len(prefix) > 20 || strings.ContainsAny(prefix, " \t\n") {
		return 0, fieldErr("prefix", "invalid", "Prefixes have no spaces (20 characters at most).")
	}
	var added int64
	err := s.inStore(ctx, func(tx db.TenantTx, q *discountsdb.Queries) error {
		if err := s.codeDiscount(ctx, q, id); err != nil {
			return err
		}
		for attempt := 0; added < int64(count) && attempt < 10; attempt++ {
			need := int64(count) - added
			for need > 0 {
				batch := make([]string, 0, min(need, 10000))
				for range min(need, 10000) {
					batch = append(batch, randomCode(prefix, length))
				}
				n, err := q.InsertCodes(ctx, discountsdb.InsertCodesParams{StoreID: tx.StoreID(), DiscountID: id, Codes: batch})
				if err != nil {
					return err
				}
				added += n
				need -= int64(len(batch))
			}
		}
		if added < int64(count) {
			return errs.Conflict("codes_exhausted", "Couldn't generate enough unique codes. Try a longer code length.")
		}
		return audit.Write(ctx, tx, audit.Entry{Action: "discount.codes_generated", ResourceType: "discount", ResourceID: id.String(),
			Metadata: map[string]any{"count": added, "prefix": prefix}})
	})
	return added, err
}

func (s *Service) DeleteCode(ctx context.Context, id, codeID uuid.UUID) error {
	if err := authz.Require(ctx, authz.DiscountsManage); err != nil {
		return err
	}
	return s.inStore(ctx, func(tx db.TenantTx, q *discountsdb.Queries) error {
		if n, err := q.CountCodes(ctx, id); err != nil {
			return err
		} else if n <= 1 {
			return errs.Conflict("last_code", "A code discount needs at least one code.")
		}
		n, err := q.DeleteCode(ctx, discountsdb.DeleteCodeParams{ID: codeID, DiscountID: id})
		if err != nil {
			return err
		}
		if n == 0 {
			return ErrCodeNotFound
		}
		return audit.Write(ctx, tx, audit.Entry{Action: "discount.code_deleted", ResourceType: "discount", ResourceID: id.String(),
			Metadata: map[string]any{"code_id": codeID.String()}})
	})
}

// ExportCodes writes the discount's codes as CSV (code, uses, created).
func (s *Service) ExportCodes(ctx context.Context, id uuid.UUID, w io.Writer) error {
	if err := authz.Require(ctx, authz.DiscountsView); err != nil {
		return err
	}
	return s.inStore(ctx, func(_ db.TenantTx, q *discountsdb.Queries) error {
		if err := s.codeDiscount(ctx, q, id); err != nil {
			return err
		}
		rows, err := q.AllCodes(ctx, id)
		if err != nil {
			return err
		}
		cw := csv.NewWriter(w)
		_ = cw.Write([]string{"Code", "Uses", "Created at"})
		for _, r := range rows {
			_ = cw.Write([]string{r.Code, strconv.Itoa(int(r.UsageCount)), r.CreatedAt.UTC().Format(time.RFC3339)})
		}
		cw.Flush()
		return cw.Error()
	})
}

// Lookup finds the discount behind a code (Sooquna codeDiscountNodeByCode).
func (s *Service) Lookup(ctx context.Context, code string) (Discount, error) {
	if err := authz.Require(ctx, authz.DiscountsView); err != nil {
		return Discount{}, err
	}
	var id uuid.UUID
	err := s.inStore(ctx, func(_ db.TenantTx, q *discountsdb.Queries) error {
		c, err := q.GetCode(ctx, strings.TrimSpace(code))
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrCodeNotFound
		}
		id = c.DiscountID
		return err
	})
	if err != nil {
		return Discount{}, err
	}
	return s.Get(ctx, id)
}

// Duplicate copies a discount; code discounts get a fresh random code.
func (s *Service) Duplicate(ctx context.Context, id uuid.UUID) (Discount, error) {
	d, err := s.Get(ctx, id)
	if err != nil {
		return Discount{}, err
	}
	in := Input{Title: d.Title + " (copy)", Method: d.Method, Type: d.Type, ValueType: d.ValueType, Value: d.Value, AppliesTo: d.AppliesTo,
		BXGY: d.BXGY, Shipping: d.Shipping, CustomerEligibility: d.CustomerEligibility, MinRequirement: d.MinRequirement,
		CombinesWith: d.CombinesWith, UsageLimit: d.UsageLimit, OncePerCustomer: d.OncePerCustomer, EndsAt: d.EndsAt}
	if in.EndsAt != nil && !in.EndsAt.After(time.Now()) {
		in.EndsAt = nil
	}
	if d.Method == "code" {
		in.Code = randomCode("", 10)
		in.Title = in.Code
	}
	return s.Create(ctx, in)
}

// ---------- redemptions ----------

type Redemption struct {
	ID         uuid.UUID  `json:"id"`
	OrderID    uuid.UUID  `json:"order_id"`
	CustomerID *uuid.UUID `json:"customer_id"`
	Amount     string     `json:"amount"`
	CreatedAt  time.Time  `json:"created_at"`
}

func (s *Service) Redemptions(ctx context.Context, id uuid.UUID) ([]Redemption, error) {
	if err := authz.Require(ctx, authz.DiscountsView); err != nil {
		return nil, err
	}
	out := []Redemption{}
	err := s.inStore(ctx, func(_ db.TenantTx, q *discountsdb.Queries) error {
		rows, err := q.ListRedemptions(ctx, id)
		for _, r := range rows {
			out = append(out, Redemption{ID: r.ID, OrderID: r.OrderID, CustomerID: r.CustomerID, Amount: decimal(r.Amount, r.Currency), CreatedAt: r.CreatedAt})
		}
		return err
	})
	return out, err
}

// RedeemInput is one discount used by an order.
type RedeemInput struct {
	DiscountID uuid.UUID
	CodeID     *uuid.UUID
	OrderID    uuid.UUID
	CustomerID *uuid.UUID
	Email      string
	Phone      string
	Amount     int64
	Currency   string
}

// Redeem counts a use inside the order transaction (module 13). The
// conditional update makes concurrent checkouts unable to exceed the limit
// (specs 16 §3); once-per-customer is enforced here too.
func (s *Service) Redeem(ctx context.Context, tx db.TenantTx, in RedeemInput) error {
	q := discountsdb.New(tx)
	d, err := q.GetDiscountForUpdate(ctx, in.DiscountID)
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrNotFound
	}
	if err != nil {
		return err
	}
	if d.OncePerCustomer {
		var email, ph *string
		if in.Email != "" {
			email = &in.Email
		}
		if in.Phone != "" {
			ph = &in.Phone
		}
		used, err := q.CustomerRedeemed(ctx, discountsdb.CustomerRedeemedParams{DiscountID: d.ID, CustomerID: in.CustomerID, Email: email, Phone: ph})
		if err != nil {
			return err
		}
		if used {
			return ErrAlreadyUsed
		}
	}
	if _, err := q.UseDiscount(ctx, d.ID); errors.Is(err, pgx.ErrNoRows) {
		return ErrUsageLimitReached
	} else if err != nil {
		return err
	}
	if in.CodeID != nil {
		if err := q.UseCode(ctx, *in.CodeID); err != nil {
			return err
		}
	}
	var email, ph *string
	if in.Email != "" {
		email = &in.Email
	}
	if in.Phone != "" {
		ph = &in.Phone
	}
	return q.InsertRedemption(ctx, discountsdb.InsertRedemptionParams{StoreID: tx.StoreID(), ID: ids.New(), DiscountID: d.ID, CodeID: in.CodeID,
		OrderID: in.OrderID, CustomerID: in.CustomerID, Email: email, Phone: ph, Amount: in.Amount, Currency: in.Currency})
}

// AppliedDiscount is one discount on a placed order.
type AppliedDiscount struct {
	DiscountID uuid.UUID
	Code       string
	Amount     int64
}

// RedeemApplied counts every discount of a new order (usage limits, once
// per customer), looking up the codes used.
func (s *Service) RedeemApplied(ctx context.Context, tx db.TenantTx, orderID uuid.UUID, customerID *uuid.UUID, email, phone, currency string,
	applied []AppliedDiscount) error {
	q := discountsdb.New(tx)
	for _, a := range applied {
		in := RedeemInput{DiscountID: a.DiscountID, OrderID: orderID, CustomerID: customerID, Email: email, Phone: phone, Amount: a.Amount, Currency: currency}
		if a.Code != "" {
			if c, err := q.GetCode(ctx, a.Code); err == nil {
				in.CodeID = &c.ID
			}
		}
		// A race past a limit at payment time doesn't undo a paid order: the
		// buyer keeps the price they were shown.
		// ErrNotFound: an app function's discount (specs-v2/43), not stored.
		if err := s.Redeem(ctx, tx, in); err != nil && !errors.Is(err, ErrAlreadyUsed) && !errors.Is(err, ErrUsageLimitReached) && !errors.Is(err, ErrNotFound) {
			return err
		}
	}
	return nil
}

// IssueCode makes a one-off code under the platform's discount for a
// feature (key, e.g. "abandoned_recovery"): percent off the order, valid
// for ttl, usable once. The discount is created (or its percentage
// updated) on first use.
func (s *Service) IssueCode(ctx context.Context, tx db.TenantTx, key, title string, percent int, ttl time.Duration, prefix string) (string, error) {
	if percent <= 0 || percent > 90 {
		return "", fieldErr("percent", "invalid", "Choose 1 to 90 percent.")
	}
	var id uuid.UUID
	err := tx.QueryRow(ctx, `INSERT INTO discounts (store_id, id, title, method, type, value_type, value, starts_at, created_by, system_key)
		VALUES ($1, $2, $3, 'code', 'order', 'percentage', $4, now() - interval '1 day', 'Sooquna', $5)
		ON CONFLICT (store_id, system_key) WHERE system_key IS NOT NULL DO UPDATE SET value = excluded.value, title = excluded.title
		RETURNING id`, tx.StoreID(), ids.New(), title, int64(percent)*100, key).Scan(&id)
	if err != nil {
		return "", err
	}
	for range 5 {
		code := randomCode(prefix, 8)
		tag, err := tx.Exec(ctx, `INSERT INTO discount_codes (store_id, id, discount_id, code, expires_at, max_uses) VALUES ($1, $2, $3, $4, $5, 1)
			ON CONFLICT (store_id, code) DO NOTHING`, tx.StoreID(), ids.New(), id, code, time.Now().Add(ttl))
		if err != nil {
			return "", err
		}
		if tag.RowsAffected() == 1 {
			return code, nil
		}
	}
	return "", errors.New("discounts: no free code")
}

// RewardInput is a reward a customer redeemed points for (specs-v2/50): a
// discount template kept per reward (Key), and a single-use code for them.
type RewardInput struct {
	Key        string    // the reward ("loyalty:<id>"): its discount is shared by every code
	Title      string    // shown at checkout
	Type       string    // order | shipping | product
	Input      Input     // value, applies_to, min_requirement, combines_with
	CustomerID uuid.UUID // the only customer who can use the code
	TTL        time.Duration
	Prefix     string
}

// CheckReward validates a reward's discount (the loyalty program's save).
func (s *Service) CheckReward(ctx context.Context, tx db.TenantTx, typ string, in Input) error {
	_, err := s.check(ctx, tx, typ, &in)
	return err
}

// IssueReward makes a single-use code bound to the customer and returns it.
func (s *Service) IssueReward(ctx context.Context, tx db.TenantTx, r RewardInput) (string, error) {
	in := r.Input
	in.Title = r.Title
	st, err := s.check(ctx, tx, r.Type, &in)
	if err != nil {
		return "", err
	}
	var id uuid.UUID
	err = tx.QueryRow(ctx, `INSERT INTO discounts (store_id, id, title, method, type, value_type, value, applies_to, prerequisites, shipping,
		customer_eligibility, min_requirement, combines_with, starts_at, created_by, system_key)
		VALUES ($1, $2, $3, 'code', $4, $5, $6, $7, $8, $9, $10, $11, $12, now() - interval '1 day', 'Sooquna', $13)
		ON CONFLICT (store_id, system_key) WHERE system_key IS NOT NULL DO UPDATE SET title = excluded.title, type = excluded.type,
		  value_type = excluded.value_type, value = excluded.value, applies_to = excluded.applies_to, shipping = excluded.shipping,
		  min_requirement = excluded.min_requirement, combines_with = excluded.combines_with, ends_at = NULL
		RETURNING id`, tx.StoreID(), ids.New(), st.title, r.Type, st.valueType, st.value, st.appliesTo, st.prerequisites, st.shipping,
		st.eligibility, st.minReq, st.combo, r.Key).Scan(&id)
	if err != nil {
		return "", err
	}
	for range 5 {
		code := randomCode(r.Prefix, 8)
		tag, err := tx.Exec(ctx, `INSERT INTO discount_codes (store_id, id, discount_id, code, expires_at, max_uses, customer_id)
			VALUES ($1, $2, $3, $4, $5, 1, $6) ON CONFLICT (store_id, code) DO NOTHING`, tx.StoreID(), ids.New(), id, code, time.Now().Add(r.TTL), r.CustomerID)
		if err != nil {
			return "", err
		}
		if tag.RowsAffected() == 1 {
			return code, nil
		}
	}
	return "", errors.New("discounts: no free code")
}

// CodeUsed says whether codes were used (a customer's reward list).
func (s *Service) CodeUsed(ctx context.Context, tx db.TenantTx, codes []string) (map[string]bool, error) {
	out := map[string]bool{}
	if len(codes) == 0 {
		return out, nil
	}
	rows, err := tx.Query(ctx, `SELECT code::text, usage_count > 0 OR (expires_at IS NOT NULL AND expires_at < now()) FROM discount_codes WHERE code = ANY($1::citext[])`, codes)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var c string
		var used bool
		if err := rows.Scan(&c, &used); err != nil {
			return nil, err
		}
		out[strings.ToUpper(c)] = used
	}
	return out, rows.Err()
}
