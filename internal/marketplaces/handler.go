package marketplaces

import (
	"context"
	"encoding/json"
	"net/http"
	"strconv"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	"github.com/sooquna/sooquna/internal/authz"
	"github.com/sooquna/sooquna/internal/platform/db"
	"github.com/sooquna/sooquna/internal/platform/errs"
	"github.com/sooquna/sooquna/internal/platform/httpx"
)

// StoreRoutes: Settings › Sales channels.
func (s *Service) StoreRoutes(rt *authz.Router) {
	m := authz.Decl{Permission: authz.ChannelsManage}
	rt.Get("/channels", m, func(w http.ResponseWriter, r *http.Request) {
		list, err := s.Channels(r.Context())
		reply(w, r, http.StatusOK, map[string]any{"data": list}, err)
	})
	rt.Post("/channels", m, func(w http.ResponseWriter, r *http.Request) {
		var in ConnectInput
		if err := httpx.DecodeJSON(w, r, &in, 64<<10); err != nil {
			httpx.WriteError(w, r, err)
			return
		}
		out, err := s.Connect(r.Context(), in)
		reply(w, r, http.StatusCreated, out, err)
	})
	rt.Post("/channels/amazon/authorize", authz.Decl{Permission: authz.ChannelsManage, NoAudit: true, Why: "issues an authorization link"},
		func(w http.ResponseWriter, r *http.Request) {
			var in struct {
				MarketplaceID string `json:"marketplace_id"`
			}
			if err := httpx.DecodeJSON(w, r, &in, 4<<10); err != nil {
				httpx.WriteError(w, r, err)
				return
			}
			u, err := s.AuthorizeURL(r.Context(), in.MarketplaceID)
			reply(w, r, http.StatusOK, map[string]string{"url": u}, err)
		})
	rt.Get("/channels/{id}", m, s.withID(func(r *http.Request, id uuid.UUID) (any, error) { return s.Connection(r.Context(), id) }))
	rt.Put("/channels/{id}", m, func(w http.ResponseWriter, r *http.Request) {
		id, err := idOf(r, "id")
		if err != nil {
			httpx.WriteError(w, r, err)
			return
		}
		var in UpdateInput
		if err := httpx.DecodeJSON(w, r, &in, 64<<10); err != nil {
			httpx.WriteError(w, r, err)
			return
		}
		out, err := s.UpdateConnection(r.Context(), id, in)
		reply(w, r, http.StatusOK, out, err)
	})
	rt.Delete("/channels/{id}", m, func(w http.ResponseWriter, r *http.Request) {
		id, err := idOf(r, "id")
		if err != nil {
			httpx.WriteError(w, r, err)
			return
		}
		reply(w, r, 0, nil, s.Disconnect(r.Context(), id))
	})
	rt.Post("/channels/{id}/sync", authz.Decl{Permission: authz.ChannelsManage, NoAudit: true, Why: "runs the sync now; its changes are audited as the sync's"},
		s.withID(func(r *http.Request, id uuid.UUID) (any, error) { return s.SyncNow(r.Context(), id) }))
	rt.Get("/channels/{id}/listings", m, s.withID(func(r *http.Request, id uuid.UUID) (any, error) {
		limit, _ := strconv.Atoi(r.URL.Query().Get("limit"))
		list, err := s.Listings(r.Context(), id, ListingFilter{Status: r.URL.Query().Get("status"), Query: r.URL.Query().Get("query"), Limit: limit})
		return map[string]any{"data": list}, err
	}))
	rt.Post("/channels/{id}/listings", m, s.withID(func(r *http.Request, id uuid.UUID) (any, error) {
		var in PublishInput
		if err := json.NewDecoder(http.MaxBytesReader(nil, r.Body, 256<<10)).Decode(&in); err != nil {
			return nil, errs.Invalid("invalid_json", "The request body isn't valid JSON.")
		}
		return s.Publish(r.Context(), id, in)
	}))
	rt.Post("/channels/{id}/listings/remove", m, s.withID(func(r *http.Request, id uuid.UUID) (any, error) {
		var in struct {
			ProductIDs []uuid.UUID `json:"product_ids"`
		}
		if err := json.NewDecoder(http.MaxBytesReader(nil, r.Body, 256<<10)).Decode(&in); err != nil {
			return nil, errs.Invalid("invalid_json", "The request body isn't valid JSON.")
		}
		n, err := s.Unpublish(r.Context(), id, in.ProductIDs)
		return map[string]int{"removed": n}, err
	}))
	rt.Patch("/channels/{id}/listings/{listing_id}", m, func(w http.ResponseWriter, r *http.Request) {
		id, err := idOf(r, "id")
		if err != nil {
			httpx.WriteError(w, r, err)
			return
		}
		lid, err := idOf(r, "listing_id")
		if err != nil {
			httpx.WriteError(w, r, err)
			return
		}
		var in ListingInput
		if err := httpx.DecodeJSON(w, r, &in, 4<<10); err != nil {
			httpx.WriteError(w, r, err)
			return
		}
		reply(w, r, 0, nil, s.UpdateListing(r.Context(), id, lid, in))
	})
	rt.Get("/channels/{id}/mappings", m, s.withID(func(r *http.Request, id uuid.UUID) (any, error) {
		list, err := s.Mappings(r.Context(), id)
		return map[string]any{"data": list}, err
	}))
	rt.Put("/channels/{id}/mappings", m, func(w http.ResponseWriter, r *http.Request) {
		id, err := idOf(r, "id")
		if err != nil {
			httpx.WriteError(w, r, err)
			return
		}
		var in Mapping
		if err := httpx.DecodeJSON(w, r, &in, 64<<10); err != nil {
			httpx.WriteError(w, r, err)
			return
		}
		reply(w, r, 0, nil, s.SaveMapping(r.Context(), id, in))
	})
	rt.Delete("/channels/{id}/mappings/{taxonomy_id}", m, func(w http.ResponseWriter, r *http.Request) {
		id, err := idOf(r, "id")
		if err != nil {
			httpx.WriteError(w, r, err)
			return
		}
		reply(w, r, 0, nil, s.DeleteMapping(r.Context(), id, chi.URLParam(r, "taxonomy_id")))
	})
	rt.Get("/channels/{id}/product-types", m, s.withID(func(r *http.Request, id uuid.UUID) (any, error) {
		list, err := s.ProductTypes(r.Context(), id, r.URL.Query().Get("q"))
		return map[string]any{"data": list}, err
	}))
	rt.Get("/channels/{id}/product-types/{type}/requirements", m, s.withID(func(r *http.Request, id uuid.UUID) (any, error) {
		list, err := s.Requirements(r.Context(), id, chi.URLParam(r, "type"))
		return map[string]any{"data": list}, err
	}))
	rt.Get("/channels/{id}/issues", m, s.withID(func(r *http.Request, id uuid.UUID) (any, error) {
		list, err := s.Issues(r.Context(), id)
		return map[string]any{"data": list}, err
	}))
	rt.Get("/channels/{id}/orders", m, s.withID(func(r *http.Request, id uuid.UUID) (any, error) {
		list, err := s.ChannelOrders(r.Context(), id)
		return map[string]any{"data": list}, err
	}))
}

// PublicRoutes: the authorization callback Amazon sends the merchant back to.
func (s *Service) PublicRoutes(rt *authz.Router) {
	rt.Get("/channels/amazon/callback", authz.Decl{Public: true, NoAudit: true, Why: "audited in the store when the connection is saved"},
		func(w http.ResponseWriter, r *http.Request) {
			q := r.URL.Query()
			to, err := s.Callback(r.Context(), q.Get("state"), q.Get("spapi_oauth_code"), q.Get("selling_partner_id"))
			if err != nil && to == "" {
				httpx.WriteError(w, r, err)
				return
			}
			http.Redirect(w, r, to, http.StatusSeeOther) //nolint:gosec // our admin URL
		})
}

func idOf(r *http.Request, name string) (uuid.UUID, error) {
	id, err := uuid.Parse(chi.URLParam(r, name))
	if err != nil {
		return id, ErrNotFound
	}
	return id, nil
}

func reply(w http.ResponseWriter, r *http.Request, status int, v any, err error) {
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

func (s *Service) withID(fn func(r *http.Request, id uuid.UUID) (any, error)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		id, err := idOf(r, "id")
		if err != nil {
			httpx.WriteError(w, r, err)
			return
		}
		out, err := fn(r, id)
		reply(w, r, http.StatusOK, out, err)
	}
}

// SyncNow runs the sync and the order import for the store now.
func (s *Service) SyncNow(ctx context.Context, id uuid.UUID) (Connection, error) {
	if _, err := s.Connection(ctx, id); err != nil {
		return Connection{}, err
	}
	storeID := current(ctx).ID
	if err := s.Import(ctx, storeID); err != nil {
		return Connection{}, err
	}
	if err := s.Sync(ctx, storeID); err != nil {
		return Connection{}, err
	}
	return s.Connection(ctx, id)
}

type ChannelOrder struct {
	ExternalOrderID string     `json:"external_order_id"`
	MarketplaceID   string     `json:"marketplace_id"`
	OrderID         *uuid.UUID `json:"order_id"`
	OrderName       *string    `json:"order_name"`
	Status          string     `json:"status"`
	FulfilledBy     string     `json:"fulfilled_by"`
	Currency        string     `json:"currency"`
	Gross           int64      `json:"gross"`
	Fees            *int64     `json:"fees"`
	Error           *string    `json:"error"`
	SyncedAt        time.Time  `json:"synced_at"`
}

// ChannelOrders: the latest marketplace orders and how each came in.
func (s *Service) ChannelOrders(ctx context.Context, id uuid.UUID) ([]ChannelOrder, error) {
	if err := authz.Require(ctx, authz.ChannelsManage); err != nil {
		return nil, err
	}
	out := []ChannelOrder{}
	err := s.inStore(ctx, func(tx db.TenantTx) error {
		rows, err := tx.Query(ctx, `SELECT co.external_order_id, co.marketplace_id, co.order_id, o.name, co.status, co.fulfilled_by, co.currency, co.gross,
			co.fees, co.error, co.synced_at FROM channel_orders co LEFT JOIN orders o ON o.store_id = co.store_id AND o.id = co.order_id
			WHERE co.connection_id = $1 ORDER BY co.status = 'error' DESC, co.synced_at DESC LIMIT 100`, id)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var o ChannelOrder
			if err := rows.Scan(&o.ExternalOrderID, &o.MarketplaceID, &o.OrderID, &o.OrderName, &o.Status, &o.FulfilledBy, &o.Currency, &o.Gross, &o.Fees,
				&o.Error, &o.SyncedAt); err != nil {
				return err
			}
			out = append(out, o)
		}
		return rows.Err()
	})
	return out, err
}
