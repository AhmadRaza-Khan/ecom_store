package customers

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sooquna/sooquna/internal/authz"
	"github.com/sooquna/sooquna/internal/customers/customersdb"
	"github.com/sooquna/sooquna/internal/platform/db"
	"github.com/sooquna/sooquna/internal/platform/errs"
)

// Filter is the customers index query (specs 10 §7); fields combine with AND.
type Filter struct {
	Query          string // name, email or phone (name only without customers.view_pii)
	Tag            string
	SegmentID      *uuid.UUID
	EmailMarketing string // subscribed | not_subscribed | pending | unsubscribed
	State          string // enabled | disabled | invited | declined
	CreatedMin     *time.Time
	CreatedMax     *time.Time
	UpdatedMin     *time.Time
	UpdatedMax     *time.Time
	IDs            []uuid.UUID
	Sort           string // -created_at (default), created_at, -updated_at, updated_at, name, -name, -amount_spent, amount_spent, -orders_count, orders_count
	Limit          int
	After          string
}

type PageInfo struct {
	HasNextPage bool   `json:"has_next_page"`
	EndCursor   string `json:"end_cursor,omitempty"`
}

var sorts = map[string]struct {
	col  string
	desc bool
	num  bool
}{
	"-created_at": {"c.created_at", true, false}, "created_at": {"c.created_at", false, false},
	"-updated_at": {"c.updated_at", true, false}, "updated_at": {"c.updated_at", false, false},
	"name": {"lower(c.first_name || ' ' || c.last_name)", false, false}, "-name": {"lower(c.first_name || ' ' || c.last_name)", true, false},
	"-amount_spent": {"c.total_spent", true, true}, "amount_spent": {"c.total_spent", false, true},
	"-orders_count": {"c.orders_count", true, true}, "orders_count": {"c.orders_count", false, true},
}

type cursor struct {
	K  string    `json:"k"`
	ID uuid.UUID `json:"i"`
}

var errBadCursor = errs.Invalid("invalid_cursor", "The page cursor is invalid.")

func escapeLike(s string) string {
	return strings.NewReplacer(`\`, `\\`, "%", `\%`, "_", `\_`).Replace(s)
}

// phoneish: "5555 1234", "+974-5555-1234" search by digits.
func phoneish(q string) (string, bool) {
	digits := strings.Builder{}
	for _, r := range q {
		switch {
		case r >= '0' && r <= '9':
			digits.WriteRune(r)
		case r == ' ' || r == '-' || r == '+' || r == '(' || r == ')':
		default:
			return "", false
		}
	}
	return digits.String(), digits.Len() >= 4
}

// where builds the filter (without pagination) over customers "c".
func (s *Service) where(ctx context.Context, tx db.TenantTx, f Filter, args []any) ([]string, []any, error) {
	arg := func(v any) string { args = append(args, v); return "$" + strconv.Itoa(len(args)) }
	where := []string{"c.deleted_at IS NULL"}
	if q := strings.TrimSpace(f.Query); q != "" {
		if digits, ok := phoneish(q); ok && authz.CanSeePII(ctx) {
			where = append(where, "c.phone LIKE "+arg("%"+digits+"%"))
		} else {
			like := "%" + escapeLike(strings.ToLower(q)) + "%"
			if authz.CanSeePII(ctx) {
				where = append(where, "c.search_text LIKE "+arg(like))
			} else {
				where = append(where, "lower(c.first_name || ' ' || c.last_name) LIKE "+arg(like))
			}
		}
	}
	if f.Tag != "" {
		where = append(where, "EXISTS (SELECT 1 FROM customer_tags t WHERE t.store_id = c.store_id AND t.customer_id = c.id AND lower(t.tag) = lower("+arg(f.Tag)+"))")
	}
	if f.EmailMarketing != "" {
		if !contains(consentStates, f.EmailMarketing) {
			return nil, nil, errs.Invalid("invalid_email_marketing", "Unknown subscription state.")
		}
		where = append(where, "c.email_marketing_state = "+arg(f.EmailMarketing))
	}
	if f.State != "" {
		if !contains([]string{"enabled", "disabled", "invited", "declined"}, f.State) {
			return nil, nil, errs.Invalid("invalid_state", "Unknown account state.")
		}
		where = append(where, "c.state::text = "+arg(f.State))
	}
	for _, r := range []struct {
		t   *time.Time
		sql string
	}{{f.CreatedMin, "c.created_at >= "}, {f.CreatedMax, "c.created_at <= "}, {f.UpdatedMin, "c.updated_at >= "}, {f.UpdatedMax, "c.updated_at <= "}} {
		if r.t != nil {
			where = append(where, r.sql+arg(*r.t))
		}
	}
	if len(f.IDs) > 0 {
		where = append(where, "c.id = ANY("+arg(f.IDs)+"::uuid[])")
	}
	if f.SegmentID != nil {
		cond, a, err := s.segmentCondition(ctx, tx, *f.SegmentID, args)
		if err != nil {
			return nil, nil, err
		}
		where, args = append(where, "("+cond+")"), a
	}
	return where, args, nil
}

func contains(list []string, v string) bool {
	for _, x := range list {
		if x == v {
			return true
		}
	}
	return false
}

// List returns one page of customers.
func (s *Service) List(ctx context.Context, f Filter) ([]Customer, PageInfo, error) {
	if err := authz.Require(ctx, authz.CustomersView); err != nil {
		return nil, PageInfo{}, err
	}
	if f.Sort == "" {
		f.Sort = "-created_at"
	}
	srt, ok := sorts[f.Sort]
	if !ok {
		return nil, PageInfo{}, errs.Invalid("invalid_sort", "Unknown sort.")
	}
	limit := f.Limit
	if limit <= 0 {
		limit = 50
	}
	limit = min(limit, 250)
	var out []Customer
	var info PageInfo
	err := s.inStore(ctx, func(tx db.TenantTx, q *customersdb.Queries) error {
		where, args, err := s.where(ctx, tx, f, nil)
		if err != nil {
			return err
		}
		arg := func(v any) string { args = append(args, v); return "$" + strconv.Itoa(len(args)) }
		cmp, dir := "<", "DESC"
		if !srt.desc {
			cmp, dir = ">", "ASC"
		}
		if f.After != "" {
			raw, err := base64.RawURLEncoding.DecodeString(f.After)
			var c cursor
			if err != nil || json.Unmarshal(raw, &c) != nil {
				return errBadCursor
			}
			var key any = c.K
			switch {
			case srt.num:
				n, err := strconv.ParseInt(c.K, 10, 64)
				if err != nil {
					return errBadCursor
				}
				key = n
			case strings.HasSuffix(srt.col, "_at"):
				t, err := time.Parse(time.RFC3339Nano, c.K)
				if err != nil {
					return errBadCursor
				}
				key = t
			}
			where = append(where, fmt.Sprintf("(%s, c.id) %s (%s, %s)", srt.col, cmp, arg(key), arg(c.ID)))
		}
		keyExpr := srt.col + "::text"
		if strings.HasSuffix(srt.col, "_at") {
			keyExpr = "to_char(" + srt.col + " AT TIME ZONE 'UTC', 'YYYY-MM-DD\"T\"HH24:MI:SS.US\"Z\"')"
		}
		sql := fmt.Sprintf(`SELECT c.*, %s FROM customers c WHERE %s ORDER BY %s %s, c.id %s LIMIT %d`,
			keyExpr, strings.Join(where, " AND "), srt.col, dir, dir, limit+1)
		rows, err := tx.Query(ctx, sql, args...)
		if err != nil {
			return err
		}
		var keys []string
		list, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (customersdb.Customer, error) {
			var c customersdb.Customer
			var key string
			err := r.Scan(&c.StoreID, &c.ID, &c.Email, &c.Phone, &c.FirstName, &c.LastName, &c.Locale, &c.State, &c.Note, &c.TaxExempt,
				&c.TaxExemptions, &c.EmailMarketingState, &c.EmailOptInLevel, &c.EmailConsentUpdatedAt, &c.SmsMarketingState, &c.SmsOptInLevel,
				&c.SmsConsentUpdatedAt, &c.OrdersCount, &c.TotalSpent, &c.Currency, &c.FirstOrderAt, &c.LastOrderAt, &c.MergedIntoID, &c.ErasedAt,
				&c.CreatedAt, &c.UpdatedAt, &c.DeletedAt, &c.Version, &c.SearchText, &c.IsSample, &c.WhatsappMarketingState, &c.WhatsappConsentUpdatedAt, &key)
			keys = append(keys, key)
			return c, err
		})
		if err != nil {
			return err
		}
		if len(list) > limit {
			list, info.HasNextPage = list[:limit], true
			raw, _ := json.Marshal(cursor{K: keys[limit-1], ID: list[limit-1].ID})
			info.EndCursor = base64.RawURLEncoding.EncodeToString(raw)
		}
		out, err = s.decorate(ctx, q, list)
		return err
	})
	if out == nil {
		out = []Customer{}
	}
	return out, info, err
}

// decorate adds tags and default addresses in two queries.
func (s *Service) decorate(ctx context.Context, q *customersdb.Queries, list []customersdb.Customer) ([]Customer, error) {
	out := make([]Customer, 0, len(list))
	if len(list) == 0 {
		return out, nil
	}
	idList := make([]uuid.UUID, len(list))
	for i, c := range list {
		idList[i] = c.ID
	}
	tagRows, err := q.TagsForCustomers(ctx, idList)
	if err != nil {
		return nil, err
	}
	tags := map[uuid.UUID][]string{}
	for _, t := range tagRows {
		tags[t.CustomerID] = append(tags[t.CustomerID], t.Tag)
	}
	addrRows, err := q.DefaultAddresses(ctx, idList)
	if err != nil {
		return nil, err
	}
	addrs := map[uuid.UUID]*customersdb.CustomerAddress{}
	for i := range addrRows {
		addrs[addrRows[i].CustomerID] = &addrRows[i]
	}
	pii := authz.CanSeePII(ctx)
	for _, c := range list {
		out = append(out, customerView(c, tags[c.ID], addrs[c.ID], pii))
	}
	return out, nil
}

// Count returns how many customers match the filter (index header, exports).
func (s *Service) Count(ctx context.Context, f Filter) (int64, error) {
	if err := authz.Require(ctx, authz.CustomersView); err != nil {
		return 0, err
	}
	var n int64
	err := s.inStore(ctx, func(tx db.TenantTx, _ *customersdb.Queries) error {
		var err error
		n, err = s.count(ctx, tx, f)
		return err
	})
	return n, err
}

func (s *Service) count(ctx context.Context, tx db.TenantTx, f Filter) (int64, error) {
	where, args, err := s.where(ctx, tx, f, nil)
	if err != nil {
		return 0, err
	}
	var n int64
	err = tx.QueryRow(ctx, "SELECT count(*) FROM customers c WHERE "+strings.Join(where, " AND "), args...).Scan(&n)
	return n, err
}

// matchingIDs lists every customer id matching f (exports, bulk actions).
func (s *Service) matchingIDs(ctx context.Context, tx db.TenantTx, f Filter) ([]uuid.UUID, error) {
	where, args, err := s.where(ctx, tx, f, nil)
	if err != nil {
		return nil, err
	}
	rows, err := tx.Query(ctx, "SELECT c.id FROM customers c WHERE "+strings.Join(where, " AND ")+" ORDER BY c.created_at, c.id", args...)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[uuid.UUID])
}
