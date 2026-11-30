// Package search is storefront and admin search on Meilisearch (specs 25):
// documents and indexing (index.go, docs.go), storefront queries with
// faceted filters (query.go), admin federated search, synonyms, filter
// settings and search-term analytics.
package search

import (
	"context"
	"encoding/json"
	"log/slog"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sooquna/sooquna/internal/audit"
	"github.com/sooquna/sooquna/internal/authz"
	"github.com/sooquna/sooquna/internal/outbox"
	"github.com/sooquna/sooquna/internal/platform/db"
	"github.com/sooquna/sooquna/internal/platform/errs"
	"github.com/sooquna/sooquna/internal/platform/ids"
	"github.com/sooquna/sooquna/internal/platform/jobs"
	"github.com/sooquna/sooquna/internal/platform/meili"
	"github.com/sooquna/sooquna/internal/tenancy"
)

type Config struct {
	MeiliURL       string
	MeiliKey       string
	MeiliPublicURL string // where browsers reach Meilisearch with a tenant token ("" = not exposed)
	IndexPrefix    string // isolates environments and tests sharing an instance
	// Embedder turns on meaning-based ("smart") storefront search for stores
	// that choose it (specs-v2/54 §2d): "" off, "huggingface" a multilingual
	// model run inside Meilisearch.
	Embedder string
}

type Service struct {
	cfg    Config
	m      *meili.Client
	ix     *Indexer
	tdb    *db.TenantDB
	jobs   *jobs.Client
	events outbox.Emitter
	log    *slog.Logger

	keyMu sync.Mutex
	key   *meili.Key

	smart func(ctx context.Context, tx db.TenantTx) bool // the store chose smart search
}

// SetSmartSearch tells the service which stores chose smart search.
func (s *Service) SetSmartSearch(fn func(ctx context.Context, tx db.TenantTx) bool) { s.smart = fn }

// SmartSearchAvailable: the platform has an embedder.
func (s *Service) SmartSearchAvailable() bool { return s.cfg.Embedder != "" }

func (s *Service) smartOn(ctx context.Context, storeID uuid.UUID) bool {
	if s.cfg.Embedder == "" || s.smart == nil || s.tdb == nil {
		return false
	}
	on := false
	_ = s.tdb.WithStore(ctx, storeID, func(tx db.TenantTx) error {
		on = s.smart(ctx, tx)
		return nil
	})
	return on
}

func NewService(cfg Config, tdb *db.TenantDB, jc *jobs.Client, log *slog.Logger) *Service {
	return NewServiceWith(cfg, meili.New(cfg.MeiliURL, cfg.MeiliKey), tdb, jc, log)
}

// NewServiceWith takes an existing client (tests).
func NewServiceWith(cfg Config, m *meili.Client, tdb *db.TenantDB, jc *jobs.Client, log *slog.Logger) *Service {
	ix := &Indexer{m: m, prefix: cfg.IndexPrefix, tdb: tdb, jobs: jc, log: log, embedder: cfg.Embedder}
	return &Service{cfg: cfg, m: m, ix: ix, tdb: tdb, jobs: jc, events: outbox.Emitter{Jobs: jc}, log: log}
}

// SetClient points the service at a Meilisearch instance (tests).
func (s *Service) SetClient(m *meili.Client, prefix string) {
	s.m, s.ix.m, s.ix.prefix, s.cfg.IndexPrefix = m, m, prefix, prefix
	s.key = nil
}

// Enabled: a Meilisearch instance is configured. Without one, the
// storefront falls back to database search.
func (s *Service) Enabled() bool { return s != nil && s.m != nil }

func (s *Service) Indexer() *Indexer { return s.ix }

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

var ErrDisabled = errs.Unavailable("search_unavailable", "Search isn't available right now.", nil)

// ---------- analytics (§2, 26) ----------

// RecordSearch counts a storefront search (one row per term and day).
func RecordSearch(ctx context.Context, tx db.TenantTx, term string, results int) error {
	term = Normalize(term)
	if term == "" || len([]rune(term)) > 200 {
		return nil
	}
	_, err := tx.Exec(ctx, `INSERT INTO search_terms (store_id, day, term, searches, results) VALUES ($1, current_date, $2, 1, $3)
		ON CONFLICT (store_id, day, term) DO UPDATE SET searches = search_terms.searches + 1, results = excluded.results`,
		tx.StoreID(), term, results)
	return err
}

// PopularQueries are past searches (with results) starting like prefix:
// predictive search's query suggestions.
func PopularQueries(ctx context.Context, tx db.TenantTx, prefix string, limit int) ([]string, error) {
	prefix = Normalize(prefix)
	if prefix == "" {
		return []string{}, nil
	}
	like := strings.NewReplacer(`\`, `\\`, "%", `\%`, "_", `\_`).Replace(prefix) + "%"
	rows, err := tx.Query(ctx, `SELECT term FROM search_terms WHERE term LIKE $1 AND term <> $2 AND results > 0 AND day > current_date - 30
		GROUP BY term ORDER BY sum(searches) DESC, term LIMIT $3`, like, prefix, limit)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

// ---------- filter settings (Search & discovery) ----------

// Filters returns the store's storefront filters; stores that never chose
// get Sooquna's defaults (availability, price, type, vendor, and their
// first options).
func (s *Service) Filters(ctx context.Context, tx db.TenantTx) ([]FilterSpec, error) {
	rows, err := tx.Query(ctx, `SELECT id, kind, key, label, position FROM search_filters ORDER BY position, label`)
	if err != nil {
		return nil, err
	}
	list, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (FilterSpec, error) {
		var f FilterSpec
		return f, r.Scan(&f.ID, &f.Kind, &f.Key, &f.Label, &f.Position)
	})
	if err != nil || len(list) > 0 {
		return list, err
	}
	var configured bool
	if err := tx.QueryRow(ctx, `SELECT coalesce((SELECT filters_configured FROM search_settings), false)`).Scan(&configured); err != nil || configured {
		return []FilterSpec{}, err // the merchant removed them all
	}
	return defaultFilters(ctx, tx)
}

func defaultFilters(ctx context.Context, tx db.TenantTx) ([]FilterSpec, error) {
	out := []FilterSpec{{Kind: "availability", Label: "Availability"}, {Kind: "price", Label: "Price"},
		{Kind: "product_type", Label: "Product type"}, {Kind: "vendor", Label: "Brand"}}
	rows, err := tx.Query(ctx, `SELECT o.name FROM product_options o JOIN products p ON p.store_id = o.store_id AND p.id = o.product_id
		WHERE p.deleted_at IS NULL AND o.name <> 'Title' GROUP BY o.name ORDER BY count(*) DESC, o.name LIMIT 3`)
	if err != nil {
		return nil, err
	}
	names, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, err
	}
	for _, n := range names {
		out = append(out, FilterSpec{Kind: "option", Key: n, Label: n})
	}
	for i := range out {
		out[i].Position = i
	}
	return out, nil
}

// FilterChoice is something a filter can be made from.
type FilterChoice struct {
	Kind  string `json:"kind"`
	Key   string `json:"key"`
	Label string `json:"label"`
}

// FilterChoices lists what the merchant can add: the fixed kinds, product
// options in use and simple product metafields.
func (s *Service) FilterChoices(ctx context.Context) ([]FilterChoice, error) {
	if err := authz.Require(ctx, authz.OnlineContent); err != nil {
		return nil, err
	}
	out := []FilterChoice{{"availability", "", "Availability"}, {"price", "", "Price"}, {"product_type", "", "Product type"},
		{"vendor", "", "Vendor"}, {"tag", "", "Tag"}, {"category", "", "Category"}}
	err := s.inStore(ctx, func(tx db.TenantTx) error {
		rows, err := tx.Query(ctx, `SELECT DISTINCT o.name FROM product_options o WHERE o.name <> 'Title' ORDER BY 1 LIMIT 50`)
		if err != nil {
			return err
		}
		names, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			return err
		}
		for _, n := range names {
			out = append(out, FilterChoice{"option", n, n})
		}
		rows, err = tx.Query(ctx, `SELECT DISTINCT namespace || '.' || key FROM metafields WHERE owner_type = 'product'
			AND type IN ('boolean', 'single_line_text_field', 'number_integer', 'number_decimal', 'list.single_line_text_field') ORDER BY 1 LIMIT 50`)
		if err != nil {
			return err
		}
		keys, err := pgx.CollectRows(rows, pgx.RowTo[string])
		for _, k := range keys {
			out = append(out, FilterChoice{"metafield", k, k})
		}
		return err
	})
	return out, err
}

func (s *Service) ListFilters(ctx context.Context) ([]FilterSpec, error) {
	if err := authz.Require(ctx, authz.OnlineContent); err != nil {
		return nil, err
	}
	var out []FilterSpec
	err := s.inStore(ctx, func(tx db.TenantTx) error {
		var err error
		out, err = s.Filters(ctx, tx)
		return err
	})
	return out, err
}

// SaveFilters replaces the store's filters (in the given order).
func (s *Service) SaveFilters(ctx context.Context, in []FilterSpec) ([]FilterSpec, error) {
	if err := authz.Require(ctx, authz.OnlineContent); err != nil {
		return nil, err
	}
	if len(in) > 25 {
		return nil, fieldErr("filters", "too_many", "Use at most 25 filters.")
	}
	seen := map[string]bool{}
	for i, f := range in {
		f.Label = strings.TrimSpace(f.Label)
		f.Key = strings.TrimSpace(f.Key)
		if (FilterSpec{Kind: f.Kind}).attr() == "" {
			return nil, fieldErr("filters", "invalid", "Unknown filter type.")
		}
		if (f.Kind == "option" || f.Kind == "metafield") != (f.Key != "") {
			return nil, fieldErr("filters", "invalid", "Option and metafield filters need a name.")
		}
		if f.Label == "" || len([]rune(f.Label)) > 100 {
			return nil, fieldErr("filters", "label", "Give each filter a label (up to 100 characters).")
		}
		id := f.Kind + "|" + strings.ToLower(f.Key)
		if seen[id] {
			return nil, fieldErr("filters", "duplicate", "Each filter can be added once.")
		}
		seen[id] = true
		in[i] = f
	}
	var out []FilterSpec
	err := s.inStore(ctx, func(tx db.TenantTx) error {
		if _, err := tx.Exec(ctx, `DELETE FROM search_filters`); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO search_settings (store_id, filters_configured) VALUES ($1, true)
			ON CONFLICT (store_id) DO UPDATE SET filters_configured = true, updated_at = now()`, tx.StoreID()); err != nil {
			return err
		}
		for i, f := range in {
			if _, err := tx.Exec(ctx, `INSERT INTO search_filters (store_id, id, kind, key, label, position) VALUES ($1, $2, $3, $4, $5, $6)`,
				tx.StoreID(), ids.New(), f.Kind, f.Key, f.Label, i); err != nil {
				return err
			}
		}
		if err := audit.Write(ctx, tx, audit.Entry{Action: "search.filters_updated", ResourceType: "store", Metadata: map[string]any{"count": len(in)}}); err != nil {
			return err
		}
		if err := s.events.Emit(ctx, tx, "store.search_filters_updated", outbox.Resource{Type: "store", ID: tx.StoreID().String()}, nil); err != nil {
			return err
		}
		var err error
		out, err = s.Filters(ctx, tx)
		return err
	})
	return out, err
}

// ---------- synonyms ----------

type Synonym struct {
	ID    uuid.UUID `json:"id"`
	Terms []string  `json:"terms"`
}

func (s *Service) Synonyms(ctx context.Context) ([]Synonym, error) {
	if err := authz.Require(ctx, authz.OnlineContent); err != nil {
		return nil, err
	}
	out := []Synonym{}
	err := s.inStore(ctx, func(tx db.TenantTx) error {
		rows, err := tx.Query(ctx, `SELECT id, terms FROM search_synonyms ORDER BY created_at`)
		if err != nil {
			return err
		}
		out, err = pgx.CollectRows(rows, func(r pgx.CollectableRow) (Synonym, error) {
			var x Synonym
			return x, r.Scan(&x.ID, &x.Terms)
		})
		return err
	})
	return out, err
}

// SaveSynonym creates (id nil) or replaces a group; empty terms delete it.
// Saving re-expands the store's documents.
func (s *Service) SaveSynonym(ctx context.Context, id *uuid.UUID, terms []string) (*Synonym, error) {
	if err := authz.Require(ctx, authz.OnlineContent); err != nil {
		return nil, err
	}
	var clean []string
	for _, t := range terms {
		t = strings.Join(strings.Fields(t), " ")
		if t != "" && len([]rune(t)) <= 100 && !containsFold(clean, t) {
			clean = append(clean, t)
		}
	}
	if len(clean) == 1 || len(clean) > 20 {
		return nil, fieldErr("terms", "count", "A synonym group has 2 to 20 words.")
	}
	var out *Synonym
	err := s.inStore(ctx, func(tx db.TenantTx) error {
		action := "search.synonym_saved"
		switch {
		case len(clean) == 0 && id != nil:
			action = "search.synonym_deleted"
			if _, err := tx.Exec(ctx, `DELETE FROM search_synonyms WHERE id = $1`, *id); err != nil {
				return err
			}
		case len(clean) == 0:
			return fieldErr("terms", "count", "A synonym group has 2 to 20 words.")
		case id == nil:
			out = &Synonym{ID: ids.New(), Terms: clean}
			if _, err := tx.Exec(ctx, `INSERT INTO search_synonyms (store_id, id, terms) VALUES ($1, $2, $3)`, tx.StoreID(), out.ID, clean); err != nil {
				return err
			}
		default:
			out = &Synonym{ID: *id, Terms: clean}
			tag, err := tx.Exec(ctx, `UPDATE search_synonyms SET terms = $2 WHERE id = $1`, *id, clean)
			if err != nil {
				return err
			}
			if tag.RowsAffected() == 0 {
				return errs.NotFound("synonym_not_found", "Synonym group not found.")
			}
		}
		if err := audit.Write(ctx, tx, audit.Entry{Action: action, ResourceType: "store", Metadata: map[string]any{"terms": clean}}); err != nil {
			return err
		}
		return s.events.Emit(ctx, tx, "search.synonyms_updated", outbox.Resource{Type: "store", ID: tx.StoreID().String()}, nil)
	})
	return out, err
}

func containsFold(xs []string, x string) bool {
	for _, y := range xs {
		if strings.EqualFold(y, x) {
			return true
		}
	}
	return false
}

// Reindex queues a rebuild of the store's documents.
func (s *Service) Reindex(ctx context.Context) error {
	if err := authz.Require(ctx, authz.OnlineContent); err != nil {
		return err
	}
	if !s.Enabled() {
		return ErrDisabled
	}
	return s.inStore(ctx, func(tx db.TenantTx) error {
		if _, err := jobs.InsertForStore(ctx, s.jobs, tx, ReindexArgs{Store: jobs.Store{ID: tx.StoreID()}}, nil); err != nil {
			return err
		}
		return audit.Write(ctx, tx, audit.Entry{Action: "search.reindex_requested", ResourceType: "store"})
	})
}

// ---------- admin search (§6) ----------

type Hit struct {
	Type     string `json:"type"` // product | order | customer
	ID       string `json:"id"`
	Title    string `json:"title"`
	Subtitle string `json:"subtitle"`
	Image    string `json:"image,omitempty"`
}

// Admin is the Cmd+K federated search: products, orders and customers the
// caller may see. Staff without customers.view_pii find customers by name
// and orders by number or name only, and see masked contact details;
// location-limited staff see their locations' orders.
func (s *Service) Admin(ctx context.Context, q string, types []string, limit int) (map[string][]Hit, error) {
	e, ok := authz.FromContext(ctx)
	if !ok {
		return nil, authz.ErrForbidden
	}
	if !s.Enabled() {
		return nil, ErrDisabled
	}
	if limit <= 0 || limit > 20 {
		limit = 6
	}
	want := func(t string) bool { return len(types) == 0 || contains(types, t) }
	store := "store_id = " + meili.Quote(current(ctx).ID.String())
	pii := e.Has(authz.CustomersViewPII)
	norm := Normalize(q)
	var reqs []meili.SearchRequest
	var kinds []string
	if want("product") && e.Has(authz.ProductsView) {
		reqs = append(reqs, meili.SearchRequest{IndexUID: s.ix.idx(IdxAdmProducts), Q: norm, Filter: store, Limit: limit,
			AttributesToRetrieve: []string{"product_id", "title", "status", "vendor", "image"}})
		kinds = append(kinds, "product")
	}
	if want("order") && e.Has(authz.OrdersView) {
		f := store
		if e.LocationIDs != nil && !e.Has(authz.OrdersViewAll) {
			locs := make([]string, len(e.LocationIDs))
			for i, l := range e.LocationIDs {
				locs[i] = meili.Quote(l.String())
			}
			f += " AND location_ids IN [" + strings.Join(locs, ", ") + "]"
		}
		r := meili.SearchRequest{IndexUID: s.ix.idx(IdxOrders), Q: norm, Filter: f, Limit: limit,
			AttributesToRetrieve: []string{"order_id", "name", "customer", "email", "financial_status", "fulfillment_status"}}
		if !pii {
			r.AttributesToSearchOn = []string{"name", "num", "customer"}
		}
		reqs = append(reqs, r)
		kinds = append(kinds, "order")
	}
	if want("customer") && e.Has(authz.CustomersView) {
		r := meili.SearchRequest{IndexUID: s.ix.idx(IdxCustomers), Q: norm, Filter: store, Limit: limit,
			AttributesToRetrieve: []string{"customer_id", "name", "email", "phone", "orders_count"}}
		if !pii {
			r.AttributesToSearchOn = []string{"n"}
		}
		reqs = append(reqs, r)
		kinds = append(kinds, "customer")
	}
	out := map[string][]Hit{}
	if len(reqs) == 0 || strings.TrimSpace(q) == "" {
		return out, nil
	}
	res, err := s.m.MultiSearch(ctx, reqs)
	if err != nil {
		return nil, err
	}
	for i, r := range res {
		hits := []Hit{}
		for _, raw := range r.Hits {
			var d map[string]any
			if json.Unmarshal(raw, &d) != nil {
				continue
			}
			str := func(k string) string { v, _ := d[k].(string); return v }
			switch kinds[i] {
			case "product":
				hits = append(hits, Hit{Type: "product", ID: str("product_id"), Title: str("title"), Subtitle: joinNonEmpty(str("status"), str("vendor"))})
			case "order":
				email := str("email")
				if !pii {
					email = mask(email)
				}
				hits = append(hits, Hit{Type: "order", ID: str("order_id"), Title: str("name"),
					Subtitle: joinNonEmpty(email, str("financial_status"), str("fulfillment_status"))})
			case "customer":
				email, phone := str("email"), str("phone")
				if !pii {
					email, phone = mask(email), mask(phone)
				}
				name := str("name")
				if name == "" {
					name = email
				}
				hits = append(hits, Hit{Type: "customer", ID: str("customer_id"), Title: name, Subtitle: joinNonEmpty(email, phone)})
			}
		}
		out[kinds[i]] = hits
	}
	return out, nil
}

func joinNonEmpty(xs ...string) string {
	var out []string
	for _, x := range xs {
		if x != "" {
			out = append(out, x)
		}
	}
	return strings.Join(out, " · ")
}

// mask keeps the first character and the domain: "a•••@example.com".
func mask(s string) string {
	if s == "" {
		return ""
	}
	r := []rune(s)
	if at := strings.IndexRune(s, '@'); at > 0 {
		return string(r[0]) + "•••" + s[at:]
	}
	if len(r) > 4 {
		return "•••" + string(r[len(r)-2:])
	}
	return "•••"
}

// TenantToken is a short-lived token a browser can query Meilisearch with
// directly: the store filter (and location limits) are signed into it, so
// a crafted filter can't reach other stores (§6, acceptance).
type TenantToken struct {
	Token   string            `json:"token"`
	Host    string            `json:"host"`
	Indexes map[string]string `json:"indexes"`
	Expires time.Time         `json:"expires_at"`
}

func (s *Service) Token(ctx context.Context) (TenantToken, error) {
	e, ok := authz.FromContext(ctx)
	if !ok {
		return TenantToken{}, authz.ErrForbidden
	}
	if !s.Enabled() {
		return TenantToken{}, ErrDisabled
	}
	key, err := s.searchKey(ctx)
	if err != nil {
		return TenantToken{}, err
	}
	store := "store_id = " + meili.Quote(current(ctx).ID.String())
	rules := map[string]any{}
	indexes := map[string]string{}
	if e.Has(authz.ProductsView) {
		rules[s.ix.idx(IdxAdmProducts)] = map[string]any{"filter": store}
		indexes["products"] = s.ix.idx(IdxAdmProducts)
	}
	if e.Has(authz.OrdersView) && e.Has(authz.CustomersViewPII) {
		f := store
		if e.LocationIDs != nil && !e.Has(authz.OrdersViewAll) {
			locs := make([]string, len(e.LocationIDs))
			for i, l := range e.LocationIDs {
				locs[i] = meili.Quote(l.String())
			}
			f += " AND location_ids IN [" + strings.Join(locs, ", ") + "]"
		}
		rules[s.ix.idx(IdxOrders)] = map[string]any{"filter": f}
		indexes["orders"] = s.ix.idx(IdxOrders)
	}
	if e.Has(authz.CustomersView) && e.Has(authz.CustomersViewPII) {
		rules[s.ix.idx(IdxCustomers)] = map[string]any{"filter": store}
		indexes["customers"] = s.ix.idx(IdxCustomers)
	}
	ttl := 15 * time.Minute
	tok, err := meili.TenantToken(key, rules, ttl)
	return TenantToken{Token: tok, Host: s.cfg.MeiliPublicURL, Indexes: indexes, Expires: time.Now().Add(ttl)}, err
}

func (s *Service) searchKey(ctx context.Context) (meili.Key, error) {
	s.keyMu.Lock()
	defer s.keyMu.Unlock()
	if s.key != nil {
		return *s.key, nil
	}
	k, err := s.m.SearchKey(ctx, "sooquna-tenant-tokens", []string{s.ix.idx(IdxAdmProducts), s.ix.idx(IdxOrders), s.ix.idx(IdxCustomers)})
	if err != nil {
		return k, err
	}
	s.key = &k
	return k, nil
}
