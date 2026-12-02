// Package combined is combined listings (specs-v2/64): separate products,
// each with its own title, photos, description and URL (an abaya in black,
// one in navy), shown as one family. The parent product names the combined
// option (Color) and lists its children with their value and swatch; the
// storefront switches between them. The parent itself is never sold.
package combined

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sooquna/sooquna/internal/audit"
	"github.com/sooquna/sooquna/internal/authz"
	"github.com/sooquna/sooquna/internal/outbox"
	"github.com/sooquna/sooquna/internal/platform/db"
	"github.com/sooquna/sooquna/internal/platform/errs"
	"github.com/sooquna/sooquna/internal/platform/httpx"
	"github.com/sooquna/sooquna/internal/tenancy"
)

const maxChildren = 100

type Service struct {
	tdb    *db.TenantDB
	events outbox.Emitter
	log    *slog.Logger
}

func NewService(tdb *db.TenantDB, events outbox.Emitter, log *slog.Logger) *Service {
	return &Service{tdb: tdb, events: events, log: log}
}

func (s *Service) inStore(ctx context.Context, fn func(tx db.TenantTx) error) error {
	sc, _ := tenancy.FromContext(ctx)
	return s.tdb.WithStore(ctx, sc.ID, fn)
}

type Child struct {
	ProductID     uuid.UUID  `json:"product_id"`
	Title         string     `json:"title"`
	Handle        string     `json:"handle"`
	Status        string     `json:"status"`
	OptionValue   string     `json:"option_value"`
	SwatchColor   *string    `json:"swatch_color"`
	SwatchAssetID *uuid.UUID `json:"swatch_asset_id"`
	Position      int        `json:"position"`
}

// Listing is a family as seen from one of its products.
type Listing struct {
	Role            string    `json:"role"` // parent | child | "" (not in a family)
	ParentProductID uuid.UUID `json:"parent_product_id"`
	ParentTitle     string    `json:"parent_title"`
	OptionName      string    `json:"option_name"`
	Children        []Child   `json:"children"`
	Version         int       `json:"version"`
}

var (
	ErrNotFound = errs.NotFound("product_not_found", "Product not found.")
	reHex       = regexp.MustCompile(`^#[0-9a-fA-F]{6}$`)
)

func fieldErr(field, msg string) error {
	return errs.Invalid("invalid_combined_listing", msg, errs.FieldError{Field: field, Code: "invalid", Message: msg})
}

func listingIn(ctx context.Context, tx db.TenantTx, productID uuid.UUID) (Listing, error) {
	out := Listing{Children: []Child{}}
	var role *string
	if err := tx.QueryRow(ctx, `SELECT combined_listing_role FROM products WHERE id = $1 AND deleted_at IS NULL`, productID).Scan(&role); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return out, ErrNotFound
		}
		return out, err
	}
	parent := productID
	if role != nil && *role == "child" {
		if err := tx.QueryRow(ctx, `SELECT parent_product_id FROM combined_listing_children WHERE child_product_id = $1`, productID).Scan(&parent); err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return out, nil
			}
			return out, err
		}
	}
	err := tx.QueryRow(ctx, `SELECT l.option_name, l.version, p.title FROM combined_listings l JOIN products p ON p.store_id = l.store_id AND p.id = l.parent_product_id
		WHERE l.parent_product_id = $1`, parent).Scan(&out.OptionName, &out.Version, &out.ParentTitle)
	if errors.Is(err, pgx.ErrNoRows) {
		return out, nil
	}
	if err != nil {
		return out, err
	}
	out.ParentProductID = parent
	out.Role = "parent"
	if parent != productID {
		out.Role = "child"
	}
	rows, err := tx.Query(ctx, `SELECT c.child_product_id, p.title, p.handle, p.status::text, c.option_value, c.swatch_color, c.swatch_asset_id, c.position
		FROM combined_listing_children c JOIN products p ON p.store_id = c.store_id AND p.id = c.child_product_id
		WHERE c.parent_product_id = $1 AND p.deleted_at IS NULL ORDER BY c.position, c.option_value`, parent)
	if err != nil {
		return out, err
	}
	out.Children, err = pgx.CollectRows(rows, func(r pgx.CollectableRow) (Child, error) {
		var c Child
		return c, r.Scan(&c.ProductID, &c.Title, &c.Handle, &c.Status, &c.OptionValue, &c.SwatchColor, &c.SwatchAssetID, &c.Position)
	})
	if out.Children == nil {
		out.Children = []Child{}
	}
	return out, err
}

// Get returns the family of a product (as its parent or one of its children).
func (s *Service) Get(ctx context.Context, productID uuid.UUID) (Listing, error) {
	if err := authz.Require(ctx, authz.ProductsView); err != nil {
		return Listing{}, err
	}
	var out Listing
	err := s.inStore(ctx, func(tx db.TenantTx) error {
		var err error
		out, err = listingIn(ctx, tx, productID)
		return err
	})
	return out, err
}

type ChildInput struct {
	ProductID     uuid.UUID  `json:"product_id"`
	OptionValue   string     `json:"option_value"`
	SwatchColor   *string    `json:"swatch_color"`
	SwatchAssetID *uuid.UUID `json:"swatch_asset_id"`
}

type Input struct {
	OptionName string       `json:"option_name"`
	Children   []ChildInput `json:"children"`
	Version    int          `json:"version"`
}

// Save makes (or changes) the family whose parent is parentID.
func (s *Service) Save(ctx context.Context, parentID uuid.UUID, in Input) (Listing, error) {
	if err := authz.Require(ctx, authz.ProductsEdit); err != nil {
		return Listing{}, err
	}
	in.OptionName = strings.TrimSpace(in.OptionName)
	if in.OptionName == "" || utf8.RuneCountInString(in.OptionName) > 60 {
		return Listing{}, fieldErr("option_name", "Name the option that tells the products apart, like Color.")
	}
	if len(in.Children) == 0 || len(in.Children) > maxChildren {
		return Listing{}, fieldErr("children", fmt.Sprintf("Add 1 to %d products to the family.", maxChildren))
	}
	seenP, seenV := map[uuid.UUID]bool{}, map[string]bool{}
	for i := range in.Children {
		c := &in.Children[i]
		f := fmt.Sprintf("children.%d.", i)
		c.OptionValue = strings.TrimSpace(c.OptionValue)
		if c.ProductID == parentID {
			return Listing{}, fieldErr(f+"product_id", "The family's own product can't be one of its children.")
		}
		if seenP[c.ProductID] {
			return Listing{}, fieldErr(f+"product_id", "A product is in the list twice.")
		}
		seenP[c.ProductID] = true
		if c.OptionValue == "" || utf8.RuneCountInString(c.OptionValue) > 100 {
			return Listing{}, fieldErr(f+"option_value", "Give each product its "+in.OptionName+" (100 characters at most).")
		}
		if seenV[strings.ToLower(c.OptionValue)] {
			return Listing{}, fieldErr(f+"option_value", "Each product needs a different "+in.OptionName+".")
		}
		seenV[strings.ToLower(c.OptionValue)] = true
		if c.SwatchColor != nil && *c.SwatchColor == "" {
			c.SwatchColor = nil
		}
		if c.SwatchColor != nil && !reHex.MatchString(*c.SwatchColor) {
			return Listing{}, fieldErr(f+"swatch_color", "Give the swatch colour as #rrggbb.")
		}
	}
	var out Listing
	err := s.inStore(ctx, func(tx db.TenantTx) error {
		var role *string
		var kind string
		if err := tx.QueryRow(ctx, `SELECT combined_listing_role, kind FROM products WHERE id = $1 AND deleted_at IS NULL FOR UPDATE`, parentID).
			Scan(&role, &kind); err != nil {
			if errors.Is(err, pgx.ErrNoRows) {
				return ErrNotFound
			}
			return err
		}
		if role != nil && *role == "child" {
			return fieldErr("parent", "This product is already in another family; it can't lead one.")
		}
		if kind != "standard" {
			return fieldErr("parent", "A bundle can't lead a family.")
		}
		var version int
		err := tx.QueryRow(ctx, `SELECT version FROM combined_listings WHERE parent_product_id = $1 FOR UPDATE`, parentID).Scan(&version)
		exists := err == nil
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return err
		}
		if exists && version != in.Version {
			return errs.Conflict("version_conflict", "This family was changed by someone else. Reload to see their changes.")
		}
		ids := make([]uuid.UUID, 0, len(in.Children))
		for _, c := range in.Children {
			ids = append(ids, c.ProductID)
		}
		rows, err := tx.Query(ctx, `SELECT p.id, p.combined_listing_role, coalesce(c.parent_product_id, '00000000-0000-0000-0000-000000000000'), p.options, p.kind
			FROM products p LEFT JOIN combined_listing_children c ON c.store_id = p.store_id AND c.child_product_id = p.id
			WHERE p.id = ANY($1) AND p.deleted_at IS NULL FOR UPDATE OF p`, ids)
		if err != nil {
			return err
		}
		type prod struct {
			role    *string
			parent  uuid.UUID
			options []byte
			kind    string
		}
		found := map[uuid.UUID]prod{}
		for rows.Next() {
			var id uuid.UUID
			var p prod
			if err := rows.Scan(&id, &p.role, &p.parent, &p.options, &p.kind); err != nil {
				rows.Close()
				return err
			}
			found[id] = p
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return err
		}
		for i, c := range in.Children {
			f := fmt.Sprintf("children.%d.product_id", i)
			p, ok := found[c.ProductID]
			if !ok {
				return fieldErr(f, "A product in the list no longer exists.")
			}
			if p.role != nil && *p.role == "parent" {
				return fieldErr(f, "A product that leads its own family can't join another.")
			}
			if p.parent != uuid.Nil && p.parent != parentID {
				return fieldErr(f, "A product is already in another family. Remove it there first.")
			}
			if p.kind != "standard" {
				return fieldErr(f, "Bundles can't join a family.")
			}
			if hasOption(p.options, in.OptionName) {
				return fieldErr(f, "A product has its own "+in.OptionName+" option. The family's option must be one the products don't have.")
			}
		}
		// The previous children that leave the family.
		var removed []uuid.UUID
		if exists {
			rows, err := tx.Query(ctx, `SELECT child_product_id FROM combined_listing_children WHERE parent_product_id = $1 AND NOT (child_product_id = ANY($2))`,
				parentID, ids)
			if err != nil {
				return err
			}
			if removed, err = pgx.CollectRows(rows, pgx.RowTo[uuid.UUID]); err != nil {
				return err
			}
		}
		if _, err := tx.Exec(ctx, `INSERT INTO combined_listings (store_id, parent_product_id, option_name) VALUES ($1, $2, $3)
			ON CONFLICT (store_id, parent_product_id) DO UPDATE SET option_name = $3, version = combined_listings.version + 1`,
			tx.StoreID(), parentID, in.OptionName); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `DELETE FROM combined_listing_children WHERE parent_product_id = $1`, parentID); err != nil {
			return err
		}
		for i, c := range in.Children {
			if _, err := tx.Exec(ctx, `INSERT INTO combined_listing_children (store_id, parent_product_id, child_product_id, option_value, swatch_color,
				swatch_asset_id, position) VALUES ($1, $2, $3, $4, $5, $6, $7)`, tx.StoreID(), parentID, c.ProductID, c.OptionValue, c.SwatchColor,
				c.SwatchAssetID, i); err != nil {
				return err
			}
		}
		if _, err := tx.Exec(ctx, `UPDATE products SET combined_listing_role = 'parent' WHERE id = $1`, parentID); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `UPDATE products SET combined_listing_role = 'child' WHERE id = ANY($1)`, ids); err != nil {
			return err
		}
		if len(removed) > 0 {
			if _, err := tx.Exec(ctx, `UPDATE products SET combined_listing_role = NULL WHERE id = ANY($1)`, removed); err != nil {
				return err
			}
		}
		if err := s.touch(ctx, tx, append(append([]uuid.UUID{parentID}, ids...), removed...)); err != nil {
			return err
		}
		if err := audit.Write(ctx, tx, audit.Entry{Action: "product.combined_listing_saved", ResourceType: "product", ResourceID: parentID.String(),
			Metadata: map[string]any{"option_name": in.OptionName, "children": len(ids)}}); err != nil {
			return err
		}
		out, err = listingIn(ctx, tx, parentID)
		return err
	})
	return out, err
}

// hasOption: a product's own options include name (products.options is
// [{"name": ...}, ...]).
func hasOption(options []byte, name string) bool {
	var opts []struct {
		Name string `json:"name"`
	}
	_ = json.Unmarshal(options, &opts)
	return slices.ContainsFunc(opts, func(o struct {
		Name string `json:"name"`
	}) bool {
		return strings.EqualFold(strings.TrimSpace(o.Name), name)
	})
}

// touch tells the rest of the platform the products changed (search,
// caches, webhooks).
func (s *Service) touch(ctx context.Context, tx db.TenantTx, ids []uuid.UUID) error {
	for _, id := range ids {
		if err := s.events.Emit(ctx, tx, "product.updated", outbox.Resource{Type: "product", ID: id.String()}, nil); err != nil {
			return err
		}
	}
	return nil
}

// Delete breaks a family up: every product becomes a standalone product.
func (s *Service) Delete(ctx context.Context, parentID uuid.UUID) error {
	if err := authz.Require(ctx, authz.ProductsEdit); err != nil {
		return err
	}
	return s.inStore(ctx, func(tx db.TenantTx) error {
		rows, err := tx.Query(ctx, `SELECT child_product_id FROM combined_listing_children WHERE parent_product_id = $1`, parentID)
		if err != nil {
			return err
		}
		ids, err := pgx.CollectRows(rows, pgx.RowTo[uuid.UUID])
		if err != nil {
			return err
		}
		tag, err := tx.Exec(ctx, `DELETE FROM combined_listings WHERE parent_product_id = $1`, parentID)
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 {
			return errs.NotFound("combined_listing_not_found", "This product doesn't lead a family.")
		}
		all := append([]uuid.UUID{parentID}, ids...)
		if _, err := tx.Exec(ctx, `UPDATE products SET combined_listing_role = NULL WHERE id = ANY($1)`, all); err != nil {
			return err
		}
		if err := s.touch(ctx, tx, all); err != nil {
			return err
		}
		return audit.Write(ctx, tx, audit.Entry{Action: "product.combined_listing_deleted", ResourceType: "product", ResourceID: parentID.String()})
	})
}

// Settings: how search shows families.
type Settings struct {
	SearchDisplay string `json:"search_display"` // children | family
}

func (s *Service) Settings(ctx context.Context) (Settings, error) {
	if err := authz.Require(ctx, authz.OnlineContent); err != nil {
		return Settings{}, err
	}
	out := Settings{SearchDisplay: "children"}
	err := s.inStore(ctx, func(tx db.TenantTx) error {
		err := tx.QueryRow(ctx, `SELECT search_display FROM combined_listing_settings`).Scan(&out.SearchDisplay)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		return err
	})
	return out, err
}

func (s *Service) SaveSettings(ctx context.Context, in Settings) (Settings, error) {
	if err := authz.Require(ctx, authz.OnlineContent); err != nil {
		return Settings{}, err
	}
	if !slices.Contains([]string{"children", "family"}, in.SearchDisplay) {
		return Settings{}, fieldErr("search_display", "Show each product, or one card per family.")
	}
	err := s.inStore(ctx, func(tx db.TenantTx) error {
		if _, err := tx.Exec(ctx, `INSERT INTO combined_listing_settings (store_id, search_display) VALUES ($1, $2)
			ON CONFLICT (store_id) DO UPDATE SET search_display = $2`, tx.StoreID(), in.SearchDisplay); err != nil {
			return err
		}
		return audit.Write(ctx, tx, audit.Entry{Action: "search.combined_display_updated", ResourceType: "store", ResourceID: tx.StoreID().String(),
			Metadata: map[string]any{"search_display": in.SearchDisplay}})
	})
	return in, err
}

// SetCollectionDisplay: a collection shows each product, or one card per family.
func (s *Service) SetCollectionDisplay(ctx context.Context, collectionID uuid.UUID, display string) error {
	if err := authz.Require(ctx, authz.ProductsEdit); err != nil {
		return err
	}
	if display != "children" && display != "family" {
		return fieldErr("combined_display", "Show each product, or one card per family.")
	}
	return s.inStore(ctx, func(tx db.TenantTx) error {
		tag, err := tx.Exec(ctx, `UPDATE collections SET combined_display = $2 WHERE id = $1`, collectionID, display)
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 {
			return errs.NotFound("collection_not_found", "Collection not found.")
		}
		if err := s.events.Emit(ctx, tx, "collection.updated", outbox.Resource{Type: "collection", ID: collectionID.String()}, nil); err != nil {
			return err
		}
		return audit.Write(ctx, tx, audit.Entry{Action: "collection.combined_display_updated", ResourceType: "collection", ResourceID: collectionID.String(),
			Metadata: map[string]any{"combined_display": display}})
	})
}

func (s *Service) CollectionDisplay(ctx context.Context, collectionID uuid.UUID) (string, error) {
	if err := authz.Require(ctx, authz.ProductsView); err != nil {
		return "", err
	}
	out := "children"
	err := s.inStore(ctx, func(tx db.TenantTx) error {
		err := tx.QueryRow(ctx, `SELECT combined_display FROM collections WHERE id = $1`, collectionID).Scan(&out)
		if errors.Is(err, pgx.ErrNoRows) {
			return errs.NotFound("collection_not_found", "Collection not found.")
		}
		return err
	})
	return out, err
}

// ---------- routes ----------

func respond(w http.ResponseWriter, r *http.Request, status int, v any, err error) {
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	if v == nil {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	httpx.WriteJSON(w, status, v)
}

func idOf(r *http.Request) (uuid.UUID, error) {
	id, err := uuid.Parse(chi.URLParam(r, "id"))
	if err != nil {
		return id, ErrNotFound
	}
	return id, nil
}

func (s *Service) StoreRoutes(rt *authz.Router) {
	view := authz.Decl{Permission: authz.ProductsView, NoAudit: true, Why: "read-only"}
	edit := authz.Decl{Permission: authz.ProductsEdit}
	rt.Get("/products/{id}/combined-listing", view, func(w http.ResponseWriter, r *http.Request) {
		id, err := idOf(r)
		if err != nil {
			httpx.WriteError(w, r, err)
			return
		}
		out, err := s.Get(r.Context(), id)
		respond(w, r, http.StatusOK, out, err)
	})
	rt.Put("/products/{id}/combined-listing", edit, func(w http.ResponseWriter, r *http.Request) {
		id, err := idOf(r)
		if err != nil {
			httpx.WriteError(w, r, err)
			return
		}
		var in Input
		if err := httpx.DecodeJSON(w, r, &in, 128<<10); err != nil {
			httpx.WriteError(w, r, err)
			return
		}
		out, err := s.Save(r.Context(), id, in)
		respond(w, r, http.StatusOK, out, err)
	})
	rt.Delete("/products/{id}/combined-listing", edit, func(w http.ResponseWriter, r *http.Request) {
		id, err := idOf(r)
		if err != nil {
			httpx.WriteError(w, r, err)
			return
		}
		respond(w, r, 0, nil, s.Delete(r.Context(), id))
	})
	rt.Get("/collections/{id}/combined-display", authz.Decl{Permission: authz.ProductsView, NoAudit: true, Why: "read-only"},
		func(w http.ResponseWriter, r *http.Request) {
			id, err := idOf(r)
			if err != nil {
				httpx.WriteError(w, r, err)
				return
			}
			out, err := s.CollectionDisplay(r.Context(), id)
			respond(w, r, http.StatusOK, map[string]string{"combined_display": out}, err)
		})
	rt.Put("/collections/{id}/combined-display", edit, func(w http.ResponseWriter, r *http.Request) {
		id, err := idOf(r)
		if err != nil {
			httpx.WriteError(w, r, err)
			return
		}
		var in struct {
			Display string `json:"combined_display"`
		}
		if err := httpx.DecodeJSON(w, r, &in, 1<<10); err != nil {
			httpx.WriteError(w, r, err)
			return
		}
		if err := s.SetCollectionDisplay(r.Context(), id, in.Display); err != nil {
			httpx.WriteError(w, r, err)
			return
		}
		respond(w, r, http.StatusOK, map[string]string{"combined_display": in.Display}, nil)
	})
	rt.Get("/search/combined-display", authz.Decl{Permission: authz.OnlineContent, NoAudit: true, Why: "read-only"},
		func(w http.ResponseWriter, r *http.Request) {
			out, err := s.Settings(r.Context())
			respond(w, r, http.StatusOK, out, err)
		})
	rt.Put("/search/combined-display", authz.Decl{Permission: authz.OnlineContent}, func(w http.ResponseWriter, r *http.Request) {
		var in Settings
		if err := httpx.DecodeJSON(w, r, &in, 1<<10); err != nil {
			httpx.WriteError(w, r, err)
			return
		}
		out, err := s.SaveSettings(r.Context(), in)
		respond(w, r, http.StatusOK, out, err)
	})
}
