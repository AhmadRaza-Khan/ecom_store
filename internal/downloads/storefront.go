package downloads

import (
	"context"
	"errors"
	"net/http"
	"strconv"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sooquna/sooquna/internal/account"
	"github.com/sooquna/sooquna/internal/features"
	"github.com/sooquna/sooquna/internal/notify"
	"github.com/sooquna/sooquna/internal/orders"
	"github.com/sooquna/sooquna/internal/outbox"
	"github.com/sooquna/sooquna/internal/platform/db"
	"github.com/sooquna/sooquna/internal/storelinks"
	"github.com/sooquna/sooquna/internal/tenancy"
)

// StorefrontRoutes: a download, on the store's domain under the order's
// status page.
func (s *Service) StorefrontRoutes(r chi.Router) {
	r.Get("/orders/{token}/downloads/{id}", s.httpDownload)
}

// httpDownload counts the download and sends the buyer to a short-lived
// signed URL of the file. A download that can't be used goes back to the
// order page, which says why.
func (s *Service) httpDownload(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	token := chi.URLParam(r, "token")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Referrer-Policy", "no-referrer")
	id, err := uuid.Parse(chi.URLParam(r, "id"))
	if err != nil || token == "" || len(token) > 200 {
		http.NotFound(w, r)
		return
	}
	back := storelinks.OrderStatusPath(token)
	var url string
	err = s.inStore(ctx, func(tx db.TenantTx) error {
		var asset uuid.UUID
		err := tx.QueryRow(ctx, `UPDATE order_downloads d SET downloads = d.downloads + 1, last_downloaded_at = now()
			FROM orders o, order_lines l
			WHERE d.id = $2 AND o.store_id = d.store_id AND o.id = d.order_id AND o.token = $1
			  AND l.store_id = d.store_id AND l.id = d.order_line_id AND l.refunded_quantity < l.quantity
			  AND o.cancelled_at IS NULL AND o.state <> 'cancelled' AND o.financial_status IN ('paid', 'partially_refunded')
			  AND (d.expires_at IS NULL OR d.expires_at > now())
			  AND (d.max_downloads = 0 OR d.downloads < d.max_downloads)
			RETURNING d.asset_id`, token, id).Scan(&asset)
		if err != nil {
			return err
		}
		url, err = s.media.PrivateURL(ctx, tx, asset, linkTTL)
		return err
	})
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		http.Redirect(w, r, back+"?download=unavailable#downloads", http.StatusSeeOther) //nolint:gosec // a path on this store
		return
	case err != nil:
		s.log.ErrorContext(ctx, "download", "error", err)
		http.Redirect(w, r, back+"?download=error#downloads", http.StatusSeeOther) //nolint:gosec // a path on this store
		return
	}
	http.Redirect(w, r, url, http.StatusFound) //nolint:gosec // our storage's signed URL
}

// panel is the order page's "Downloads" card (account.OrderPanel).
func (s *Service) panel(ctx context.Context, tx db.TenantTx, _ features.Set, o orders.Order, v *account.Viewer) *account.Panel {
	list, err := downloadsOf(ctx, tx, o.ID)
	if err != nil || len(list) == 0 {
		return nil
	}
	type item struct {
		Download
		Href, Left, Until string
	}
	items := make([]item, 0, len(list))
	for _, d := range list {
		it := item{Download: d}
		if d.State == "available" {
			it.Href = storelinks.DownloadPath(v.Token, d.ID)
			if d.MaxDownloads > 0 {
				it.Left = msgs.T(v.Lang, "panel.left", "n", itoa(d.MaxDownloads-d.Downloads))
			}
			if d.ExpiresAt != nil {
				it.Until = msgs.T(v.Lang, "panel.until", "date", d.ExpiresAt.In(storeZone(ctx)).Format("2006-01-02"))
			}
		}
		items = append(items, it)
	}
	notice := ""
	if v.Request != nil {
		switch v.Request.URL.Query().Get("download") {
		case "unavailable":
			notice = "panel.unavailable"
		case "error":
			notice = "panel.error"
		}
	}
	tone := ""
	if notice != "" {
		tone = "warning"
	}
	return &account.Panel{Key: "downloads", Title: msgs.T(v.Lang, "panel.title"), Tone: tone, Order: 20,
		Body: renderHTML("order_panel.html", view{Lang: v.Lang, Data: map[string]any{"Items": items, "Notice": notice}})}
}

// ---------- paid orders ----------

// Subscribe starts downloads' expiry when an order is paid and emails the
// buyer their files (worker).
func (s *Service) Subscribe(bus *outbox.Bus) {
	bus.Subscribe("downloads.order_paid", "order.paid", func(ctx context.Context, tx db.TenantTx, e outbox.Event) error {
		id, err := uuid.Parse(e.Resource.ID)
		if err != nil {
			return nil //nolint:nilerr // not a resource id we handle
		}
		if isSample, err := e.SampleWork(ctx, tx); err != nil || isSample {
			return err // sample data has no outside effects (specs 32)
		}
		if ctx, err = s.forStore(ctx, e.StoreID); err != nil {
			return err
		}
		return s.paid(ctx, tx, id)
	})
}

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

// paid: the order's files open; the buyer gets an email with the link to
// them (once per order).
func (s *Service) paid(ctx context.Context, tx db.TenantTx, orderID uuid.UUID) error {
	if err := activate(ctx, tx, orderID); err != nil {
		return err
	}
	var n int
	var email, name, token, locale string
	err := tx.QueryRow(ctx, `SELECT (SELECT count(*) FROM order_downloads d WHERE d.order_id = o.id), coalesce(o.email::text, ''), o.name, o.token, o.locale
		FROM orders o WHERE o.id = $1 AND o.financial_status IN ('paid', 'partially_refunded')`, orderID).Scan(&n, &email, &name, &token, &locale)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil // not paid
	}
	if err != nil {
		return err
	}
	if n == 0 || email == "" || s.notify == nil {
		return nil // nothing to download, or no email to send to
	}
	return s.notify.Send(ctx, tx, notify.Email{Type: "order_downloads", To: email, Locale: locale, EventID: "order_downloads:" + orderID.String(),
		RelatedType: "order", RelatedID: orderID.String(), Link: s.links(ctx).HostedURL(storelinks.OrderStatusPath(token)) + "#downloads",
		Vars: map[string]string{"order": name}})
}

func itoa(n int) string { return strconv.Itoa(n) }

// storeZone is the store's time zone (dates on the order page).
func storeZone(ctx context.Context) *time.Location {
	if loc, err := time.LoadLocation(current(ctx).Timezone); err == nil && current(ctx).Timezone != "" {
		return loc
	}
	return time.UTC
}
