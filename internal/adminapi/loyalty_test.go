package adminapi

import (
	"context"
	"net/http"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/sooquna/sooquna/internal/authz"
	"github.com/sooquna/sooquna/internal/tenancy"
)

// Rewards and referrals (specs-v2/50).

func (e *env) loyaltyProgram(change func(p map[string]any)) map[string]any {
	e.t.Helper()
	own := plain(e.ownerID)
	status, p := e.do(own, http.MethodGet, e.store("/loyalty/program"), nil)
	require.Equal(e.t, http.StatusOK, status, "%v", p)
	change(p)
	status, p = e.do(own, http.MethodPut, e.store("/loyalty/program"), p)
	require.Equal(e.t, http.StatusOK, status, "%v", p)
	return p
}

func (e *env) loyaltyCard(customer string) map[string]any {
	e.t.Helper()
	status, c := e.do(plain(e.ownerID), http.MethodGet, e.store("/customers/"+customer+"/loyalty"), nil)
	require.Equal(e.t, http.StatusOK, status, "%v", c)
	return c
}

// ownerCtx is the store as its owner (calling services directly).
func (e *env) ownerCtx() context.Context {
	e.t.Helper()
	ctx := context.Background()
	sc, err := e.svc.AI.Stores.ByID(ctx, e.storeID)
	require.NoError(e.t, err)
	eff, err := e.az.Effective(ctx, e.storeID, e.ownerID)
	require.NoError(e.t, err)
	return authz.WithEffective(tenancy.NewContext(ctx, sc), eff)
}

func points(c map[string]any) (available, pending float64) {
	a, _ := c["account"].(map[string]any)
	if a == nil {
		return 0, 0
	}
	return a["points_available"].(float64), a["points_pending"].(float64)
}

func (e *env) fulfilAll(o map[string]any) {
	e.t.Helper()
	for _, f := range o["fulfillment_orders"].([]any) {
		fo := f.(map[string]any)
		var lines []any
		for _, l := range fo["lines"].([]any) {
			lm := l.(map[string]any)
			lines = append(lines, map[string]any{"line_id": lm["line_id"], "quantity": lm["remaining"]})
		}
		status, out := e.do(plain(e.ownerID), http.MethodPost, e.store("/orders/"+o["id"].(string)+"/fulfillments"),
			map[string]any{"fulfillment_order_id": fo["id"], "lines": lines})
		require.Equal(e.t, http.StatusCreated, status, "%v", out)
	}
}

func (e *env) ledgerOK() {
	e.t.Helper()
	var bad int
	require.NoError(e.t, e.owner.QueryRow(context.Background(), `SELECT count(*) FROM (SELECT a.customer_id FROM loyalty_accounts a
		LEFT JOIN loyalty_transactions t ON t.store_id = a.store_id AND t.customer_id = a.customer_id WHERE a.store_id = $1
		GROUP BY a.customer_id, a.points_available, a.points_pending
		HAVING a.points_available <> coalesce(sum(t.points) FILTER (WHERE t.bucket = 'available'), 0)
		    OR a.points_pending <> coalesce(sum(t.points) FILTER (WHERE t.bucket = 'pending'), 0)) x`, e.storeID).Scan(&bad))
	assert.Zero(e.t, bad, "the ledger sums equal the balances")
}

func TestLoyaltyEarnReleaseRefundAndRedeem(t *testing.T) {
	e := newEnv(t)
	ctx := context.Background()
	own := plain(e.ownerID)
	st := e.stocked("Tee", "100.00", 20)

	// The program: validation first.
	status, p := e.do(own, http.MethodGet, e.store("/loyalty/program"), nil)
	require.Equal(t, http.StatusOK, status)
	assert.Equal(t, false, p["enabled"], "off until turned on")
	p["rewards"] = []any{map[string]any{"id": "r1", "title": "Bad", "kind": "fixed_amount", "points": 500, "value": "abc", "enabled": true}}
	status, out := e.do(own, http.MethodPut, e.store("/loyalty/program"), p)
	assert.Equal(t, http.StatusUnprocessableEntity, status, "%v", out)

	e.loyaltyProgram(func(p map[string]any) {
		p["enabled"] = true
		earn := p["earn"].(map[string]any)
		earn["points_per_unit"], earn["release_after"], earn["return_days"], earn["first_order_bonus"] = 1, "fulfilled", 14, 50
		p["rewards"] = []any{map[string]any{"id": "r1", "title": "25 off", "kind": "fixed_amount", "points": 500, "value": "25.00", "expires_days": 90,
			"enabled": true}}
		p["tiers"] = []any{map[string]any{"key": "gold", "name": "Gold", "threshold": "150.00", "multiplier": 200, "perks": "Double points"}}
		p["tier_rules"] = map[string]any{"basis": "spend", "period_months": 12}
	})

	// A paid order: its points (and the first-order bonus) are pending.
	o := e.draftOrder(st.variant, 2, false) // 200.00, buyer@example.com
	e.drainEvents()
	customer := o["customer"].(map[string]any)["id"].(string)
	av, pe := points(e.loyaltyCard(customer))
	assert.EqualValues(t, 0, av)
	assert.EqualValues(t, 250, pe, "200 for the order + 50 first-order bonus")

	// Fulfilled: available once the return window has passed.
	e.fulfilAll(e.order(o["id"].(string)))
	e.drainEvents()
	require.NoError(t, e.svc.Loyalty.Sweep(ctx))
	_, pe = points(e.loyaltyCard(customer))
	assert.EqualValues(t, 250, pe, "still in the return window")
	e.svc.Loyalty.SetClock(func() time.Time { return time.Now().AddDate(0, 0, 15) })
	require.NoError(t, e.svc.Loyalty.Sweep(ctx))
	card := e.loyaltyCard(customer)
	av, pe = points(card)
	assert.EqualValues(t, 250, av)
	assert.EqualValues(t, 0, pe)
	assert.Equal(t, "gold", card["account"].(map[string]any)["tier"], "200.00 spent reaches Gold")
	e.ledgerOK()

	// Half refunded: half the order's points go back.
	status, out = e.do(own, http.MethodPost, e.store("/orders/"+o["id"].(string)+"/refunds"), map[string]any{"amount": "100.00", "idempotency_key": "lr1"})
	require.Equal(t, http.StatusCreated, status, "%v", out)
	e.drainEvents()
	av, _ = points(e.loyaltyCard(customer))
	assert.EqualValues(t, 150, av, "250 - 100 (half of the order's 200)")
	e.ledgerOK()

	// Gold earns double on the next order.
	o2 := e.draftOrder(st.variant, 1, false)
	e.drainEvents()
	_, pe = points(e.loyaltyCard(customer))
	assert.EqualValues(t, 200, pe, "100.00 at 2×")

	// Staff adjust, then redeem a reward: a single-use code bound to the customer.
	status, out = e.do(own, http.MethodPost, e.store("/customers/"+customer+"/loyalty/adjust"), map[string]any{"points": 400})
	assert.Equal(t, http.StatusUnprocessableEntity, status, "a note is required: %v", out)
	status, out = e.do(own, http.MethodPost, e.store("/customers/"+customer+"/loyalty/adjust"), map[string]any{"points": 400, "note": "Apology"})
	require.Equal(t, http.StatusOK, status, "%v", out)
	status, out = e.do(own, http.MethodPost, e.store("/customers/"+customer+"/loyalty/redeem"), map[string]any{"reward_id": "r1"})
	require.Equal(t, http.StatusCreated, status, "%v", out)
	code := out["code"].(string)
	assert.True(t, strings.HasPrefix(code, "RW-"))
	av, _ = points(e.loyaltyCard(customer))
	assert.EqualValues(t, 50, av, "550 - 500")
	var bound bool
	require.NoError(t, e.owner.QueryRow(ctx, `SELECT customer_id::text = $2 AND max_uses = 1 FROM discount_codes WHERE code = $1`, code, customer).Scan(&bound))
	assert.True(t, bound)
	status, out = e.do(own, http.MethodPost, e.store("/customers/"+customer+"/loyalty/redeem"), map[string]any{"reward_id": "r1"})
	assert.Equal(t, http.StatusUnprocessableEntity, status, "not enough points: %v", out)

	// The code works for its customer only.
	preview := func(customerID string) map[string]any {
		status, out := e.do(own, http.MethodPost, e.store("/discounts/preview"), map[string]any{"lines": []any{map[string]any{"variant_id": st.variant,
			"quantity": 1}}, "codes": []string{code}, "customer_id": customerID})
		require.Equal(t, http.StatusOK, status, "%v", out)
		return out
	}
	assert.Equal(t, "25.00", preview(customer)["discount"])
	assert.Equal(t, "not_eligible_customer", preview(uuid.NewString())["rejected"].([]any)[0].(map[string]any)["reason"])

	// A cancelled order takes back what's left of its points.
	status, out = e.do(own, http.MethodPost, e.store("/orders/"+o2["id"].(string)+"/cancel"), map[string]any{"reason": "customer"})
	require.Equal(t, http.StatusOK, status, "%v", out)
	e.drainEvents()
	_, pe = points(e.loyaltyCard(customer))
	assert.EqualValues(t, 0, pe)
	e.ledgerOK()
	n, err := e.svc.Loyalty.CheckLedger(e.ownerCtx())
	require.NoError(t, err)
	assert.Zero(t, n)

	status, ov := e.do(own, http.MethodGet, e.store("/loyalty/overview"), nil)
	require.Equal(t, http.StatusOK, status, "%v", ov)
	assert.EqualValues(t, 1, ov["members"])
	assert.EqualValues(t, 250, ov["liability"], "50 points at 0.05 each = 2.50")
	status, rep := e.do(own, http.MethodGet, e.store("/analytics/reports/loyalty_liability"), nil)
	require.Equal(t, http.StatusOK, status, "%v", rep)
	for _, k := range []string{"loyalty_members", "loyalty_points", "loyalty_member_sales", "referral_conversions"} {
		status, rep = e.do(own, http.MethodGet, e.store("/analytics/reports/"+k), nil)
		assert.Equal(t, http.StatusOK, status, "%s: %v", k, rep)
	}
	// Segments see points and tiers.
	status, out = e.do(own, http.MethodPost, e.store("/segments"), map[string]any{"name": "Gold", "query": "loyalty_tier = 'gold'"})
	require.Equal(t, http.StatusCreated, status, "%v", out)
}

var reRewardCode = regexp.MustCompile(`RW-[A-Z0-9]+`)
var reFriendCode = regexp.MustCompile(`FR-[A-Z0-9]+`)

func TestLoyaltyAccountPageAndCheckout(t *testing.T) {
	e := newEnv(t)
	e.openStore()
	e.storeSettings()
	variant := e.storeWithStock()
	e.loyaltyProgram(func(p map[string]any) {
		p["enabled"] = true
		p["earn"].(map[string]any)["signup_bonus"] = 600
		p["earn"].(map[string]any)["social"] = map[string]any{"instagram": map[string]any{"url": "https://instagram.com/shop", "points": 25}}
		p["rewards"] = []any{map[string]any{"id": "r1", "title": "20 off", "kind": "fixed_amount", "points": 500, "value": "20.00", "enabled": true}}
	})
	s := e.storefront()
	s.signIn(e, "member@example.com")

	// Joining gives the sign-up bonus, once.
	status, body := s.page("/account/rewards")
	require.Equal(t, http.StatusOK, status, body)
	assert.Contains(t, body, "600")
	status, body = s.page("/account/rewards")
	require.Equal(t, http.StatusOK, status)
	assert.Contains(t, body, "600", "still 600, not 1200")
	status, body = s.page("/account")
	require.Equal(t, http.StatusOK, status)
	assert.Contains(t, body, `href="/account/rewards"`, "the account nav links to rewards while the program is on")

	// A social follow, once.
	res, _ := s.do(http.MethodPost, "/account/rewards", "application/x-www-form-urlencoded", strings.NewReader("action=social&network=instagram"))
	assert.Equal(t, http.StatusSeeOther, res.StatusCode)
	assert.Equal(t, "https://instagram.com/shop", res.Header.Get("Location"))
	s.do(http.MethodPost, "/account/rewards", "application/x-www-form-urlencoded", strings.NewReader("action=social&network=instagram"))

	// Redeem at checkout: the reward becomes a code on the checkout.
	s.json(http.MethodPost, "/cart/add.js", map[string]any{"id": variant, "quantity": 1})
	res, _ = s.do(http.MethodGet, "/checkout", "", nil)
	token := tokenRe.FindStringSubmatch(res.Header.Get("Location"))[1]
	status, view := s.api(http.MethodPatch, token, "", map[string]any{"redeem_reward": "r1"})
	require.Equal(t, http.StatusOK, status, "%v", view)
	html, _ := view["html"].(map[string]any)
	joined := ""
	for _, v := range html {
		joined += v.(string)
	}
	assert.Regexp(t, reRewardCode, joined, "the code is applied")
	var avail int64
	require.NoError(t, e.owner.QueryRow(context.Background(), `SELECT points_available FROM loyalty_accounts WHERE store_id = $1`, e.storeID).Scan(&avail))
	assert.EqualValues(t, 125, avail, "600 + 25 - 500")
	status, view = s.api(http.MethodPatch, token, "", map[string]any{"redeem_reward": "r1"})
	assert.Equal(t, http.StatusUnprocessableEntity, status, "not enough points left: %v", view)

	// The storefront shows the rewards button and Liquid sees the points.
	status, body = s.page("/")
	require.Equal(t, http.StatusOK, status)
	assert.Contains(t, body, "sooquna-rewards")
	assert.Contains(t, body, "125")

	// The product page's Rewards points block: what the product earns (QAR 50 × 1 point a riyal) and the balance.
	status, body = s.page("/products/checkout-tee")
	require.Equal(t, http.StatusOK, status)
	assert.Contains(t, body, "Earn 50 points with this purchase")
	assert.Contains(t, body, `data-text="Earn {points} points with this purchase"`, "the template the script fills on a variant change")
	assert.Contains(t, body, "You have 125 points")
	assert.Contains(t, body, "loyalty-points.js")
}

func TestLoyaltyReferrals(t *testing.T) {
	e := newEnv(t)
	e.openStore()
	ctx := context.Background()
	own := plain(e.ownerID)
	st := e.stocked("Tee", "100.00", 20)
	e.loyaltyProgram(func(p map[string]any) {
		p["enabled"] = true
		p["earn"].(map[string]any)["return_days"] = 0
		p["referral"] = map[string]any{"enabled": true, "friend_kind": "percentage", "friend_value": "10", "referrer_points": 300, "monthly_cap": 5}
	})
	// The referrer: a customer with an account (their first order).
	o := e.draftOrder(st.variant, 1, false) // buyer@example.com
	e.drainEvents()
	referrer := o["customer"].(map[string]any)["id"].(string)
	code := e.loyaltyCard(referrer)["account"].(map[string]any)["referral_code"].(string)
	_, err := e.owner.Exec(ctx, `UPDATE customers SET phone = '+97455500111' WHERE id = $1`, referrer)
	require.NoError(t, err)

	s := e.storefront()
	status, body := s.page("/r/" + code)
	require.Equal(t, http.StatusOK, status, body)
	assert.Contains(t, body, "10%")
	status, _ = s.page("/r/NOSUCH1")
	assert.Equal(t, http.StatusNotFound, status)
	form := func(email string) (int, string) {
		res, b := s.do(http.MethodPost, "/r/"+code, "application/x-www-form-urlencoded", strings.NewReader("email="+email))
		return res.StatusCode, string(b)
	}
	status, _ = form("buyer@example.com")
	assert.Equal(t, http.StatusUnprocessableEntity, status, "self-referral")
	status, body = form("friend@example.com")
	require.Equal(t, http.StatusOK, status, body)
	friendCode := reFriendCode.FindString(body)
	require.NotEmpty(t, friendCode)
	_, again := form("friend@example.com")
	assert.Contains(t, again, friendCode, "the same code again")

	// The friend orders (a different phone): the referrer is rewarded once
	// the order is complete.
	friendOrder := func(email, phone string) map[string]any {
		status, d := e.do(own, http.MethodPost, e.store("/draft-orders"), map[string]any{"email": email, "phone": phone,
			"lines": []any{map[string]any{"variant_id": st.variant, "quantity": 1}}})
		require.Equal(t, http.StatusCreated, status, "%v", d)
		status, o := e.do(own, http.MethodPost, e.store("/draft-orders/"+d["id"].(string)+"/complete"), map[string]any{"payment_pending": false})
		require.Equal(t, http.StatusOK, status, "%v", o)
		e.drainEvents()
		e.fulfilAll(e.order(o["id"].(string)))
		e.drainEvents()
		require.NoError(t, e.svc.Loyalty.Sweep(context.Background()))
		return o
	}
	friendOrder("friend@example.com", "+97455500999")
	av, _ := points(e.loyaltyCard(referrer))
	assert.EqualValues(t, 300, av, "300 for the referral (their own order's 100 is still pending)")

	// A "friend" with the referrer's phone is held for review.
	status, body = form("cousin@example.com")
	require.Equal(t, http.StatusOK, status, body)
	friendOrder("cousin@example.com", "+974 5550 0111")
	status, list := e.do(own, http.MethodGet, e.store("/loyalty/referrals?status=flagged"), nil)
	require.Equal(t, http.StatusOK, status, "%v", list)
	require.Len(t, list["data"], 1)
	held := list["data"].([]any)[0].(map[string]any)
	assert.Contains(t, held["fraud_flags"], "same_phone")
	av, _ = points(e.loyaltyCard(referrer))
	assert.EqualValues(t, 300, av, "withheld")
	status, _ = e.do(own, http.MethodPost, e.store("/loyalty/referrals/"+held["id"].(string)+"/approve"), nil)
	require.Equal(t, http.StatusNoContent, status)
	av, _ = points(e.loyaltyCard(referrer))
	assert.EqualValues(t, 600, av, "approved and paid")
	e.ledgerOK()
}
