package customers

import (
	"context"
	"encoding/json"
	"errors"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/ecom-platform/ecom/internal/audit"
	"github.com/ecom-platform/ecom/internal/authz"
	"github.com/ecom-platform/ecom/internal/customers/customersdb"
	"github.com/ecom-platform/ecom/internal/customers/segmentql"
	"github.com/ecom-platform/ecom/internal/platform/cache"
	"github.com/ecom-platform/ecom/internal/platform/db"
	"github.com/ecom-platform/ecom/internal/platform/errs"
	"github.com/ecom-platform/ecom/internal/platform/ids"
	"github.com/ecom-platform/ecom/internal/store"
	"github.com/ecom-platform/ecom/internal/store/storedb"
)

var ErrSegmentNotFound = errs.NotFound("segment_not_found", "Segment not found.")

// DefaultSegments are seeded for every store (specs 10 §2).
var DefaultSegments = []struct{ Key, Name, Query string }{
	{"new", "New customers", "number_of_orders = 1"},
	{"returning", "Returning customers", "number_of_orders >= 2"},
	{"vip", "VIP (top 10% spend)", "amount_spent_percentile >= 90"},
	{"at_risk", "At risk", "number_of_orders >= 1 AND last_order_date < -90d"},
	{"email_subscribers", "Email subscribers", "email_subscription_status = 'SUBSCRIBED'"},
	{"abandoned_checkouts", "Abandoned checkouts (30 days)", "abandoned_checkout_date > -30d"},
}

// staleCount: list views refresh counts older than this inline.
const staleCount = time.Hour

type Segment struct {
	ID             uuid.UUID  `json:"id"`
	Name           string     `json:"name"`
	Query          string     `json:"query"`
	DefaultKey     *string    `json:"default_key"`
	Count          *int       `json:"count"`
	CountedAt      *time.Time `json:"counted_at"`
	MaterializedAt *time.Time `json:"materialized_at"`
	CreatedAt      time.Time  `json:"created_at"`
	UpdatedAt      time.Time  `json:"updated_at"`
	Version        int32      `json:"version"`
}

type SegmentInput struct {
	Name    string `json:"name"`
	Query   string `json:"query"`
	Version int32  `json:"version"`
}

func segmentView(g customersdb.Segment) Segment {
	out := Segment{ID: g.ID, Name: g.Name, Query: g.Query, DefaultKey: g.DefaultKey, CountedAt: g.LastComputedAt,
		MaterializedAt: g.MaterializedAt, CreatedAt: g.CreatedAt, UpdatedAt: g.UpdatedAt, Version: g.Version}
	if g.LastCount != nil {
		n := int(*g.LastCount)
		out.Count = &n
	}
	return out
}

func (s *Service) env(ctx context.Context) segmentql.Env {
	sc := current(ctx)
	loc, err := time.LoadLocation(sc.Timezone)
	if err != nil {
		loc = time.UTC
	}
	env := segmentql.Env{Currency: sc.Currency, Location: loc, Now: time.Now()}
	if s.pool != nil {
		env.SpendAtPercentile = func(p float64) (*int64, error) { return s.spendAtPercentile(ctx, sc.ID, p) }
	}
	return env
}

// spendAtPercentile is percentile_disc(p) of spend among paying customers,
// read from the spend index (no sort) and cached for 10 minutes: VIP-style
// segments then compile to a plain range scan.
func (s *Service) spendAtPercentile(ctx context.Context, storeID uuid.UUID, p float64) (*int64, error) {
	key := cache.ForStore(storeID).Key("spendpct", strconv.FormatFloat(p, 'f', 4, 64))
	if v, err := s.rc.Get(ctx, key).Int64(); err == nil {
		return &v, nil
	}
	var v *int64
	err := s.pool.QueryRow(ctx, `SELECT total_spent FROM customers
		WHERE store_id = $1 AND deleted_at IS NULL AND total_spent > 0
		ORDER BY total_spent
		LIMIT 1 OFFSET (SELECT greatest(ceil(count(*) * $2::float8)::bigint - 1, 0)
		                FROM customers WHERE store_id = $1 AND deleted_at IS NULL AND total_spent > 0)`, storeID, p).Scan(&v)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return nil, err
	}
	// "Nobody has spent" is not cached: the first order must count at once.
	if v != nil {
		if err := s.rc.Set(ctx, key, *v, 10*time.Minute).Err(); err != nil {
			s.log.WarnContext(ctx, "cache spend percentile", "error", err)
		}
	}
	return v, nil
}

// compileQuery parses and compiles a query; errors keep their position.
func (s *Service) compileQuery(ctx context.Context, query string, args []any) (*segmentql.Node, string, []any, error) {
	n, err := segmentql.Parse(query)
	if err != nil {
		return nil, "", nil, queryErr(err)
	}
	sql, a, err := segmentql.Compile(n, s.env(ctx), args)
	if err != nil {
		return nil, "", nil, queryErr(err)
	}
	return n, sql, a, nil
}

func queryErr(err error) error {
	var qe *segmentql.Error
	if errors.As(err, &qe) {
		return errs.Invalid("invalid_query", qe.Msg, errs.FieldError{Field: "query", Code: "invalid", Message: qe.Msg})
	}
	return err
}

// segmentCondition compiles a stored segment for the customers filter.
func (s *Service) segmentCondition(ctx context.Context, tx db.TenantTx, id uuid.UUID, args []any) (string, []any, error) {
	g, err := customersdb.New(tx).GetSegment(ctx, id)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", nil, ErrSegmentNotFound
	}
	if err != nil {
		return "", nil, err
	}
	if err := noJIT(ctx, tx); err != nil {
		return "", nil, err
	}
	_, sql, a, err := s.compileQuery(ctx, g.Query, args)
	return sql, a, err
}

// noJIT: segment scans are short; JIT compilation (~350ms) would cost more
// than it saves on every count and sample.
func noJIT(ctx context.Context, tx db.TenantTx) error {
	_, err := tx.Exec(ctx, "SET LOCAL jit = off")
	return err
}

func (s *Service) countQuery(ctx context.Context, tx db.TenantTx, sql string, args []any) (int64, error) {
	if err := noJIT(ctx, tx); err != nil {
		return 0, err
	}
	var n int64
	err := tx.QueryRow(ctx, "SELECT count(*) FROM customers c WHERE c.deleted_at IS NULL AND ("+sql+")", args...).Scan(&n)
	return n, err
}

// Segments lists segments, refreshing stale counts.
func (s *Service) Segments(ctx context.Context) ([]Segment, error) {
	if err := authz.Require(ctx, authz.CustomersView); err != nil {
		return nil, err
	}
	out := []Segment{}
	err := s.inStore(ctx, func(tx db.TenantTx, q *customersdb.Queries) error {
		list, err := q.ListSegments(ctx)
		if err != nil {
			return err
		}
		for _, g := range list {
			if g.LastComputedAt == nil || time.Since(*g.LastComputedAt) > staleCount {
				if n, err := s.refreshCount(ctx, tx, q, g); err == nil {
					g.LastCount, g.LastComputedAt = &n, ptr(time.Now())
				}
			}
			out = append(out, segmentView(g))
		}
		return nil
	})
	return out, err
}

func ptr[T any](v T) *T { return &v }

func (s *Service) refreshCount(ctx context.Context, tx db.TenantTx, q *customersdb.Queries, g customersdb.Segment) (int32, error) {
	node, sql, args, err := s.compileQuery(ctx, g.Query, nil)
	if err != nil {
		return 0, err
	}
	if g.Ast == nil {
		raw, _ := json.Marshal(node)
		if err := q.SetSegmentAST(ctx, customersdb.SetSegmentASTParams{ID: g.ID, Ast: raw}); err != nil {
			return 0, err
		}
	}
	n, err := s.countQuery(ctx, tx, sql, args)
	if err != nil {
		return 0, err
	}
	c := int32(min(n, 1<<31-1)) //nolint:gosec // clamped
	return c, q.SetSegmentCount(ctx, customersdb.SetSegmentCountParams{ID: g.ID, LastCount: &c})
}

// GetSegment returns a segment with a fresh count.
func (s *Service) GetSegment(ctx context.Context, id uuid.UUID) (Segment, error) {
	if err := authz.Require(ctx, authz.CustomersView); err != nil {
		return Segment{}, err
	}
	var out Segment
	err := s.inStore(ctx, func(tx db.TenantTx, q *customersdb.Queries) error {
		g, err := q.GetSegment(ctx, id)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrSegmentNotFound
		}
		if err != nil {
			return err
		}
		if n, err := s.refreshCount(ctx, tx, q, g); err == nil {
			g.LastCount, g.LastComputedAt = &n, ptr(time.Now())
		}
		out = segmentView(g)
		return nil
	})
	return out, err
}

func validSegment(in *SegmentInput) error {
	in.Name = clean(in.Name, 255)
	in.Query = strings.TrimSpace(in.Query)
	if in.Name == "" {
		return fieldErr("name", "required", "Name the segment.")
	}
	return nil
}

func segmentNameErr(err error) error {
	if isUnique(err, "segments_store_id_name_key") {
		return fieldErr("name", "taken", "Another segment has this name.")
	}
	return err
}

func (s *Service) CreateSegment(ctx context.Context, in SegmentInput) (Segment, error) {
	if err := authz.Require(ctx, authz.CustomersEdit); err != nil {
		return Segment{}, err
	}
	if err := validSegment(&in); err != nil {
		return Segment{}, err
	}
	node, _, _, err := s.compileQuery(ctx, in.Query, nil)
	if err != nil {
		return Segment{}, err
	}
	raw, _ := json.Marshal(node)
	var id uuid.UUID
	err = s.inStore(ctx, func(tx db.TenantTx, q *customersdb.Queries) error {
		g, err := q.InsertSegment(ctx, customersdb.InsertSegmentParams{StoreID: tx.StoreID(), ID: ids.New(), Name: in.Name,
			Query: segmentql.Format(node), Ast: raw})
		if errors.Is(err, pgx.ErrNoRows) { // ON CONFLICT DO NOTHING: the name exists
			return fieldErr("name", "taken", "Another segment has this name.")
		}
		if err != nil {
			return segmentNameErr(err)
		}
		id = g.ID
		return audit.Write(ctx, tx, audit.Entry{Action: "segment.created", ResourceType: "segment", ResourceID: g.ID.String(),
			Metadata: map[string]any{"name": g.Name, "query": g.Query}})
	})
	if err != nil {
		return Segment{}, err
	}
	return s.GetSegment(ctx, id)
}

func (s *Service) UpdateSegment(ctx context.Context, id uuid.UUID, in SegmentInput) (Segment, error) {
	if err := authz.Require(ctx, authz.CustomersEdit); err != nil {
		return Segment{}, err
	}
	if err := validSegment(&in); err != nil {
		return Segment{}, err
	}
	node, _, _, err := s.compileQuery(ctx, in.Query, nil)
	if err != nil {
		return Segment{}, err
	}
	raw, _ := json.Marshal(node)
	err = s.inStore(ctx, func(tx db.TenantTx, q *customersdb.Queries) error {
		cur, err := q.GetSegment(ctx, id)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrSegmentNotFound
		}
		if err != nil {
			return err
		}
		if _, err := q.UpdateSegment(ctx, customersdb.UpdateSegmentParams{ID: id, Name: in.Name, Query: segmentql.Format(node), Ast: raw,
			Version: in.Version}); errors.Is(err, pgx.ErrNoRows) {
			return errs.Conflict("version_conflict", "This segment was changed by someone else. Reload to see their changes.")
		} else if err != nil {
			return segmentNameErr(err)
		}
		if err := q.ClearSegmentMembers(ctx, id); err != nil {
			return err
		}
		return audit.Write(ctx, tx, audit.Entry{Action: "segment.updated", ResourceType: "segment", ResourceID: id.String(),
			Metadata: map[string]any{"name": in.Name, "query": segmentql.Format(node), "previous_query": cur.Query}})
	})
	if err != nil {
		return Segment{}, err
	}
	return s.GetSegment(ctx, id)
}

func (s *Service) DeleteSegment(ctx context.Context, id uuid.UUID) error {
	if err := authz.Require(ctx, authz.CustomersEdit); err != nil {
		return err
	}
	return s.inStore(ctx, func(tx db.TenantTx, q *customersdb.Queries) error {
		n, err := q.DeleteSegment(ctx, id)
		if err != nil {
			return err
		}
		if n == 0 {
			return ErrSegmentNotFound
		}
		return audit.Write(ctx, tx, audit.Entry{Action: "segment.deleted", ResourceType: "segment", ResourceID: id.String()})
	})
}

// Preview is the live result of a query being edited.
type Preview struct {
	Valid      bool             `json:"valid"`
	Error      *segmentql.Error `json:"error,omitempty"`
	Normalized string           `json:"normalized,omitempty"`
	Count      int64            `json:"count"`
	Total      int64            `json:"total"`
	Sample     []Customer       `json:"sample"`
	AST        *segmentql.Node  `json:"ast,omitempty"`
}

// PreviewSegment validates a query and returns the count and 10 members.
// An invalid query is a normal result (with the error position), not an error.
func (s *Service) PreviewSegment(ctx context.Context, query string) (Preview, error) {
	if err := authz.Require(ctx, authz.CustomersView); err != nil {
		return Preview{}, err
	}
	out := Preview{Sample: []Customer{}}
	node, err := segmentql.Parse(query)
	if err == nil {
		_, _, err = segmentql.Compile(node, s.env(ctx), nil)
	}
	var qe *segmentql.Error
	if errors.As(err, &qe) {
		out.Error = qe
		return out, nil
	}
	if err != nil {
		return out, err
	}
	out.Valid, out.Normalized, out.AST = true, segmentql.Format(node), node
	err = s.inStore(ctx, func(tx db.TenantTx, q *customersdb.Queries) error {
		_, sql, args, err := s.compileQuery(ctx, query, nil)
		if err != nil {
			return err
		}
		if out.Count, err = s.countQuery(ctx, tx, sql, args); err != nil {
			return err
		}
		if out.Total, err = q.CountCustomers(ctx); err != nil {
			return err
		}
		// Any 10 members: no ORDER BY, so the scan stops at the tenth match
		// instead of sorting a large segment.
		rows, err := tx.Query(ctx, "SELECT c.id FROM customers c WHERE c.deleted_at IS NULL AND ("+sql+") LIMIT 10", args...)
		if err != nil {
			return err
		}
		idList, err := pgx.CollectRows(rows, pgx.RowTo[uuid.UUID])
		if err != nil {
			return err
		}
		for _, id := range idList {
			c, err := q.GetCustomer(ctx, id)
			if err != nil {
				return err
			}
			list, err := s.decorate(ctx, q, []customersdb.Customer{c})
			if err != nil {
				return err
			}
			out.Sample = append(out.Sample, list...)
		}
		return nil
	})
	return out, err
}

// SegmentFields lists what queries can use (segment editor).
func (s *Service) SegmentFields(ctx context.Context) ([]segmentql.FieldInfo, error) {
	if err := authz.Require(ctx, authz.CustomersView); err != nil {
		return nil, err
	}
	return segmentql.Fields(), nil
}

// SegmentMemberIDs returns the members of a segment: the nightly snapshot
// when one exists (large segments), else computed now. Campaigns (27) and
// discount eligibility (16) use it.
func (s *Service) SegmentMemberIDs(ctx context.Context, tx db.TenantTx, id uuid.UUID) ([]uuid.UUID, error) {
	q := customersdb.New(tx)
	g, err := q.GetSegment(ctx, id)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, ErrSegmentNotFound
	}
	if err != nil {
		return nil, err
	}
	if g.MaterializedAt != nil {
		rows, err := tx.Query(ctx, "SELECT customer_id FROM segment_members WHERE segment_id = $1", id)
		if err != nil {
			return nil, err
		}
		return pgx.CollectRows(rows, pgx.RowTo[uuid.UUID])
	}
	return s.matchingIDs(ctx, tx, Filter{SegmentID: &id})
}

// materialize snapshots a segment's members (nightly, large segments).
func (s *Service) materialize(ctx context.Context, tx db.TenantTx, g customersdb.Segment) error {
	q := customersdb.New(tx)
	_, sql, args, err := s.compileQuery(ctx, g.Query, []any{g.ID})
	if err != nil {
		return err
	}
	if err := q.ClearSegmentMembers(ctx, g.ID); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, "INSERT INTO segment_members (store_id, segment_id, customer_id) SELECT c.store_id, $1, c.id FROM customers c WHERE c.deleted_at IS NULL AND ("+sql+")", args...); err != nil {
		return err
	}
	return q.MarkSegmentMaterialized(ctx, g.ID)
}

// ProvisioningStep seeds account settings and default segments for new stores.
func (s *Service) ProvisioningStep() store.Step {
	return store.Step{Name: "customers", Run: func(ctx context.Context, st storedb.Store, _ store.ProvisionParams) error {
		return s.tdb.WithStore(ctx, st.ID, func(tx db.TenantTx) error {
			q := customersdb.New(tx)
			if err := q.EnsureCustomerSettings(ctx, st.ID); err != nil {
				return err
			}
			for _, d := range DefaultSegments {
				node, err := segmentql.Parse(d.Query)
				if err != nil {
					return err
				}
				raw, _ := json.Marshal(node)
				key := d.Key
				if _, err := q.InsertSegment(ctx, customersdb.InsertSegmentParams{StoreID: st.ID, ID: ids.New(), Name: d.Name, Query: d.Query,
					Ast: raw, DefaultKey: &key}); err != nil && !errors.Is(err, pgx.ErrNoRows) {
					return err
				}
			}
			return nil
		})
	}}
}

// InSegments returns which of the segments a customer belongs to now
// (discount eligibility, module 16).
func (s *Service) InSegments(ctx context.Context, tx db.TenantTx, customerID uuid.UUID, segmentIDs []uuid.UUID) ([]uuid.UUID, error) {
	q := customersdb.New(tx)
	var out []uuid.UUID
	for _, id := range segmentIDs {
		g, err := q.GetSegment(ctx, id)
		if errors.Is(err, pgx.ErrNoRows) {
			continue
		}
		if err != nil {
			return nil, err
		}
		_, sql, args, err := s.compileQuery(ctx, g.Query, []any{customerID})
		if err != nil {
			continue // a segment that no longer compiles matches nobody
		}
		var in bool
		if err := tx.QueryRow(ctx, "SELECT EXISTS (SELECT 1 FROM customers c WHERE c.id = $1 AND c.deleted_at IS NULL AND ("+sql+"))", args...).Scan(&in); err != nil {
			return nil, err
		}
		if in {
			out = append(out, id)
		}
	}
	return out, nil
}

// Names returns display names of customers and segments by id (pickers and
// summaries in other modules). PII-masked names fall back to "•••".
func (s *Service) Names(ctx context.Context, tx db.TenantTx, customerIDs, segmentIDs []uuid.UUID) (map[uuid.UUID]string, error) {
	out := map[uuid.UUID]string{}
	if len(customerIDs) > 0 {
		rows, err := tx.Query(ctx, "SELECT id, first_name, last_name, email::text, phone FROM customers WHERE id = ANY($1::uuid[])", customerIDs)
		if err != nil {
			return nil, err
		}
		for rows.Next() {
			var id uuid.UUID
			var first, last string
			var email, ph *string
			if err := rows.Scan(&id, &first, &last, &email, &ph); err != nil {
				rows.Close()
				return nil, err
			}
			name := displayName(first, last, email, ph)
			if joinName(first, last) == "" && !authz.CanSeePII(ctx) {
				name = "•••"
			}
			out[id] = name
		}
		rows.Close()
	}
	if len(segmentIDs) > 0 {
		rows, err := tx.Query(ctx, "SELECT id, name FROM segments WHERE id = ANY($1::uuid[])", segmentIDs)
		if err != nil {
			return nil, err
		}
		for rows.Next() {
			var id uuid.UUID
			var name string
			if err := rows.Scan(&id, &name); err != nil {
				rows.Close()
				return nil, err
			}
			out[id] = name
		}
		rows.Close()
	}
	return out, nil
}
