package loyalty

import (
	"context"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"html/template"
	"log/slog"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	"github.com/sooquna/sooquna/internal/account"
	"github.com/sooquna/sooquna/internal/catalog"
	"github.com/sooquna/sooquna/internal/platform/cache"
	"github.com/sooquna/sooquna/internal/platform/db"
	"github.com/sooquna/sooquna/internal/platform/httpx"
	"github.com/sooquna/sooquna/internal/platform/i18n"
	"github.com/sooquna/sooquna/internal/platform/money"
	"github.com/sooquna/sooquna/internal/platform/ratelimit"
)

// The buyer's side: /account/rewards (inside the account pages), the
// referral link's page (/r/{code}), and the storefront's rewards button.

//go:embed templates/*.html
var templatesFS embed.FS

//go:embed locales/*.json
var localesFS embed.FS

var msgs = i18n.MustLoad(localesFS, "locales")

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

var tmpl = template.Must(template.New("loyalty").Funcs(template.FuncMap{
	"neg": func(n int64) bool { return n < 0 },
}).ParseFS(templatesFS, "templates/*.html"))

func renderHTML(name string, v view) template.HTML {
	var b strings.Builder
	if err := tmpl.ExecuteTemplate(&b, name, v); err != nil {
		slog.Default().Error("loyalty template", "name", name, "error", err)
		return ""
	}
	return template.HTML(b.String()) //nolint:gosec // html/template output
}

// StorefrontRoutes mounts the buyer pages.
func (s *Service) StorefrontRoutes(r chi.Router) {
	r.Group(func(r chi.Router) {
		r.Use(account.PageHeaders)
		r.Get("/account/rewards", s.httpRewards)
		r.Post("/account/rewards", s.httpRewardsPost)
		r.Get("/r/{code}", s.httpReferral)
		r.Post("/r/{code}", s.httpReferralPost)
	})
}

func (s *Service) navShown(ctx context.Context) bool {
	on := false
	_ = s.inStore(ctx, func(tx db.TenantTx) error {
		p, err := programIn(ctx, tx)
		on = err == nil && p.Enabled
		return nil
	})
	return on
}

type wayToEarn struct {
	Key    string
	Points int64
	Done   bool
	URL    string // social: the profile
	Value  string // per unit: "1 point per QAR 1"
}

type rewardRow struct {
	ID, Title  string
	Points     int64
	Affordable bool
	Detail     string
}

type rewardsData struct {
	Program     Program
	PointsName  string
	Account     Account
	TierName    string
	TierPerks   string
	NextTier    string
	NextNeed    string
	Rewards     []rewardRow
	Codes       []Redeemed
	History     []Transaction
	Earn        []wayToEarn
	ReferralURL string
	ShareURL    string
	Friend      string // what a friend gets
	NewCode     string
	Error       string
	Birthday    string
	Money       func(int64) string
}

func (s *Service) lang(r *http.Request) string { return s.account.Lang(r) }

func (s *Service) httpRewards(w http.ResponseWriter, r *http.Request) {
	sess, ok := s.account.Session(r)
	if !ok {
		http.Redirect(w, r, "/account/login?return_to="+url.QueryEscape("/account/rewards"), http.StatusSeeOther)
		return
	}
	ctx := system(r.Context(), current(r.Context()).ID)
	l := s.lang(r)
	var d rewardsData
	var off bool
	err := s.inStore(ctx, func(tx db.TenantTx) error {
		p, err := programIn(ctx, tx)
		if err != nil {
			return err
		}
		if !p.Enabled {
			off = true
			return nil
		}
		a, err := s.ensureAccount(ctx, tx, sess.CustomerID)
		if err != nil {
			return err
		}
		if a.JoinedAt == nil {
			// Joining: the sign-up bonus, once.
			if _, err := tx.Exec(ctx, `UPDATE loyalty_accounts SET joined_at = now() WHERE customer_id = $1`, sess.CustomerID); err != nil {
				return err
			}
			if p.Earn.SignupBonus > 0 {
				if _, err := s.post(ctx, tx, Txn{CustomerID: sess.CustomerID, Kind: "earn", Bucket: "available", Points: p.Earn.SignupBonus,
					Source: "signup", SourceKey: "signup"}); err != nil {
					return err
				}
			}
			if a, err = accountIn(ctx, tx, sess.CustomerID, false); err != nil {
				return err
			}
		}
		d, err = s.rewardsData(ctx, tx, r, p, a, l)
		return err
	})
	if err != nil {
		s.account.Shell(w, r, http.StatusInternalServerError, msgs.T(l, "rewards.title"), renderHTML("error.html", view{Lang: l}))
		return
	}
	if off {
		http.NotFound(w, r)
		return
	}
	d.NewCode = strings.ToUpper(r.URL.Query().Get("code"))
	d.Error = r.URL.Query().Get("error")
	s.account.Shell(w, r, http.StatusOK, d.Program.Name, renderHTML("rewards.html", view{Lang: l, Data: d}))
}

func (s *Service) rewardsData(ctx context.Context, tx db.TenantTx, r *http.Request, p Program, a Account, l string) (rewardsData, error) {
	cur := current(ctx).Currency
	d := rewardsData{Program: p, PointsName: p.pointsName(l), Account: a, Money: func(n int64) string { return formatMoney(n, cur) }}
	if t, ok := p.tierOf(a.Tier); ok {
		d.TierName, d.TierPerks = t.Name, t.Perks
		if strings.HasPrefix(l, "ar") {
			d.TierName, d.TierPerks = cmp(t.NameAR, t.Name), cmp(t.PerksAR, t.Perks)
		}
	}
	if rank := p.tierRank(a.Tier); rank+1 < len(p.Tiers) {
		next := p.Tiers[rank+1]
		v, err := s.tierValue(ctx, tx, p, a.CustomerID)
		if err != nil {
			return d, err
		}
		if th, err := p.threshold(next, cur); err == nil && th > v {
			d.NextTier = next.Name
			if strings.HasPrefix(l, "ar") {
				d.NextTier = cmp(next.NameAR, next.Name)
			}
			if p.TierRules.Basis == "points" {
				d.NextNeed = fmt.Sprintf("%d %s", th-v, d.PointsName)
			} else {
				d.NextNeed = formatMoney(th-v, cur)
			}
		}
	}
	for _, rw := range p.available(a) {
		d.Rewards = append(d.Rewards, rewardRow{ID: rw.ID, Title: rw.title(l), Points: rw.Points, Affordable: a.Available >= rw.Points,
			Detail: s.rewardDetail(ctx, tx, rw, l, cur)})
	}
	var err error
	if d.Codes, err = s.redeemedIn(ctx, tx, a.CustomerID); err != nil {
		return d, err
	}
	if d.History, err = transactionsIn(ctx, tx, a.CustomerID, 30); err != nil {
		return d, err
	}
	done := map[string]bool{}
	rows, err := tx.Query(ctx, `SELECT DISTINCT source_key FROM loyalty_transactions WHERE customer_id = $1 AND source IN ('signup', 'social', 'first_order')
		AND source_key IS NOT NULL`, a.CustomerID)
	if err != nil {
		return d, err
	}
	for rows.Next() {
		var k string
		if err := rows.Scan(&k); err != nil {
			rows.Close()
			return d, err
		}
		done[k] = true
		if strings.HasSuffix(k, ":first") {
			done["first_order"] = true
		}
	}
	rows.Close()
	if p.Earn.PointsPerUnit > 0 {
		d.Earn = append(d.Earn, wayToEarn{Key: "orders", Points: p.Earn.PointsPerUnit, Value: formatMoney(unitOf(cur), cur)})
	}
	if p.Earn.SignupBonus > 0 {
		d.Earn = append(d.Earn, wayToEarn{Key: "signup", Points: p.Earn.SignupBonus, Done: done["signup"]})
	}
	if p.Earn.FirstOrderBonus > 0 {
		d.Earn = append(d.Earn, wayToEarn{Key: "first_order", Points: p.Earn.FirstOrderBonus, Done: done["first_order"]})
	}
	if p.Earn.BirthdayBonus > 0 {
		d.Earn = append(d.Earn, wayToEarn{Key: "birthday", Points: p.Earn.BirthdayBonus})
		_ = tx.QueryRow(ctx, `SELECT m.value #>> '{}' FROM metafields m WHERE m.owner_type = 'customer' AND m.owner_id = $1 AND m.namespace = 'facts'
			AND m.key = 'birth_date'`, a.CustomerID).Scan(&d.Birthday)
	}
	if p.Earn.ReviewBonus > 0 {
		d.Earn = append(d.Earn, wayToEarn{Key: "review", Points: p.Earn.ReviewBonus})
	}
	for _, n := range socials {
		if sc, ok := p.Earn.Social[n]; ok && sc.Points > 0 {
			d.Earn = append(d.Earn, wayToEarn{Key: "social:" + n, Points: sc.Points, URL: sc.URL, Done: done["social:"+n]})
		}
	}
	if p.Referral.Enabled {
		host := r.Host
		d.ReferralURL = "https://" + host + "/r/" + a.ReferralCode
		if p.Referral.FriendKind == "percentage" {
			d.Friend = p.Referral.FriendValue + "%"
		} else if m, err := money.Parse(p.Referral.FriendValue, cur); err == nil {
			d.Friend = formatMoney(m.Amount, cur)
		}
		d.ShareURL = "https://wa.me/?text=" + url.QueryEscape(msgs.T(l, "rewards.share_text", "friend", d.Friend, "link", d.ReferralURL))
	}
	return d, nil
}

func cmp(a, b string) string {
	if a != "" {
		return a
	}
	return b
}

func unitOf(cur string) int64 {
	exp, err := money.Currency(cur).Exponent()
	if err != nil {
		exp = 2
	}
	n := int64(1)
	for range exp {
		n *= 10
	}
	return n
}

func formatMoney(amount int64, cur string) string {
	m, err := money.New(amount, cur)
	if err != nil {
		return ""
	}
	return cur + " " + m.Decimal()
}

func (s *Service) rewardDetail(ctx context.Context, tx db.TenantTx, r Reward, l, cur string) string {
	switch r.Kind {
	case "fixed_amount":
		if m, err := money.Parse(r.Value, cur); err == nil {
			return msgs.T(l, "rewards.kind.fixed_amount", "amount", formatMoney(m.Amount, cur))
		}
	case "percentage":
		return msgs.T(l, "rewards.kind.percentage", "percent", r.Value)
	case "free_shipping":
		return msgs.T(l, "rewards.kind.free_shipping")
	case "free_product":
		if r.VariantID != nil && s.catalog != nil {
			if t, err := s.catalog.ResourceTitles(ctx, tx, "variant", []uuid.UUID{*r.VariantID}); err == nil && len(t) > 0 {
				for _, title := range t {
					return msgs.T(l, "rewards.kind.free_product", "product", title)
				}
			}
		}
		return msgs.T(l, "rewards.kind.free_product", "product", "")
	}
	return ""
}

// httpRewardsPost: redeem, a social follow, or the birthday.
func (s *Service) httpRewardsPost(w http.ResponseWriter, r *http.Request) {
	sess, ok := s.account.Session(r)
	if !ok {
		http.Redirect(w, r, "/account/login", http.StatusSeeOther)
		return
	}
	if o := r.Header.Get("Origin"); o != "" && !strings.EqualFold(strings.TrimPrefix(strings.TrimPrefix(o, "https://"), "http://"), r.Host) {
		http.Error(w, "Forbidden", http.StatusForbidden)
		return
	}
	ctx := system(r.Context(), current(r.Context()).ID)
	if s.limiter != nil {
		key := cache.GlobalKey("rl", "loyalty_post", current(ctx).ID.String(), sess.CustomerID.String())
		if res, err := s.limiter.Allow(ctx, key, ratelimit.PerMinute(20, 5)); err == nil && !res.Allowed {
			http.Redirect(w, r, "/account/rewards?error=too_many", http.StatusSeeOther)
			return
		}
	}
	back := "/account/rewards"
	var code, fail string
	err := s.inStore(ctx, func(tx db.TenantTx) error {
		p, err := programIn(ctx, tx)
		if err != nil || !p.Enabled {
			return err
		}
		switch r.PostFormValue("action") {
		case "redeem":
			code, err = s.redeem(ctx, tx, sess.CustomerID, r.PostFormValue("reward"), "customer")
			if errors.Is(err, ErrNotEnough) || errors.Is(err, ErrNoReward) {
				fail, err = "not_enough", nil
			}
			return err
		case "social":
			n := r.PostFormValue("network")
			sc, ok := p.Earn.Social[n]
			if !ok || !slices.Contains(socials, n) {
				return nil
			}
			if _, err := s.ensureAccount(ctx, tx, sess.CustomerID); err != nil {
				return err
			}
			if _, err := s.post(ctx, tx, Txn{CustomerID: sess.CustomerID, Kind: "earn", Bucket: "available", Points: sc.Points, Source: "social",
				SourceKey: "social:" + n}); err != nil {
				return err
			}
			back = sc.URL
			return nil
		case "birthday":
			d, ok := birthday(r.PostFormValue("birthday"), s.now())
			if !ok {
				fail = "birthday"
				return nil
			}
			var existing string
			_ = tx.QueryRow(ctx, `SELECT m.value #>> '{}' FROM metafields m WHERE m.owner_type = 'customer' AND m.owner_id = $1 AND m.namespace = 'facts'
				AND m.key = 'birth_date'`, sess.CustomerID).Scan(&existing)
			if existing != "" {
				return nil // set once; the store can change it
			}
			val, _ := json.Marshal(d.Format("2006-01-02"))
			return s.catalog.WriteMetafields(ctx, tx, "customer", sess.CustomerID, []catalog.MetafieldInput{{Namespace: "facts", Key: "birth_date",
				Type: "date", Value: val}}, "birthday")
		}
		return nil
	})
	if err != nil {
		s.log.WarnContext(ctx, "loyalty: account action", "error", err)
		fail = "failed"
	}
	switch {
	case fail != "":
		back = "/account/rewards?error=" + fail
	case code != "":
		back = "/account/rewards?code=" + url.QueryEscape(code) + "#codes"
	}
	http.Redirect(w, r, back, http.StatusSeeOther)
}

type referralData struct {
	Program  Program
	Referrer string
	Friend   string
	MinOrder string
	Code     string
	Email    string
	Error    string
}

func (s *Service) referralPage(r *http.Request, d *referralData) (bool, error) {
	ctx := system(r.Context(), current(r.Context()).ID)
	found := false
	err := s.inStore(ctx, func(tx db.TenantTx) error {
		p, err := programIn(ctx, tx)
		if err != nil || !p.Enabled || !p.Referral.Enabled {
			return err
		}
		var first string
		err = tx.QueryRow(ctx, `SELECT c.first_name FROM loyalty_accounts a JOIN customers c ON c.store_id = a.store_id AND c.id = a.customer_id
			WHERE a.referral_code = $1 AND c.deleted_at IS NULL`, strings.ToUpper(chi.URLParam(r, "code"))).Scan(&first)
		if err != nil {
			return nil //nolint:nilerr // an unknown code shows "not found"
		}
		found = true
		cur := current(ctx).Currency
		d.Program, d.Referrer = p, first
		if p.Referral.FriendKind == "percentage" {
			d.Friend = p.Referral.FriendValue + "%"
		} else if m, err := money.Parse(p.Referral.FriendValue, cur); err == nil {
			d.Friend = formatMoney(m.Amount, cur)
		}
		if p.Referral.FriendMinOrder != "" {
			if m, err := money.Parse(p.Referral.FriendMinOrder, cur); err == nil {
				d.MinOrder = formatMoney(m.Amount, cur)
			}
		}
		return nil
	})
	return found, err
}

func (s *Service) httpReferral(w http.ResponseWriter, r *http.Request) {
	l := s.lang(r)
	var d referralData
	found, err := s.referralPage(r, &d)
	if err != nil || !found {
		s.account.Shell(w, r, http.StatusNotFound, msgs.T(l, "referral.title_missing"), renderHTML("referral_missing.html", view{Lang: l}))
		return
	}
	s.account.Shell(w, r, http.StatusOK, msgs.T(l, "referral.title", "friend", d.Friend), renderHTML("referral.html", view{Lang: l, Data: d}))
}

func (s *Service) httpReferralPost(w http.ResponseWriter, r *http.Request) {
	l := s.lang(r)
	if o := r.Header.Get("Origin"); o != "" && !strings.EqualFold(strings.TrimPrefix(strings.TrimPrefix(o, "https://"), "http://"), r.Host) {
		http.Error(w, "Forbidden", http.StatusForbidden)
		return
	}
	var d referralData
	found, err := s.referralPage(r, &d)
	if err != nil || !found {
		s.account.Shell(w, r, http.StatusNotFound, msgs.T(l, "referral.title_missing"), renderHTML("referral_missing.html", view{Lang: l}))
		return
	}
	ctx := r.Context()
	ip := httpx.ClientIP(r, s.cfg.ClientIPSource)
	if s.limiter != nil {
		key := cache.GlobalKey("rl", "referral", current(ctx).ID.String(), ip.String())
		if res, err := s.limiter.Allow(ctx, key, ratelimit.PerMinute(10, 5)); err == nil && !res.Allowed {
			d.Error = "referral.too_many"
			s.account.Shell(w, r, http.StatusTooManyRequests, msgs.T(l, "referral.title", "friend", d.Friend), renderHTML("referral.html", view{Lang: l, Data: d}))
			return
		}
	}
	if r.PostFormValue("website") != "" { // honeypot
		http.Redirect(w, r, "/r/"+url.PathEscape(chi.URLParam(r, "code")), http.StatusSeeOther)
		return
	}
	d.Email = strings.TrimSpace(r.PostFormValue("email"))
	code, err := s.JoinByReferral(ctx, chi.URLParam(r, "code"), d.Email, ip)
	status := http.StatusOK
	switch {
	case err == nil:
		d.Code = code
	case errors.Is(err, ErrSelfReferral):
		d.Error, status = "referral.self", http.StatusUnprocessableEntity
	case errors.Is(err, ErrNotNew):
		d.Error, status = "referral.not_new", http.StatusUnprocessableEntity
	default:
		d.Error, status = "referral.invalid_email", http.StatusUnprocessableEntity
	}
	s.account.Shell(w, r, status, msgs.T(l, "referral.title", "friend", d.Friend), renderHTML("referral.html", view{Lang: l, Data: d}))
}

// birthday reads a birth date (a real day in the past).
func birthday(v string, now time.Time) (time.Time, bool) {
	d, err := time.Parse("2006-01-02", v)
	return d, err == nil && !d.After(now) && d.Year() >= 1900
}
