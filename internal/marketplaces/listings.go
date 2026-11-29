package marketplaces

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sooquna/sooquna/internal/audit"
	"github.com/sooquna/sooquna/internal/authz"
	"github.com/sooquna/sooquna/internal/platform/db"
	"github.com/sooquna/sooquna/internal/platform/errs"
	"github.com/sooquna/sooquna/internal/platform/ids"
	"github.com/sooquna/sooquna/internal/platform/money"
)

// Listings: which variants are offered on which marketplace, and how each
// one stands there.

type Listing struct {
	ID            uuid.UUID  `json:"id"`
	MarketplaceID string     `json:"marketplace_id"`
	VariantID     uuid.UUID  `json:"variant_id"`
	ProductID     uuid.UUID  `json:"product_id"`
	Title         string     `json:"title"`
	SKU           string     `json:"sku"`
	ExternalID    *string    `json:"external_id"`
	Status        string     `json:"status"`
	Errors        []Issue    `json:"errors"`
	Price         string     `json:"price"`          // what's offered (marketplace currency)
	PriceOverride *string    `json:"price_override"` // the listing's own price
	Currency      string     `json:"currency"`
	Quantity      *int       `json:"quantity"` // last pushed
	Syncing       bool       `json:"syncing"`  // a change waits to go out
	LastPushedAt  *time.Time `json:"last_pushed_at"`
}

type ListingFilter struct {
	Status string `json:"status"`
	Query  string `json:"query"`
	Limit  int    `json:"limit"`
}

// Listings lists a connection's listings, problems first.
func (s *Service) Listings(ctx context.Context, connID uuid.UUID, f ListingFilter) ([]Listing, error) {
	if err := authz.Require(ctx, authz.ChannelsManage); err != nil {
		return nil, err
	}
	if f.Limit <= 0 || f.Limit > 500 {
		f.Limit = 200
	}
	out := []Listing{}
	err := s.inStore(ctx, func(tx db.TenantTx) error {
		c, err := s.loadConn(ctx, tx, connID, false)
		if err != nil {
			return err
		}
		rows, err := tx.Query(ctx, `SELECT l.id, l.marketplace_id, l.variant_id, v.product_id,
			p.title || CASE WHEN v.title = 'Default Title' THEN '' ELSE ' — ' || v.title END, l.external_sku, l.external_id, l.status, l.errors,
			l.price_override, l.pushed_price, l.pushed_quantity, l.needs_push OR l.needs_create OR l.removing, l.last_pushed_at
			FROM channel_listings l JOIN variants v ON v.store_id = l.store_id AND v.id = l.variant_id
			JOIN products p ON p.store_id = v.store_id AND p.id = v.product_id
			WHERE l.connection_id = $1 AND ($2 = '' OR l.status = $2)
			  AND ($3 = '' OR p.title ILIKE '%' || $3 || '%' OR l.external_sku ILIKE $3 || '%' OR l.external_id = $3)
			ORDER BY l.status = 'error' DESC, p.title, v.position LIMIT $4`, connID, f.Status, strings.TrimSpace(f.Query), f.Limit)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var l Listing
			var errsRaw []byte
			var override, pushed *int64
			if err := rows.Scan(&l.ID, &l.MarketplaceID, &l.VariantID, &l.ProductID, &l.Title, &l.SKU, &l.ExternalID, &l.Status, &errsRaw,
				&override, &pushed, &l.Quantity, &l.Syncing, &l.LastPushedAt); err != nil {
				return err
			}
			_ = json.Unmarshal(errsRaw, &l.Errors)
			if l.Errors == nil {
				l.Errors = []Issue{}
			}
			for _, m := range c.Marketplaces {
				if m.ID == l.MarketplaceID {
					l.Currency = m.Currency
				}
			}
			if override != nil {
				v := money.Money{Amount: *override, Currency: money.Currency(l.Currency)}.Decimal()
				l.PriceOverride = &v
			}
			if pushed != nil {
				l.Price = money.Money{Amount: *pushed, Currency: money.Currency(l.Currency)}.Decimal()
			}
			out = append(out, l)
		}
		return rows.Err()
	})
	return out, err
}

type PublishInput struct {
	ProductIDs     []uuid.UUID `json:"product_ids"`
	MarketplaceIDs []string    `json:"marketplace_ids"` // empty: all the connection sells on
}

type PublishResult struct {
	Listed  int      `json:"listed"`
	Skipped []string `json:"skipped"` // variants without a SKU, or already listed
}

// Publish lists products' variants. Each needs a SKU (the seller SKU on
// the marketplace). They go out within the next sync.
func (s *Service) Publish(ctx context.Context, connID uuid.UUID, in PublishInput) (PublishResult, error) {
	if err := authz.Require(ctx, authz.ChannelsManage); err != nil {
		return PublishResult{}, err
	}
	if err := s.allowedFor(ctx, connID); err != nil {
		return PublishResult{}, err
	}
	if len(in.ProductIDs) == 0 || len(in.ProductIDs) > 1000 {
		return PublishResult{}, fieldErr("product_ids", "required", "Choose up to 1,000 products.")
	}
	out := PublishResult{Skipped: []string{}}
	err := s.inStore(ctx, func(tx db.TenantTx) error {
		c, err := s.loadConn(ctx, tx, connID, true)
		if err != nil {
			return err
		}
		mkts := c.MarketplaceIDs
		if len(in.MarketplaceIDs) > 0 {
			mkts = nil
			for _, m := range in.MarketplaceIDs {
				if containsStr(c.MarketplaceIDs, m) {
					mkts = append(mkts, m)
				}
			}
		}
		if len(mkts) == 0 {
			return fieldErr("marketplace_ids", "required", "Choose where to sell.")
		}
		rows, err := tx.Query(ctx, `SELECT v.id, v.product_id, p.title || CASE WHEN v.title = 'Default Title' THEN '' ELSE ' — ' || v.title END, v.sku
			FROM variants v JOIN products p ON p.store_id = v.store_id AND p.id = v.product_id
			WHERE v.product_id = ANY($1) AND p.deleted_at IS NULL AND p.status = 'active' AND NOT p.gift_card ORDER BY p.title, v.position`, in.ProductIDs)
		if err != nil {
			return err
		}
		type vrow struct {
			id, product uuid.UUID
			title, sku  string
		}
		list, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (vrow, error) {
			var v vrow
			err := r.Scan(&v.id, &v.product, &v.title, &v.sku)
			return v, err
		})
		if err != nil {
			return err
		}
		published := map[uuid.UUID]bool{}
		catalog := IsCatalog(c.Channel)
		for _, v := range list {
			if catalog { // catalogs key items by variant id: no SKU needed
				v.sku = v.id.String()
			}
			if strings.TrimSpace(v.sku) == "" {
				out.Skipped = append(out.Skipped, v.title+": add a SKU first")
				continue
			}
			for _, m := range mkts {
				tag, err := tx.Exec(ctx, `INSERT INTO channel_listings (store_id, id, connection_id, marketplace_id, variant_id, external_sku)
					VALUES ($1, $2, $3, $4, $5, $6) ON CONFLICT DO NOTHING`, tx.StoreID(), ids.New(), connID, m, v.id, strings.TrimSpace(v.sku))
				if err != nil {
					return err
				}
				if tag.RowsAffected() == 0 {
					// Listed before (or taken off): back on.
					tag, err = tx.Exec(ctx, `UPDATE channel_listings SET status = 'pending', removing = false, needs_create = true, needs_push = true
						WHERE connection_id = $1 AND marketplace_id = $2 AND variant_id = $3 AND status = 'inactive'`, connID, m, v.id)
					if err != nil {
						return err
					}
					if tag.RowsAffected() == 0 {
						out.Skipped = append(out.Skipped, v.title+": already listed (or its SKU is used by another variant)")
						continue
					}
				}
				out.Listed++
			}
			if !published[v.product] {
				published[v.product] = true
				if _, err := tx.Exec(ctx, `INSERT INTO publications (store_id, resource_type, resource_id, channel) VALUES ($1, 'product', $2, $3)
					ON CONFLICT DO NOTHING`, tx.StoreID(), v.product, "marketplace_"+c.Channel); err != nil {
					return err
				}
			}
		}
		return audit.Write(ctx, tx, audit.Entry{Action: "channel.listings_published", ResourceType: "channel_connection", ResourceID: connID.String(),
			Metadata: map[string]any{"products": len(in.ProductIDs), "listings": out.Listed}})
	})
	return out, err
}

func containsStr(list []string, v string) bool {
	for _, x := range list {
		if x == v {
			return true
		}
	}
	return false
}

// Unpublish takes products' listings off the marketplace.
func (s *Service) Unpublish(ctx context.Context, connID uuid.UUID, productIDs []uuid.UUID) (int, error) {
	if err := authz.Require(ctx, authz.ChannelsManage); err != nil {
		return 0, err
	}
	var n int64
	err := s.inStore(ctx, func(tx db.TenantTx) error {
		c, err := s.loadConn(ctx, tx, connID, false)
		if err != nil {
			return err
		}
		tag, err := tx.Exec(ctx, `UPDATE channel_listings l SET removing = true FROM variants v
			WHERE l.connection_id = $1 AND v.store_id = l.store_id AND v.id = l.variant_id AND v.product_id = ANY($2) AND l.status <> 'inactive'`,
			connID, productIDs)
		if err != nil {
			return err
		}
		n = tag.RowsAffected()
		if _, err := tx.Exec(ctx, `DELETE FROM publications WHERE resource_type = 'product' AND resource_id = ANY($1) AND channel = $2`,
			productIDs, "marketplace_"+c.Channel); err != nil {
			return err
		}
		return audit.Write(ctx, tx, audit.Entry{Action: "channel.listings_unpublished", ResourceType: "channel_connection", ResourceID: connID.String(),
			Metadata: map[string]any{"products": len(productIDs)}})
	})
	return int(n), err
}

type ListingInput struct {
	PriceOverride *string `json:"price_override"` // marketplace currency; null clears it
	Retry         bool    `json:"retry"`          // send it again (after fixing its problems)
}

// UpdateListing sets a listing's own price, or sends it again.
func (s *Service) UpdateListing(ctx context.Context, connID, id uuid.UUID, in ListingInput) error {
	if err := authz.Require(ctx, authz.ChannelsManage); err != nil {
		return err
	}
	return s.inStore(ctx, func(tx db.TenantTx) error {
		c, err := s.loadConn(ctx, tx, connID, false)
		if err != nil {
			return err
		}
		var mkt string
		err = tx.QueryRow(ctx, `SELECT marketplace_id FROM channel_listings WHERE id = $1 AND connection_id = $2`, id, connID).Scan(&mkt)
		if errors.Is(err, pgx.ErrNoRows) {
			return errs.NotFound("listing_not_found", "Listing not found.")
		}
		if err != nil {
			return err
		}
		currency := ""
		for _, m := range c.Marketplaces {
			if m.ID == mkt {
				currency = m.Currency
			}
		}
		var override *int64
		if in.PriceOverride != nil && strings.TrimSpace(*in.PriceOverride) != "" {
			m, err := money.Parse(*in.PriceOverride, currency)
			if err != nil || m.Amount <= 0 {
				return fieldErr("price_override", "invalid", "Enter a price in "+currency+".")
			}
			override = &m.Amount
		}
		if _, err := tx.Exec(ctx, `UPDATE channel_listings SET price_override = $2, needs_push = true,
			needs_create = needs_create OR ($3 AND status = 'error'), status = CASE WHEN $3 AND status = 'error' THEN 'pending' ELSE status END
			WHERE id = $1`, id, override, in.Retry); err != nil {
			return err
		}
		return audit.Write(ctx, tx, audit.Entry{Action: "channel.listing_updated", ResourceType: "channel_listing", ResourceID: id.String(),
			Metadata: map[string]any{"retry": in.Retry}})
	})
}

// ---------- categories ----------

type Mapping struct {
	TaxonomyID       string                     `json:"taxonomy_id"`
	ExternalCategory string                     `json:"external_category"` // Amazon product type
	Attributes       map[string]json.RawMessage `json:"attributes"`
}

func (s *Service) Mappings(ctx context.Context, connID uuid.UUID) ([]Mapping, error) {
	if err := authz.Require(ctx, authz.ChannelsManage); err != nil {
		return nil, err
	}
	out := []Mapping{}
	err := s.inStore(ctx, func(tx db.TenantTx) error {
		rows, err := tx.Query(ctx, `SELECT taxonomy_id, external_category, attributes FROM channel_category_mappings WHERE connection_id = $1
			ORDER BY taxonomy_id`, connID)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var m Mapping
			var raw []byte
			if err := rows.Scan(&m.TaxonomyID, &m.ExternalCategory, &raw); err != nil {
				return err
			}
			_ = json.Unmarshal(raw, &m.Attributes)
			out = append(out, m)
		}
		return rows.Err()
	})
	return out, err
}

// SaveMapping maps one of our categories to a product type, with the
// attributes its listings get (product metafields in the
// marketplace.<channel> namespace override them per product).
func (s *Service) SaveMapping(ctx context.Context, connID uuid.UUID, m Mapping) error {
	if err := authz.Require(ctx, authz.ChannelsManage); err != nil {
		return err
	}
	m.TaxonomyID, m.ExternalCategory = strings.TrimSpace(m.TaxonomyID), strings.TrimSpace(m.ExternalCategory)
	if m.TaxonomyID == "" {
		return fieldErr("taxonomy_id", "required", "Choose one of your categories.")
	}
	if m.ExternalCategory == "" || len(m.ExternalCategory) > 200 {
		return fieldErr("external_category", "required", "Choose the marketplace's category.")
	}
	for k, v := range m.Attributes {
		if !json.Valid(v) || len(k) > 100 {
			return fieldErr("attributes."+k, "invalid", "This value isn't valid.")
		}
	}
	raw, _ := json.Marshal(m.Attributes)
	return s.inStore(ctx, func(tx db.TenantTx) error {
		if _, err := s.loadConn(ctx, tx, connID, false); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO channel_category_mappings (store_id, connection_id, taxonomy_id, external_category, attributes)
			VALUES ($1, $2, $3, $4, $5) ON CONFLICT (store_id, connection_id, taxonomy_id) DO UPDATE SET external_category = $4, attributes = $5,
			updated_at = now()`, tx.StoreID(), connID, m.TaxonomyID, m.ExternalCategory, raw); err != nil {
			return err
		}
		if err := audit.Write(ctx, tx, audit.Entry{Action: "channel.category_mapped", ResourceType: "channel_connection", ResourceID: connID.String(),
			Metadata: map[string]any{"taxonomy_id": m.TaxonomyID, "external_category": m.ExternalCategory}}); err != nil {
			return err
		}
		// Listings in that category that failed for want of a category go again.
		_, err := tx.Exec(ctx, `UPDATE channel_listings l SET needs_create = true, status = 'pending' FROM variants v JOIN products p ON p.store_id = v.store_id
			AND p.id = v.product_id WHERE l.connection_id = $1 AND v.store_id = l.store_id AND v.id = l.variant_id AND p.category_id = $2 AND l.status = 'error'`,
			connID, m.TaxonomyID)
		return err
	})
}

func (s *Service) DeleteMapping(ctx context.Context, connID uuid.UUID, taxonomyID string) error {
	if err := authz.Require(ctx, authz.ChannelsManage); err != nil {
		return err
	}
	return s.inStore(ctx, func(tx db.TenantTx) error {
		if _, err := tx.Exec(ctx, `DELETE FROM channel_category_mappings WHERE connection_id = $1 AND taxonomy_id = $2`, connID, taxonomyID); err != nil {
			return err
		}
		return audit.Write(ctx, tx, audit.Entry{Action: "channel.category_unmapped", ResourceType: "channel_connection", ResourceID: connID.String(),
			Metadata: map[string]any{"taxonomy_id": taxonomyID}})
	})
}

// ProductTypes searches the marketplace's categories.
func (s *Service) ProductTypes(ctx context.Context, connID uuid.UUID, keywords string) ([]ProductType, error) {
	conn, c, creds, err := s.remote(ctx, connID)
	if err != nil {
		return nil, err
	}
	list, err := conn.ProductTypes(ctx, creds, c.Settings.Sandbox, c.MarketplaceIDs[0], strings.TrimSpace(keywords))
	if list == nil {
		list = []ProductType{}
	}
	return list, channelErr(err)
}

// Requirements lists what a category asks for.
func (s *Service) Requirements(ctx context.Context, connID uuid.UUID, productType string) ([]Attribute, error) {
	conn, c, creds, err := s.remote(ctx, connID)
	if err != nil {
		return nil, err
	}
	list, err := conn.Requirements(ctx, creds, c.Settings.Sandbox, c.MarketplaceIDs[0], productType)
	if list == nil {
		list = []Attribute{}
	}
	return list, channelErr(err)
}

func (s *Service) remote(ctx context.Context, connID uuid.UUID) (Connector, connRow, Creds, error) {
	if err := authz.Require(ctx, authz.ChannelsManage); err != nil {
		return nil, connRow{}, nil, err
	}
	var c connRow
	var creds Creds
	err := s.inStore(ctx, func(tx db.TenantTx) error {
		var err error
		if c, err = s.loadConn(ctx, tx, connID, false); err != nil {
			return err
		}
		creds, err = s.creds(tx.StoreID(), c)
		return err
	})
	if err != nil {
		return nil, c, nil, err
	}
	return s.connectors[c.Channel], c, creds, nil
}

func channelErr(err error) error {
	var ce *ChannelError
	if errors.As(err, &ce) {
		return errs.Unavailable("channel_error", ce.Message, err)
	}
	return err
}
