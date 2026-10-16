package giftcards

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/jackc/pgx/v5"

	"github.com/sooquna/sooquna/internal/account"
	"github.com/sooquna/sooquna/internal/features"
	"github.com/sooquna/sooquna/internal/orders"
	"github.com/sooquna/sooquna/internal/platform/cache"
	"github.com/sooquna/sooquna/internal/platform/db"
	"github.com/sooquna/sooquna/internal/platform/httpx"
	"github.com/sooquna/sooquna/internal/platform/ratelimit"
)

// StorefrontRoutes mounts the balance check (/gift_cards/check). Codes
// carry ~79 bits, the lookup is by hash, and checks are rate limited per
// visitor and per store, so guessing is not practical.
func (s *Service) StorefrontRoutes(r chi.Router) {
	r.Group(func(r chi.Router) {
		r.Use(account.PageHeaders)
		r.Get("/gift_cards/check", s.httpCheckPage)
		r.Post("/gift_cards/check", s.httpCheck)
	})
}

type checkView struct {
	Code    string
	Error   string
	Found   bool
	Balance string
	Last4   string
	Expires string
	Status  string
}

func (s *Service) httpCheckPage(w http.ResponseWriter, r *http.Request) {
	l := s.account.Lang(r)
	s.account.Shell(w, r, http.StatusOK, msgs.T(l, "check.title"), renderHTML("check.html", view{Lang: l, Data: checkView{}}))
}

func (s *Service) allowed(r *http.Request) bool {
	if s.limiter == nil {
		return true
	}
	ctx := r.Context()
	store := current(ctx).ID.String()
	ip := httpx.ClientIP(r, s.cfg.ClientIPSource).String()
	for _, c := range []struct {
		key   string
		limit ratelimit.Limit
	}{
		{cache.GlobalKey("rl", "gift_check", store, ip), ratelimit.PerMinute(5, 5)},
		{cache.GlobalKey("rl", "gift_check_h", store, ip), ratelimit.Limit{Rate: 30.0 / 3600, Burst: 30}},
		{cache.GlobalKey("rl", "gift_check_store", store), ratelimit.Limit{Rate: 600.0 / 3600, Burst: 100}},
	} {
		if res, err := s.limiter.Allow(ctx, c.key, c.limit); err == nil && !res.Allowed {
			return false
		}
	}
	return true
}

func (s *Service) httpCheck(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	l := s.account.Lang(r)
	_ = r.ParseForm()
	v := checkView{Code: strings.TrimSpace(r.PostForm.Get("code"))}
	show := func(status int) {
		v.Code = ""
		s.account.Shell(w, r, status, msgs.T(l, "check.title"), renderHTML("check.html", view{Lang: l, Data: v}))
	}
	if r.PostForm.Get("website") != "" { // honeypot
		v.Error = "check.not_found"
		show(http.StatusOK)
		return
	}
	if !s.allowed(r) {
		v.Error = "check.too_many"
		show(http.StatusTooManyRequests)
		return
	}
	code := normalize(v.Code)
	if code == "" {
		code = customCode(v.Code)
	}
	if code == "" {
		v.Error = "check.not_found"
		show(http.StatusOK)
		return
	}
	err := s.inStore(ctx, func(tx db.TenantTx) error {
		if !s.on(ctx, tx) {
			return pgx.ErrNoRows
		}
		var c cardState
		err := tx.QueryRow(ctx, `SELECT id, last4, balance, currency, disabled_at IS NOT NULL, expires_on FROM gift_cards WHERE code_hash = $1`,
			hashCode(code)).Scan(&c.ID, &c.Last4, &c.Balance, &c.Currency, &c.Disabled, &c.ExpiresOn)
		if err != nil {
			return err
		}
		v.Found, v.Last4, v.Balance = true, c.Last4, display(c.Balance, c.Currency)
		if c.ExpiresOn != nil {
			v.Expires = c.ExpiresOn.Format("2006-01-02")
		}
		switch {
		case c.Disabled:
			v.Status = "disabled"
		case c.expired(time.Now()):
			v.Status = "expired"
		case c.Balance == 0:
			v.Status = "used"
		default:
			v.Status = "active"
		}
		return nil
	})
	if errors.Is(err, pgx.ErrNoRows) {
		v.Error = "check.not_found"
		show(http.StatusOK)
		return
	}
	if err != nil {
		s.log.ErrorContext(ctx, "gift card check", "error", err)
		v.Error = "check.error"
		show(http.StatusInternalServerError)
		return
	}
	show(http.StatusOK)
}

// orderPanel lists the gift cards an order bought (masked) on its status page.
func (s *Service) orderPanel(ctx context.Context, tx db.TenantTx, set features.Set, o orders.Order, v *account.Viewer) *account.Panel {
	rows, err := tx.Query(ctx, `SELECT last4, initial_value, balance, currency, coalesce(recipient_email::text, ''), sent_at, send_at
		FROM gift_cards WHERE order_id = $1 AND source = 'purchase' ORDER BY created_at`, o.ID)
	if err != nil {
		return nil
	}
	type card struct {
		Last4, Value, Balance, Recipient string
		Sent                             bool
		SendOn                           string
	}
	list, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (card, error) {
		var c card
		var value, balance int64
		var currency string
		var sent, sendAt *time.Time
		err := r.Scan(&c.Last4, &value, &balance, &currency, &c.Recipient, &sent, &sendAt)
		c.Value, c.Balance, c.Sent = display(value, currency), display(balance, currency), sent != nil
		if sendAt != nil && sent == nil {
			c.SendOn = sendAt.Format("2006-01-02")
		}
		return c, err
	})
	if err != nil || len(list) == 0 {
		return nil
	}
	_ = set
	return &account.Panel{Key: "gift_cards", Title: msgs.T(v.Lang, "panel.title"), Body: renderHTML("order_panel.html", view{Lang: v.Lang, Data: list}), Order: 55}
}
