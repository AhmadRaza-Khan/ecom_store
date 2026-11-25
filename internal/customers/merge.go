package customers

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sooquna/sooquna/internal/audit"
	"github.com/sooquna/sooquna/internal/authz"
	"github.com/sooquna/sooquna/internal/customers/customersdb"
	"github.com/sooquna/sooquna/internal/platform/db"
	"github.com/sooquna/sooquna/internal/platform/errs"
)

// ---------- duplicate detection (specs 10 §4) ----------

type Duplicate struct {
	Customer
	Reasons []string `json:"reasons"` // same_email | same_phone | similar_name_same_address
}

// emailKey is the mailbox behind an address: case, "+tags" and (for Gmail)
// dots don't change where mail goes.
const emailKey = `CASE WHEN split_part(lower(%[1]s::text), '@', 2) IN ('gmail.com', 'googlemail.com')
	THEN replace(regexp_replace(split_part(lower(%[1]s::text), '@', 1), '\+.*$', ''), '.', '') || '@gmail.com'
	ELSE regexp_replace(split_part(lower(%[1]s::text), '@', 1), '\+.*$', '') || '@' || split_part(lower(%[1]s::text), '@', 2) END`

func emailKeySQL(col string) string { return strings.ReplaceAll(emailKey, "%[1]s", col) }

var duplicatesSQL = `
WITH t AS (SELECT * FROM customers WHERE id = $1 AND deleted_at IS NULL)
SELECT c.id,
  (t.email IS NOT NULL AND c.email IS NOT NULL AND ` + emailKeySQL("c.email") + ` = ` + emailKeySQL("t.email") + `) AS same_email,
  (t.phone IS NOT NULL AND c.phone IS NOT NULL AND right(c.phone, 8) = right(t.phone, 8)) AS same_phone,
  (length(trim(t.first_name || t.last_name)) > 0
    AND similarity(lower(c.first_name || ' ' || c.last_name), lower(t.first_name || ' ' || t.last_name)) >= 0.6
    AND EXISTS (SELECT 1 FROM customer_addresses a1 JOIN customer_addresses a2 ON a2.store_id = a1.store_id
      WHERE a1.store_id = c.store_id AND a1.customer_id = c.id AND a2.customer_id = t.id
        AND a1.country_code = a2.country_code AND lower(a1.city) = lower(a2.city)
        AND (lower(a1.address1) = lower(a2.address1) AND a1.address1 <> '' OR a1.extra = a2.extra AND a1.extra <> '{}'::jsonb))) AS similar_name
FROM customers c, t
WHERE c.id <> t.id AND c.deleted_at IS NULL AND c.erased_at IS NULL
  AND ((t.email IS NOT NULL AND c.email IS NOT NULL AND ` + emailKeySQL("c.email") + ` = ` + emailKeySQL("t.email") + `)
    OR (t.phone IS NOT NULL AND c.phone IS NOT NULL AND right(c.phone, 8) = right(t.phone, 8))
    OR (length(trim(t.first_name || t.last_name)) > 0 AND lower(c.first_name || ' ' || c.last_name) % lower(t.first_name || ' ' || t.last_name)))
ORDER BY c.created_at
LIMIT 50`

// Duplicates lists likely duplicates of a customer.
func (s *Service) Duplicates(ctx context.Context, id uuid.UUID) ([]Duplicate, error) {
	if err := authz.Require(ctx, authz.CustomersView); err != nil {
		return nil, err
	}
	out := []Duplicate{}
	err := s.inStore(ctx, func(tx db.TenantTx, q *customersdb.Queries) error {
		if _, err := q.GetCustomer(ctx, id); errors.Is(err, pgx.ErrNoRows) {
			return ErrNotFound
		}
		rows, err := tx.Query(ctx, duplicatesSQL, id)
		if err != nil {
			return err
		}
		type match struct {
			id                      uuid.UUID
			email, phone, nameMatch bool
		}
		matches, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (match, error) {
			var m match
			return m, r.Scan(&m.id, &m.email, &m.phone, &m.nameMatch)
		})
		if err != nil {
			return err
		}
		for _, m := range matches {
			if !m.email && !m.phone && !m.nameMatch {
				continue // similar name only: too weak on its own
			}
			c, err := q.GetCustomer(ctx, m.id)
			if err != nil {
				return err
			}
			list, err := s.decorate(ctx, q, []customersdb.Customer{c})
			if err != nil {
				return err
			}
			d := Duplicate{Customer: list[0], Reasons: []string{}}
			if m.email {
				d.Reasons = append(d.Reasons, "same_email")
			}
			if m.phone {
				d.Reasons = append(d.Reasons, "same_phone")
			}
			if m.nameMatch {
				d.Reasons = append(d.Reasons, "similar_name_same_address")
			}
			out = append(out, d)
		}
		return nil
	})
	return out, err
}

// ---------- merge ----------

// mergeFields are the scalar fields a merge can take from either customer.
var mergeFields = []string{"first_name", "last_name", "email", "phone", "locale", "note", "tax_exempt"}

type Conflict struct {
	Field  string `json:"field"`
	Target any    `json:"target"`
	Source any    `json:"source"`
}

type MergePreview struct {
	Target     Customer   `json:"target"`
	Source     Customer   `json:"source"`
	Conflicts  []Conflict `json:"conflicts"`  // both have different values: choose
	Metafields []Conflict `json:"metafields"` // same key on both
}

// MergeInput merges SourceID into the target. Keep maps a field (or
// "metafield:namespace.key") to "source" to take the source's value; the
// target's value wins otherwise, blanks are filled from the source and notes
// are combined.
type MergeInput struct {
	SourceID uuid.UUID         `json:"source_id"`
	Keep     map[string]string `json:"keep"`
}

func mergeAccess(ctx context.Context) error {
	if err := authz.Require(ctx, authz.CustomersEdit); err != nil {
		return err
	}
	if err := authz.Require(ctx, authz.CustomersDelete); err != nil {
		return err
	}
	if !authz.CanSeePII(ctx) {
		return ErrPIIRequired
	}
	return nil
}

func fieldValue(c customersdb.Customer, f string) any {
	switch f {
	case "first_name":
		return c.FirstName
	case "last_name":
		return c.LastName
	case "email":
		return c.Email
	case "phone":
		return c.Phone
	case "locale":
		return c.Locale
	case "note":
		return c.Note
	case "tax_exempt":
		return c.TaxExempt
	}
	return nil
}

func blank(v any) bool {
	switch x := v.(type) {
	case string:
		return x == ""
	case *string:
		return x == nil || *x == ""
	case bool:
		return !x
	}
	return v == nil
}

func same(a, b any) bool {
	ra, _ := json.Marshal(a)
	rb, _ := json.Marshal(b)
	return string(ra) == string(rb)
}

// lockPair loads both customers FOR UPDATE in id order (no deadlocks
// between concurrent merges).
func lockPair(ctx context.Context, q *customersdb.Queries, targetID, sourceID uuid.UUID) (customersdb.Customer, customersdb.Customer, error) {
	if targetID == sourceID {
		return customersdb.Customer{}, customersdb.Customer{}, errs.Invalid("same_customer", "Choose a different customer to merge.")
	}
	first, second := targetID, sourceID
	if strings.Compare(sourceID.String(), targetID.String()) < 0 {
		first, second = sourceID, targetID
	}
	a, err := mustGet(ctx, q, first)
	if err != nil {
		return a, a, err
	}
	b, err := mustGet(ctx, q, second)
	if err != nil {
		return a, b, err
	}
	if first == targetID {
		return a, b, nil
	}
	return b, a, nil
}

// PreviewMerge shows both customers and the values that need a choice.
func (s *Service) PreviewMerge(ctx context.Context, targetID, sourceID uuid.UUID) (MergePreview, error) {
	if err := mergeAccess(ctx); err != nil {
		return MergePreview{}, err
	}
	var out MergePreview
	err := s.inStore(ctx, func(tx db.TenantTx, q *customersdb.Queries) error {
		t, src, err := lockPair(ctx, q, targetID, sourceID)
		if err != nil {
			return err
		}
		if out.Target, err = s.load(ctx, q, t); err != nil {
			return err
		}
		if out.Source, err = s.load(ctx, q, src); err != nil {
			return err
		}
		out.Conflicts, out.Metafields = []Conflict{}, []Conflict{}
		for _, f := range mergeFields {
			tv, sv := fieldValue(t, f), fieldValue(src, f)
			if !blank(tv) && !blank(sv) && !same(tv, sv) && f != "note" {
				out.Conflicts = append(out.Conflicts, Conflict{Field: f, Target: tv, Source: sv})
			}
		}
		if s.catalog != nil {
			tm, err := s.catalog.OwnerMetafieldValues(ctx, tx, "customer", t.ID)
			if err != nil {
				return err
			}
			sm, err := s.catalog.OwnerMetafieldValues(ctx, tx, "customer", src.ID)
			if err != nil {
				return err
			}
			for k, sv := range sm {
				if tv, ok := tm[k]; ok && string(tv) != string(sv) {
					out.Metafields = append(out.Metafields, Conflict{Field: k, Target: tv, Source: sv})
				}
			}
			slices.SortFunc(out.Metafields, func(a, b Conflict) int { return strings.Compare(a.Field, b.Field) })
		}
		return nil
	})
	return out, err
}

// Merge moves everything from the source customer into the target: tags,
// addresses, timeline, metafields, order stats, sign-in methods. The source
// is kept as a pointer (merged_into_id) so its id keeps resolving.
func (s *Service) Merge(ctx context.Context, targetID uuid.UUID, in MergeInput) (Customer, error) {
	if err := mergeAccess(ctx); err != nil {
		return Customer{}, err
	}
	for k, v := range in.Keep {
		if v != "source" && v != "target" {
			return Customer{}, fieldErr("keep."+k, "invalid", "Choose source or target.")
		}
	}
	err := s.inStore(ctx, func(tx db.TenantTx, q *customersdb.Queries) error {
		t, src, err := lockPair(ctx, q, targetID, in.SourceID)
		if err != nil {
			return err
		}
		if t.ErasedAt != nil || src.ErasedAt != nil {
			return errs.Conflict("customer_erased", "An erased customer can't be merged.")
		}
		take := func(f string) bool {
			if in.Keep[f] == "source" {
				return true
			}
			return in.Keep[f] != "target" && blank(fieldValue(t, f)) && !blank(fieldValue(src, f))
		}
		p := customersdb.UpdateCustomerParams{ID: t.ID, Email: t.Email, Phone: t.Phone, FirstName: t.FirstName, LastName: t.LastName,
			Locale: t.Locale, State: t.State, Note: t.Note, TaxExempt: t.TaxExempt, TaxExemptions: t.TaxExemptions}
		if take("first_name") {
			p.FirstName = src.FirstName
		}
		if take("last_name") {
			p.LastName = src.LastName
		}
		if take("email") {
			p.Email = src.Email
		}
		if take("phone") {
			p.Phone = src.Phone
		}
		if take("locale") {
			p.Locale = src.Locale
		}
		if take("tax_exempt") {
			p.TaxExempt, p.TaxExemptions = src.TaxExempt, src.TaxExemptions
		}
		switch {
		case in.Keep["note"] == "source":
			p.Note = src.Note
		case in.Keep["note"] != "target" && src.Note != "" && src.Note != t.Note:
			p.Note = strings.TrimSpace(t.Note + "\n\n" + src.Note)
			if len([]rune(p.Note)) > 5000 {
				p.Note = string([]rune(p.Note)[:5000])
			}
		}
		if p.State != customersdb.CustomerStateEnabled && src.State == customersdb.CustomerStateEnabled {
			p.State = customersdb.CustomerStateEnabled
		}
		// The source leaves the unique email/phone indexes before the target
		// may take its values.
		if err := q.MarkMerged(ctx, customersdb.MarkMergedParams{ID: src.ID, IntoID: &t.ID}); err != nil {
			return err
		}
		if _, err := q.UpdateCustomer(ctx, p); err != nil {
			return duplicateErr(err)
		}
		if err := s.mergeChildren(ctx, tx, q, t, src, in); err != nil {
			return err
		}
		name := displayName(src.FirstName, src.LastName, src.Email, src.Phone)
		if err := s.record(ctx, tx, t.ID, "customer.merged", map[string]any{"source_id": src.ID.String(), "source_name": name}); err != nil {
			return err
		}
		if err := audit.Write(ctx, tx, audit.Entry{Action: "customer.merged", ResourceType: resourceCustomer, ResourceID: t.ID.String(),
			Metadata: map[string]any{"source_id": src.ID.String(), "kept_from_source": keptFields(in.Keep)}}); err != nil {
			return err
		}
		if err := s.emit(ctx, tx, "customer.merged", t.ID, map[string]any{"merged_customer_id": src.ID.String()}); err != nil {
			return err
		}
		return s.emit(ctx, tx, "customer.deleted", src.ID, map[string]any{"merged_into_id": t.ID.String()})
	})
	if err != nil {
		return Customer{}, err
	}
	return s.Get(ctx, targetID)
}

func keptFields(keep map[string]string) []string {
	out := []string{}
	for k, v := range keep {
		if v == "source" {
			out = append(out, k)
		}
	}
	slices.Sort(out)
	return out
}

func (s *Service) mergeChildren(ctx context.Context, tx db.TenantTx, q *customersdb.Queries, t, src customersdb.Customer, in MergeInput) error {
	// Tags: union.
	tt, err := q.CustomerTags(ctx, t.ID)
	if err != nil {
		return err
	}
	st, err := q.CustomerTags(ctx, src.ID)
	if err != nil {
		return err
	}
	if err := s.setTags(ctx, tx, q, t.ID, append(tt, st...)); err != nil {
		return err
	}
	if err := q.DeleteCustomerTags(ctx, src.ID); err != nil {
		return err
	}
	// Addresses: all move; the target keeps its default (or gets one).
	if err := q.MoveAddresses(ctx, customersdb.MoveAddressesParams{FromID: src.ID, ToID: t.ID}); err != nil {
		return err
	}
	if n, err := q.CountAddresses(ctx, t.ID); err != nil {
		return err
	} else if n > 0 {
		var hasDefault bool
		if err := tx.QueryRow(ctx, "SELECT EXISTS (SELECT 1 FROM customer_addresses WHERE customer_id = $1 AND is_default)", t.ID).Scan(&hasDefault); err != nil {
			return err
		}
		if !hasDefault {
			oldest, err := q.OldestAddress(ctx, t.ID)
			if err != nil {
				return err
			}
			if err := q.SetDefaultAddress(ctx, customersdb.SetDefaultAddressParams{CustomerID: t.ID, ID: oldest}); err != nil {
				return err
			}
		}
	}
	// Marketing: a subscription on either side survives (consent given is
	// consent given); the history stays on each row (append-only).
	for _, ch := range []struct {
		channel        string
		tState, sState string
		sLevel         string
	}{{"email", t.EmailMarketingState, src.EmailMarketingState, src.EmailOptInLevel}, {"sms", t.SmsMarketingState, src.SmsMarketingState, src.SmsOptInLevel},
		{"whatsapp", t.WhatsappMarketingState, src.WhatsappMarketingState, "single_opt_in"}} {
		if ch.sState == "subscribed" && ch.tState != "subscribed" && ch.tState != "unsubscribed" {
			c := &ConsentInput{State: "subscribed", OptInLevel: ch.sLevel}
			ci := CustomerInput{Source: "merge"}
			switch ch.channel {
			case "email":
				ci.EmailMarketing = c
			case "sms":
				ci.SMSMarketing = c
			default:
				ci.WhatsAppMarketing = c
			}
			if err := s.applyConsents(ctx, tx, q, t.ID, ci); err != nil {
				return err
			}
		}
	}
	// Order stats (orders themselves are re-pointed by module 13).
	if src.OrdersCount > 0 || src.TotalSpent != 0 {
		if err := q.AddOrderStats(ctx, customersdb.AddOrderStatsParams{ID: t.ID, OrdersCount: src.OrdersCount, TotalSpent: src.TotalSpent,
			FirstOrderAt: deref(src.FirstOrderAt, t.FirstOrderAt), LastOrderAt: deref(src.LastOrderAt, t.LastOrderAt)}); err != nil {
			return err
		}
	}
	if err := q.MoveEvents(ctx, customersdb.MoveEventsParams{FromID: src.ID, ToID: t.ID}); err != nil {
		return err
	}
	// Sign-in: the source's sessions end; its password and social logins
	// move when the target has none.
	if err := s.revokeSessions(ctx, tx, q, src.ID); err != nil {
		return err
	}
	for _, st := range []struct {
		sql  string
		args []any
	}{
		{`UPDATE customer_credentials SET customer_id = $1 WHERE customer_id = $2
			AND NOT EXISTS (SELECT 1 FROM customer_credentials WHERE customer_id = $1)`, []any{t.ID, src.ID}},
		{`DELETE FROM customer_credentials WHERE customer_id = $1`, []any{src.ID}},
		{`UPDATE customer_identities SET customer_id = $1 WHERE customer_id = $2`, []any{t.ID, src.ID}},
		{`UPDATE customer_tokens SET used_at = now() WHERE customer_id = $1 AND used_at IS NULL`, []any{src.ID}},
		{`UPDATE privacy_requests SET customer_id = $1 WHERE customer_id = $2 AND status IN ('pending', 'processing')`, []any{t.ID, src.ID}},
	} {
		if _, err := tx.Exec(ctx, st.sql, st.args...); err != nil {
			return err
		}
	}
	if s.catalog != nil {
		var prefer []string
		for k, v := range in.Keep {
			if name, ok := strings.CutPrefix(k, "metafield:"); ok && v == "source" {
				prefer = append(prefer, name)
			}
		}
		if prefer == nil {
			prefer = []string{}
		}
		if err := s.catalog.MoveOwnerMetafields(ctx, tx, "customer", src.ID, t.ID, prefer); err != nil {
			return err
		}
	}
	return nil
}

func deref[T any](p, fallback *T) T {
	if p != nil {
		return *p
	}
	if fallback != nil {
		return *fallback
	}
	var zero T
	return zero
}
