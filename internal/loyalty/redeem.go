package loyalty

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/sooquna/sooquna/internal/checkout"
	"github.com/sooquna/sooquna/internal/discounts"
	"github.com/sooquna/sooquna/internal/platform/db"
	"github.com/sooquna/sooquna/internal/platform/money"
)

// Redemption (specs-v2/50 §1): points for a single-use discount code bound
// to the customer, in their account or straight into their checkout.

// Redeemed is a reward the customer took.
type Redeemed struct {
	Code    string    `json:"code"`
	Reward  string    `json:"reward"`
	Points  int64     `json:"points"`
	Used    bool      `json:"used"`
	Expires time.Time `json:"expires_at"`
	At      time.Time `json:"redeemed_at"`
}

// available: the rewards a customer can see (enabled, their tier allows).
func (p Program) available(a Account) []Reward {
	var out []Reward
	for _, r := range p.Rewards {
		if !r.Enabled {
			continue
		}
		if r.MinTier != "" && p.tierRank(a.Tier) < p.tierRank(r.MinTier) {
			continue
		}
		out = append(out, r)
	}
	return out
}

func (r Reward) title(lang string) string {
	if strings.HasPrefix(lang, "ar") && r.TitleAR != "" {
		return r.TitleAR
	}
	return r.Title
}

// redeem spends points on a reward and returns its code, in tx.
func (s *Service) redeem(ctx context.Context, tx db.TenantTx, customer uuid.UUID, rewardID, actor string) (string, error) {
	p, err := programIn(ctx, tx)
	if err != nil {
		return "", err
	}
	if !p.Enabled {
		return "", ErrOff
	}
	a, err := s.ensureAccount(ctx, tx, customer)
	if err != nil {
		return "", err
	}
	var r Reward
	found := false
	for _, x := range p.available(a) {
		if x.ID == rewardID {
			r, found = x, true
		}
	}
	if !found {
		return "", ErrNoReward
	}
	if a.Available < r.Points {
		return "", ErrNotEnough
	}
	typ, in := rewardDiscount(r)
	code, err := s.discounts.IssueReward(ctx, tx, discounts.RewardInput{Key: "loyalty:" + r.ID, Title: r.Title, Type: typ, Input: in,
		CustomerID: customer, TTL: time.Duration(r.ExpiresDays) * 24 * time.Hour, Prefix: "RW-"})
	if err != nil {
		return "", err
	}
	if _, err := s.post(ctx, tx, Txn{CustomerID: customer, Kind: "redeem", Bucket: "available", Points: -r.Points, Source: "reward", RewardID: r.ID,
		RewardCode: code, Actor: actor, Note: r.Title}); err != nil {
		return "", err
	}
	return code, nil
}

// redeemedIn lists a customer's reward codes (newest first).
func (s *Service) redeemedIn(ctx context.Context, tx db.TenantTx, customer uuid.UUID) ([]Redeemed, error) {
	rows, err := tx.Query(ctx, `SELECT t.reward_code, t.note, -t.points, t.created_at, coalesce(c.usage_count > 0, false), coalesce(c.expires_at, t.created_at)
		FROM loyalty_transactions t LEFT JOIN discount_codes c ON c.store_id = t.store_id AND c.code = t.reward_code
		WHERE t.customer_id = $1 AND t.kind = 'redeem' AND t.reward_code IS NOT NULL ORDER BY t.created_at DESC LIMIT 50`, customer)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Redeemed{}
	for rows.Next() {
		var r Redeemed
		if err := rows.Scan(&r.Code, &r.Reward, &r.Points, &r.At, &r.Used, &r.Expires); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// ---------- checkout (checkout.Loyalty) ----------

// CheckoutView: the points a signed-in buyer has, what this order earns,
// and the rewards they can use now.
func (s *Service) CheckoutView(ctx context.Context, tx db.TenantTx, customer *uuid.UUID, earnBase int64, currency, lang string) (*checkout.LoyaltyView, error) {
	p, err := programIn(ctx, tx)
	if err != nil || !p.Enabled {
		return nil, err
	}
	v := &checkout.LoyaltyView{Name: p.Name, PointsName: p.pointsName(lang), Rewards: []checkout.LoyaltyReward{}}
	mult := int64(100)
	if customer != nil {
		a, err := accountIn(ctx, tx, *customer, false)
		switch {
		case err == nil:
			v.Member, v.Points = true, a.Available
			mult = p.multiplier(a)
			for _, r := range p.available(a) {
				v.Rewards = append(v.Rewards, checkout.LoyaltyReward{ID: r.ID, Title: r.title(lang), Points: r.Points, Affordable: a.Available >= r.Points})
			}
		case !errors.Is(err, ErrNoAccount):
			return nil, err
		}
		v.SignedIn = true
	}
	if currency == current(ctx).Currency {
		f := orderFacts{subtotal: earnBase, currency: currency}
		v.Earn = p.pointsFor(p.earnBase(f), currency, mult)
	}
	return v, nil
}

// RedeemAtCheckout spends points on a reward and returns the code to apply.
func (s *Service) RedeemAtCheckout(ctx context.Context, tx db.TenantTx, customer uuid.UUID, rewardID string) (string, error) {
	return s.redeem(ctx, tx, customer, rewardID, "checkout")
}

// pointValue is what one point is worth (minor units), from the best fixed
// amount reward: the points liability report and the account page.
func (p Program) pointValue(currency string) float64 {
	best := 0.0
	for _, r := range p.Rewards {
		if r.Kind != "fixed_amount" || r.Points <= 0 {
			continue
		}
		m, err := money.Parse(r.Value, currency)
		if err != nil {
			continue
		}
		if v := float64(m.Amount) / float64(r.Points); v > best {
			best = v
		}
	}
	return best
}
