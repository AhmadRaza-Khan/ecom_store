package account

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"golang.org/x/text/language"
	"golang.org/x/text/language/display"

	"github.com/sooquna/sooquna/internal/checkout"
	"github.com/sooquna/sooquna/internal/customers"
	"github.com/sooquna/sooquna/internal/features"
	"github.com/sooquna/sooquna/internal/platform/address"
	"github.com/sooquna/sooquna/internal/platform/cache"
	"github.com/sooquna/sooquna/internal/platform/db"
	"github.com/sooquna/sooquna/internal/platform/httpx"
	"github.com/sooquna/sooquna/internal/platform/phone"
	"github.com/sooquna/sooquna/internal/platform/ratelimit"
)

func (s *Service) fail(w http.ResponseWriter, r *http.Request, err error) {
	s.log.ErrorContext(r.Context(), "account page failed", "path", r.URL.Path, "error", err)
	w.WriteHeader(http.StatusInternalServerError)
	p := s.basePage(r, "error.title")
	render(w, "error.html", p)
}

// ---------- signing in ----------

type loginData struct {
	Mode        string // login | register | recover
	LoginMethod string // passwordless | classic
	Disabled    bool   // the store has customer accounts off
	PhoneLogin  bool   // a code on WhatsApp signs in too
}

func (s *Service) httpLogin(w http.ResponseWriter, r *http.Request) {
	back := safeReturn(r.URL.Query().Get("return_to"))
	if _, ok := s.session(r); ok {
		http.Redirect(w, r, cmpOr(back, s.localized(r, "/account")), http.StatusSeeOther) //nolint:gosec // safeReturn keeps it a path on this store
		return
	}
	mode := strings.TrimPrefix(r.URL.Path, "/account/")
	if mode != "register" && mode != "recover" {
		mode = "login"
	}
	settings, err := s.customers.AccountSettings(r.Context())
	if err != nil {
		s.fail(w, r, err)
		return
	}
	if settings.LoginMethod == "passwordless" && mode != "login" {
		mode = "login" // a code signs in and creates the account
	}
	p := s.basePage(r, "login.title_"+mode)
	p.ReturnTo = cmpOr(back, s.localized(r, "/account"))
	p.Data = loginData{Mode: mode, LoginMethod: settings.LoginMethod, Disabled: settings.Accounts == "disabled", PhoneLogin: settings.PhoneLogin}
	render(w, "login.html", p)
}

func (s *Service) httpTokenPage(kind string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		p := s.basePage(r, "token.title_"+kind)
		p.ReturnTo = s.localized(r, "/account")
		settings, err := s.customers.AccountSettings(r.Context())
		if err != nil {
			s.fail(w, r, err)
			return
		}
		p.Data = map[string]string{"Kind": kind, "Token": r.URL.Query().Get("token"), "LoginMethod": settings.LoginMethod}
		render(w, "token.html", p)
	}
}

// httpLogout signs out (themes link to /account/logout) and goes home.
func (s *Service) httpLogout(w http.ResponseWriter, r *http.Request) {
	if c, err := r.Cookie(customers.SessionCookie); err == nil && c.Value != "" {
		if err := s.customers.SignOut(r.Context(), c.Value); err != nil {
			s.log.WarnContext(r.Context(), "sign out", "error", err)
		}
	}
	customers.ClearSessionCookie(w)
	http.Redirect(w, r, s.localized(r, "/"), http.StatusSeeOther)
}

// ---------- profile & addresses ----------

func (s *Service) httpProfile(w http.ResponseWriter, r *http.Request) {
	p := s.basePage(r, "profile.title")
	p.Active = "profile"
	if p.Customer == nil {
		s.fail(w, r, errors.New("profile missing"))
		return
	}
	render(w, "profile.html", p)
}

type countryOpt struct{ Code, Name string }

type addressesData struct {
	Addresses []addressCard
	Countries []countryOpt
	Default   string // the store's country
}

type addressCard struct {
	customers.Address
	Lines []string
	JSON  string
}

func countries(lang string) []countryOpt {
	names := display.Regions(language.Make(lang))
	codes := checkout.AllCountries()
	out := make([]countryOpt, 0, len(codes))
	for _, c := range codes {
		n := c
		if reg, err := language.ParseRegion(c); err == nil {
			if name := names.Name(reg); name != "" {
				n = name
			}
		}
		out = append(out, countryOpt{Code: c, Name: n})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

func (s *Service) httpAddresses(w http.ResponseWriter, r *http.Request) {
	p := s.basePage(r, "addresses.title")
	p.Active = "addresses"
	if p.Customer == nil {
		s.fail(w, r, errors.New("profile missing"))
		return
	}
	d := addressesData{Countries: countries(p.Lang), Default: p.Store.Country}
	for _, a := range p.Customer.Addresses {
		b, _ := json.Marshal(a)
		d.Addresses = append(d.Addresses, addressCard{Address: a, Lines: a.Lines(p.Lang, countryNamer(p.Lang)), JSON: string(b)})
	}
	p.Data = d
	render(w, "addresses.html", p)
}

// httpAddressSchema answers the address form: the country's fields and
// regions, with the regional fields the store asks for at checkout.
func (s *Service) httpAddressSchema(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	country := strings.ToUpper(r.URL.Query().Get("country"))
	sc := address.SchemaFor(country)
	_ = s.tdb.WithStore(ctx, current(ctx).ID, func(tx db.TenantTx) error {
		if st, err := s.checkout.Branding(ctx, tx); err == nil {
			sc = st.AddressSchema(country)
		}
		return nil
	})
	w.Header().Set("Cache-Control", "public, max-age=300")
	httpx.WriteJSON(w, http.StatusOK, sc)
}

// ---------- order lookup (store feature "order_tracking") ----------

type lookupData struct {
	Order, Contact string
	Error          string
}

func (s *Service) trackingOn(ctx context.Context) bool {
	if s.features == nil {
		return true
	}
	set, err := s.features.EnabledFor(ctx, current(ctx).ID)
	return err == nil && set.On(features.OrderTracking)
}

func (s *Service) httpLookup(w http.ResponseWriter, r *http.Request) {
	if !s.trackingOn(r.Context()) {
		http.NotFound(w, r)
		return
	}
	p := s.basePage(r, "lookup.title")
	p.Data = lookupData{}
	render(w, "lookup.html", p)
}

var digitsOnly = regexp.MustCompile(`\D`)

func (s *Service) httpLookupPost(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	if !s.trackingOn(ctx) {
		http.NotFound(w, r)
		return
	}
	if o := r.Header.Get("Origin"); o != "" && !sameOrigin(o, r.Host) {
		http.Error(w, "Forbidden", http.StatusForbidden)
		return
	}
	p := s.basePage(r, "lookup.title")
	in := lookupData{Order: strings.TrimSpace(r.PostFormValue("order")), Contact: strings.TrimSpace(r.PostFormValue("contact"))}
	if s.limiter != nil {
		key := cache.GlobalKey("rl", "order_lookup", current(ctx).ID.String(), httpx.ClientIP(r, s.cfg.ClientIPSource).String())
		if res, err := s.limiter.Allow(ctx, key, ratelimit.PerMinute(10, 5)); err == nil && !res.Allowed {
			in.Error = "lookup.too_many"
			p.Data = in
			w.WriteHeader(http.StatusTooManyRequests)
			render(w, "lookup.html", p)
			return
		}
	}
	number, _ := strconv.ParseInt(digitsOnly.ReplaceAllString(in.Order, ""), 10, 64)
	contact := strings.ToLower(in.Contact)
	var token string
	err := s.tdb.WithStore(ctx, current(ctx).ID, func(tx db.TenantTx) error {
		if number <= 0 || contact == "" {
			return pgx.ErrNoRows
		}
		// Email, or the phone in any common format (+974…, 00974…, local).
		ph := ""
		if strings.ContainsAny(contact, "0123456789") && !strings.Contains(contact, "@") {
			if e164, err := phone.Normalize(contact, current(ctx).Country); err == nil {
				ph = e164
			}
		}
		return tx.QueryRow(ctx, `SELECT token FROM orders WHERE number = $1
			AND ((email IS NOT NULL AND lower(email) = $2) OR ($3 <> '' AND phone = $3)) AND created_at > now() - interval '2 years'`,
			number, contact, ph).Scan(&token)
	})
	if errors.Is(err, pgx.ErrNoRows) {
		time.Sleep(150 * time.Millisecond) // the same timing whether or not the number exists
		in.Error = "lookup.not_found"
		p.Data = in
		w.WriteHeader(http.StatusNotFound)
		render(w, "lookup.html", p)
		return
	}
	if err != nil {
		s.fail(w, r, err)
		return
	}
	http.Redirect(w, r, s.localized(r, "/orders/"+token), http.StatusSeeOther)
}

func sameOrigin(origin, host string) bool {
	o := strings.TrimPrefix(strings.TrimPrefix(origin, "https://"), "http://")
	return strings.EqualFold(o, host)
}
