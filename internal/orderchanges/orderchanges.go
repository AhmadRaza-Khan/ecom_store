// Package orderchanges is the buyer's side of self-service order changes
// (specs-v2/60): the "Change or cancel" card on the order status page and
// in the account, and the endpoints behind it. The rules and the changes
// themselves live in orders (selfservice.go); this package decides who may
// act — the signed-in owner, or a guest who confirmed a code sent to the
// order's email or phone — and starts the payment when an edit costs more.
package orderchanges

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"embed"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"html/template"
	"log/slog"
	"math/big"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	"github.com/sooquna/sooquna/internal/account"
	"github.com/sooquna/sooquna/internal/audit"
	"github.com/sooquna/sooquna/internal/checkout"
	"github.com/sooquna/sooquna/internal/customers"
	"github.com/sooquna/sooquna/internal/notify"
	"github.com/sooquna/sooquna/internal/orders"
	"github.com/sooquna/sooquna/internal/payments"
	"github.com/sooquna/sooquna/internal/platform/address"
	"github.com/sooquna/sooquna/internal/platform/cache"
	"github.com/sooquna/sooquna/internal/platform/crypto"
	"github.com/sooquna/sooquna/internal/platform/db"
	"github.com/sooquna/sooquna/internal/platform/errs"
	"github.com/sooquna/sooquna/internal/platform/httpx"
	"github.com/sooquna/sooquna/internal/platform/i18n"
	"github.com/sooquna/sooquna/internal/platform/ids"
	"github.com/sooquna/sooquna/internal/platform/ratelimit"
	"github.com/sooquna/sooquna/internal/tenancy"
)

//go:embed templates/*.html
var templatesFS embed.FS

//go:embed locales/*.json
var localesFS embed.FS

var msgs = i18n.MustLoad(localesFS, "locales")

// GrantCookie holds a guest's verification for one order (30 minutes).
const GrantCookie = "__sooquna_oc"

const (
	codeTTL     = 10 * time.Minute
	grantTTL    = 30 * time.Minute
	maxAttempts = 5
)

type Config struct {
	ClientIPSource httpx.ClientIPSource
}

type Service struct {
	cfg       Config
	tdb       *db.TenantDB
	orders    *orders.Service
	customers *customers.Service
	payments  *payments.Service
	notify    *notify.Service
	limiter   *ratelimit.Limiter
	log       *slog.Logger
}

func NewService(cfg Config, tdb *db.TenantDB, ord *orders.Service, cust *customers.Service, pay *payments.Service, n *notify.Service,
	limiter *ratelimit.Limiter, acct *account.Service, log *slog.Logger) *Service {
	s := &Service{cfg: cfg, tdb: tdb, orders: ord, customers: cust, payments: pay, notify: n, limiter: limiter, log: log}
	if acct != nil {
		acct.AddOrderPanel(s.panel)
	}
	return s
}

func current(ctx context.Context) tenancy.StoreContext {
	sc, _ := tenancy.FromContext(ctx)
	return sc
}

func (s *Service) inStore(ctx context.Context, fn func(tx db.TenantTx) error) error {
	return s.tdb.WithStore(ctx, current(ctx).ID, fn)
}

// ---------- routes ----------

// StorefrontRoutes mounts /apps/order-changes/{token}/… on the store's domain.
func (s *Service) StorefrontRoutes(r chi.Router) {
	r.Route("/apps/order-changes/{token}", func(r chi.Router) {
		r.Use(s.guard)
		r.Post("/code", s.httpSendCode)
		r.Post("/verify", s.httpVerify)
		r.Post("/cancel", s.httpCancel)
		r.Post("/edit", s.httpEdit)
		r.Post("/address", s.httpAddress)
		r.Post("/contact", s.httpContact)
	})
}

var errCSRF = errs.Forbidden("csrf", "Reload the page and try again.")

// guard: a header a cross-site form can't send, a same-origin Origin, no
// caching, and a per-visitor rate.
func (s *Service) guard(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		if r.Header.Get("X-Sooquna-Storefront") == "" {
			httpx.WriteError(w, r, errCSRF)
			return
		}
		if o := r.Header.Get("Origin"); o != "" {
			u, err := url.Parse(o)
			if err != nil || !strings.EqualFold(hostOnly(u.Host), hostOnly(r.Host)) {
				httpx.WriteError(w, r, errCSRF)
				return
			}
		}
		if s.limiter != nil {
			key := cache.GlobalKey("rl", "order_changes", current(r.Context()).ID.String(), httpx.ClientIP(r, s.cfg.ClientIPSource).String())
			if res, err := s.limiter.Allow(r.Context(), key, ratelimit.PerMinute(30, 15)); err == nil && !res.Allowed {
				httpx.WriteError(w, r, errs.RateLimited("rate_limited", "Too many requests. Try again in a minute.", time.Minute))
				return
			}
		}
		next.ServeHTTP(w, r)
	})
}

func hostOnly(h string) string {
	if i := strings.LastIndex(h, ":"); i > 0 && !strings.Contains(h[i:], "]") {
		return h[:i]
	}
	return h
}

// ---------- who may act ----------

type target struct {
	ID         uuid.UUID
	Token      string
	Name       string
	Email      string
	Phone      string
	Locale     string
	CustomerID *uuid.UUID
}

var (
	ErrNotFound   = errs.NotFound("order_not_found", "Order not found.")
	ErrNotAllowed = errs.Forbidden("verify_first", "Confirm it's you first: we'll send a code to the email or phone on the order.")
)

func (s *Service) find(ctx context.Context, tx db.TenantTx, token string) (target, error) {
	var t target
	err := tx.QueryRow(ctx, `SELECT id, token, name, coalesce(email, ''), coalesce(phone, ''), coalesce(locale, ''), customer_id
		FROM orders WHERE token = $1`, token).Scan(&t.ID, &t.Token, &t.Name, &t.Email, &t.Phone, &t.Locale, &t.CustomerID)
	if err != nil {
		return t, ErrNotFound
	}
	return t, nil
}

// owner: the signed-in customer the order belongs to.
func (s *Service) owner(ctx context.Context, r *http.Request, t target) bool {
	if t.CustomerID == nil {
		return false
	}
	c, err := r.Cookie(customers.SessionCookie)
	if err != nil || c.Value == "" {
		return false
	}
	sess, err := s.customers.SessionFor(ctx, c.Value)
	return err == nil && sess.CustomerID == *t.CustomerID
}

// granted: a guest who confirmed a code for this order in the last 30 minutes.
func (s *Service) granted(ctx context.Context, tx db.TenantTx, r *http.Request, orderID uuid.UUID) bool {
	c, err := r.Cookie(GrantCookie)
	if err != nil || c.Value == "" || len(c.Value) > 100 {
		return false
	}
	var ok bool
	_ = tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM order_action_challenges WHERE order_id = $1 AND grant_hash = $2 AND grant_expires_at > now())`,
		orderID, hash(tx.StoreID(), orderID, c.Value)).Scan(&ok)
	return ok
}

func hash(storeID, orderID uuid.UUID, v string) []byte {
	h := sha256.Sum256([]byte(storeID.String() + "|" + orderID.String() + "|" + v))
	return h[:]
}

// act runs a change for the owner or a verified guest, as the customer.
func (s *Service) act(r *http.Request, fn func(ctx context.Context, t target) error) error {
	token := chi.URLParam(r, "token")
	var t target
	var allowed bool
	ctx := r.Context()
	err := s.inStore(ctx, func(tx db.TenantTx) error {
		var err error
		if t, err = s.find(ctx, tx, token); err != nil {
			return err
		}
		allowed = s.owner(ctx, r, t) || s.granted(ctx, tx, r, t.ID)
		return nil
	})
	if err != nil {
		return err
	}
	if !allowed {
		return ErrNotAllowed
	}
	a := audit.Actor{Type: "customer", Name: firstNonEmpty(t.Email, t.Phone, "Customer"), IP: httpx.ClientIP(r, s.cfg.ClientIPSource),
		UserAgent: r.UserAgent(), RequestID: httpx.RequestID(r.Context())}
	if t.CustomerID != nil {
		a.ID = t.CustomerID.String()
	}
	return fn(audit.WithActor(r.Context(), a), t)
}

func firstNonEmpty(xs ...string) string {
	for _, x := range xs {
		if strings.TrimSpace(x) != "" {
			return x
		}
	}
	return ""
}

// ---------- guest codes ----------

func (s *Service) httpSendCode(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	var sentTo string
	err := s.inStore(ctx, func(tx db.TenantTx) error {
		t, err := s.find(ctx, tx, chi.URLParam(r, "token"))
		if err != nil {
			return err
		}
		if t.Email == "" && t.Phone == "" {
			return errs.Conflict("no_contact", "This order has no email or phone to send a code to. Contact the store.")
		}
		var recent int
		if err := tx.QueryRow(ctx, `SELECT count(*) FROM order_action_challenges WHERE order_id = $1 AND created_at > now() - interval '15 minutes'`,
			t.ID).Scan(&recent); err != nil {
			return err
		}
		if recent >= 3 {
			return errs.RateLimited("too_many_codes", "We've sent several codes already. Use the latest one, or try again in 15 minutes.", 15*time.Minute)
		}
		code, err := sixDigits()
		if err != nil {
			return err
		}
		id := ids.New()
		if _, err := tx.Exec(ctx, `INSERT INTO order_action_challenges (store_id, id, order_id, code_hash, expires_at) VALUES ($1, $2, $3, $4, $5)`,
			tx.StoreID(), id, t.ID, hash(tx.StoreID(), t.ID, code), time.Now().Add(codeTTL)); err != nil {
			return err
		}
		sentTo = mask(t.Email, t.Phone)
		return s.notify.Send(ctx, tx, notify.Email{Type: "order_action_code", To: t.Email, Phone: t.Phone, Locale: t.Locale,
			EventID: "order_action_code:" + id.String(), RelatedType: "order", RelatedID: t.ID.String(),
			Vars: map[string]string{"code": code, "order": t.Name}})
	})
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusAccepted, map[string]any{"sent_to": sentTo})
}

func sixDigits() (string, error) {
	n, err := rand.Int(rand.Reader, big.NewInt(1_000_000))
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("%06d", n.Int64()), nil
}

// mask shows where the code went without giving the address away.
func mask(email, phone string) string {
	if email != "" {
		at := strings.LastIndexByte(email, '@')
		if at > 1 {
			return email[:1] + strings.Repeat("•", min(at-1, 6)) + email[at:]
		}
		return email
	}
	if len(phone) > 4 {
		return strings.Repeat("•", min(len(phone)-4, 8)) + phone[len(phone)-4:]
	}
	return phone
}

func (s *Service) httpVerify(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Code string `json:"code"`
	}
	if err := httpx.DecodeJSON(w, r, &in, 1<<10); err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	ctx := r.Context()
	grant := randomToken()
	wrong := false
	err := s.inStore(ctx, func(tx db.TenantTx) error {
		t, err := s.find(ctx, tx, chi.URLParam(r, "token"))
		if err != nil {
			return err
		}
		var id uuid.UUID
		var codeHash []byte
		var attempts int
		err = tx.QueryRow(ctx, `SELECT id, code_hash, attempts FROM order_action_challenges WHERE order_id = $1 AND consumed_at IS NULL
			AND expires_at > now() ORDER BY created_at DESC LIMIT 1 FOR UPDATE`, t.ID).Scan(&id, &codeHash, &attempts)
		if err != nil {
			return errs.Invalid("code_expired", "This code has expired. Send a new one.")
		}
		if attempts >= maxAttempts {
			return errs.Invalid("code_expired", "Too many wrong codes. Send a new one.")
		}
		if !crypto.Equal(codeHash, hash(tx.StoreID(), t.ID, strings.TrimSpace(in.Code))) {
			// The attempt must count: commit it, then answer "wrong".
			wrong = true
			_, err := tx.Exec(ctx, `UPDATE order_action_challenges SET attempts = attempts + 1 WHERE id = $1`, id)
			return err
		}
		_, err = tx.Exec(ctx, `UPDATE order_action_challenges SET consumed_at = now(), grant_hash = $2, grant_expires_at = $3 WHERE id = $1`,
			id, hash(tx.StoreID(), t.ID, grant), time.Now().Add(grantTTL))
		return err
	})
	if err == nil && wrong {
		err = errs.Invalid("wrong_code", "That code isn't right. Check it and try again.")
	}
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	http.SetCookie(w, &http.Cookie{Name: GrantCookie, Value: grant, Path: "/", MaxAge: int(grantTTL.Seconds()), HttpOnly: true, Secure: true,
		SameSite: http.SameSiteLaxMode})
	w.WriteHeader(http.StatusNoContent)
}

func randomToken() string {
	b := make([]byte, 32)
	_, _ = rand.Read(b)
	return base64.RawURLEncoding.EncodeToString(b)
}

// ---------- changes ----------

func (s *Service) httpCancel(w http.ResponseWriter, r *http.Request) {
	var in orders.CustomerCancelInput
	if err := httpx.DecodeJSON(w, r, &in, 4<<10); err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	err := s.act(r, func(ctx context.Context, t target) error {
		_, err := s.orders.CustomerCancel(ctx, t.Token, in)
		return err
	})
	reply(w, r, err)
}

type editInput struct {
	orders.CustomerEditInput
	Preview bool `json:"preview"`
}

func (s *Service) httpEdit(w http.ResponseWriter, r *http.Request) {
	var in editInput
	if err := httpx.DecodeJSON(w, r, &in, 16<<10); err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	var out map[string]any
	err := s.act(r, func(ctx context.Context, t target) error {
		res, err := s.orders.CustomerEdit(ctx, t.Token, in.CustomerEditInput, in.Preview)
		if err != nil {
			return err
		}
		o := res.Order
		out = map[string]any{"changes": res.Changes, "total": display(o.Total, o.Currency), "amount_due": display(res.AmountDue, o.Currency),
			"refund": display(res.Refund, o.Currency), "needs_payment": res.NeedsPayment}
		if res.NeedsPayment && res.RequestID != nil {
			url, err := s.startPayment(ctx, t, *res.RequestID)
			if err != nil {
				return err
			}
			out["redirect_url"] = url
		}
		return nil
	})
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, out)
}

// display formats a decimal amount with its currency for the card.
func display(amount, currency string) string {
	if amount == "" || amount == "0" || strings.Trim(amount, "0.") == "" {
		return ""
	}
	return amount + " " + currency
}

// startPayment sends the buyer to pay the difference with the provider
// that took the order's payment.
func (s *Service) startPayment(ctx context.Context, t target, requestID uuid.UUID) (string, error) {
	var url string
	err := s.inStore(ctx, func(tx db.TenantTx) error {
		token, due, currency, err := s.orders.ChangeRequestOrder(ctx, tx, requestID)
		if err != nil {
			return err
		}
		o, err := s.orders.LoadSystem(ctx, tx, t.ID)
		if err != nil {
			return err
		}
		var a address.Address
		_ = json.Unmarshal(o.ShippingAddress, &a)
		if len(o.BillingAddress) > 0 {
			_ = json.Unmarshal(o.BillingAddress, &a)
		}
		req := checkout.PaymentRequest{ChangeRequestID: &requestID, Token: "chg_" + token, Method: o.PaymentMethod, Amount: due, Currency: currency,
			Email: o.Email, Phone: o.Phone, Locale: o.Locale, FirstName: a.FirstName, LastName: a.LastName, City: a.City, State: a.ProvinceCode,
			Country: a.CountryCode, Zip: a.Zip, Street: strings.TrimSpace(a.Address1 + " " + a.Address2),
			Lines: []checkout.PaymentLine{{Title: "Change to order " + o.Name, Quantity: 1, UnitPrice: due, Total: due}}}
		start, err := s.payments.Start(ctx, tx, req)
		if err != nil {
			return err
		}
		if start.RedirectURL == "" {
			return errs.Unavailable("payment_unavailable", "Paying online isn't available for this order right now. Contact the store to change it.", nil)
		}
		url = start.RedirectURL
		return nil
	})
	return url, err
}

func (s *Service) httpAddress(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Address address.Address `json:"address"`
	}
	if err := httpx.DecodeJSON(w, r, &in, 8<<10); err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	err := s.act(r, func(ctx context.Context, t target) error {
		_, err := s.orders.CustomerAddress(ctx, t.Token, in.Address)
		return err
	})
	reply(w, r, err)
}

func (s *Service) httpContact(w http.ResponseWriter, r *http.Request) {
	var in orders.CustomerContactInput
	if err := httpx.DecodeJSON(w, r, &in, 2<<10); err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	err := s.act(r, func(ctx context.Context, t target) error {
		_, err := s.orders.CustomerContact(ctx, t.Token, in)
		return err
	})
	reply(w, r, err)
}

func reply(w http.ResponseWriter, r *http.Request, err error) {
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// ---------- rendering ----------

type view struct {
	Lang string
	Data any
}

func (v view) T(key string, args ...any) string {
	pairs := make([]string, 0, len(args))
	for _, a := range args {
		pairs = append(pairs, fmt.Sprint(a))
	}
	return msgs.T(v.Lang, key, pairs...)
}

var tmpl = template.Must(template.New("orderchanges").Funcs(template.FuncMap{
	"seq": func(from, to int64) []int64 {
		var out []int64
		for i := from; i <= to && len(out) <= 200; i++ {
			out = append(out, i)
		}
		return out
	},
}).ParseFS(templatesFS, "templates/*.html"))

func renderHTML(name string, v view) template.HTML {
	var b strings.Builder
	if err := tmpl.ExecuteTemplate(&b, name, v); err != nil {
		return template.HTML("") //nolint:gosec // empty
	}
	return template.HTML(b.String()) //nolint:gosec // our own escaped template
}

func t(lang, key string) string { return msgs.T(lang, key) }
