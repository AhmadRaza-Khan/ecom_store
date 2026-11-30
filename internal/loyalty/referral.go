package loyalty

import (
	"context"
	"encoding/json"
	"errors"
	"net/netip"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sooquna/sooquna/internal/audit"
	"github.com/sooquna/sooquna/internal/authz"
	"github.com/sooquna/sooquna/internal/discounts"
	"github.com/sooquna/sooquna/internal/outbox"
	"github.com/sooquna/sooquna/internal/platform/db"
	"github.com/sooquna/sooquna/internal/platform/errs"
	"github.com/sooquna/sooquna/internal/platform/ids"
)

// Referrals (specs-v2/50 §2): a customer shares their link; the friend
// gets a discount on their first order; the referrer gets points once that
// order is past its return window. Self-referrals and a friend with the
// referrer's phone, email or address are held for review; a cap limits
// rewards per referrer per 30 days.

type ReferralRow struct {
	ID              uuid.UUID  `json:"id"`
	ReferrerID      uuid.UUID  `json:"referrer_customer_id"`
	ReferrerName    string     `json:"referrer_name"`
	RefereeID       *uuid.UUID `json:"referee_customer_id"`
	RefereeName     string     `json:"referee_name"`
	RefereeOrderID  *uuid.UUID `json:"referee_order_id"`
	Status          string     `json:"status"`
	FraudFlags      []string   `json:"fraud_flags"`
	RewardPoints    int64      `json:"reward_points"`
	RewardIssuedAt  *time.Time `json:"reward_issued_at"`
	CreatedAt       time.Time  `json:"created_at"`
	RefereeOrderRef string     `json:"referee_order_name,omitempty"`
}

var (
	ErrReferralOff  = errs.NotFound("referral_not_found", "This referral link isn't valid.")
	ErrSelfReferral = errs.Invalid("self_referral", "You can't use your own referral link.")
	ErrNotNew       = errs.Invalid("not_a_new_customer", "Referral discounts are for a first order. You've ordered from this store before.")
)

func friendReward(p Program) Reward {
	return Reward{ID: "referral", Title: p.Name, Kind: p.Referral.FriendKind, Value: p.Referral.FriendValue, MinOrder: p.Referral.FriendMinOrder,
		ExpiresDays: 60, Combines: false}
}

// JoinByReferral gives a friend their discount code: the referral link's
// page sends their email. It returns the code (the same one again for a
// friend who already joined).
func (s *Service) JoinByReferral(ctx context.Context, code, email string, ip netip.Addr) (string, error) {
	ctx = system(ctx, current(ctx).ID)
	var out string
	err := s.inStore(ctx, func(tx db.TenantTx) error {
		p, err := programIn(ctx, tx)
		if err != nil {
			return err
		}
		if !p.Enabled || !p.Referral.Enabled {
			return ErrReferralOff
		}
		var referrer uuid.UUID
		err = tx.QueryRow(ctx, `SELECT customer_id FROM loyalty_accounts WHERE referral_code = $1`, strings.ToUpper(strings.TrimSpace(code))).Scan(&referrer)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrReferralOff
		}
		if err != nil {
			return err
		}
		friend, _, err := s.customers.EnsureByEmail(ctx, tx, email, "referral")
		if err != nil {
			return err
		}
		if friend == referrer {
			return ErrSelfReferral
		}
		var existing string
		err = tx.QueryRow(ctx, `SELECT coalesce(friend_code, '') FROM referrals WHERE referee_customer_id = $1`, friend).Scan(&existing)
		if err == nil {
			if existing == "" {
				return ErrNotNew
			}
			out = existing
			return nil
		}
		if !errors.Is(err, pgx.ErrNoRows) {
			return err
		}
		var orders int64
		if err := tx.QueryRow(ctx, `SELECT count(*) FROM orders WHERE customer_id = $1 AND NOT is_sample`, friend).Scan(&orders); err != nil {
			return err
		}
		if orders > 0 {
			return ErrNotNew
		}
		r := friendReward(p)
		typ, in := rewardDiscount(r)
		if out, err = s.discounts.IssueReward(ctx, tx, discounts.RewardInput{Key: "loyalty:referral", Title: r.Title, Type: typ, Input: in,
			CustomerID: friend, TTL: time.Duration(r.ExpiresDays) * 24 * time.Hour, Prefix: "FR-"}); err != nil {
			return err
		}
		var ipv *netip.Addr
		if ip.IsValid() {
			ipv = &ip
		}
		id := ids.New()
		if _, err := tx.Exec(ctx, `INSERT INTO referrals (store_id, id, referrer_customer_id, referee_customer_id, referee_email, friend_code, ip)
			VALUES ($1, $2, $3, $4, $5, $6, $7)`, tx.StoreID(), id, referrer, friend, strings.TrimSpace(email), out, ipv); err != nil {
			return err
		}
		return s.events.Emit(ctx, tx, "referral.created", outbox.Resource{Type: "referral", ID: id.String()},
			map[string]any{"referrer_customer_id": referrer.String(), "referee_customer_id": friend.String()})
	})
	return out, err
}

func normPhone(p string) string {
	var b strings.Builder
	for _, r := range p {
		if r >= '0' && r <= '9' {
			b.WriteRune(r)
		}
	}
	s := b.String()
	if len(s) > 8 {
		s = s[len(s)-8:] // the subscriber number, whatever the prefix
	}
	return s
}

type addr struct {
	Address1 string `json:"address1"`
	City     string `json:"city"`
}

func (a addr) key() string {
	return strings.ToLower(strings.Join(strings.Fields(a.Address1+" "+a.City), " "))
}

// referralOrdered: a referred friend's first paid order. The fraud checks
// run here: the order's contact and address against the referrer's.
func (s *Service) referralOrdered(ctx context.Context, tx db.TenantTx, customer, orderID uuid.UUID, f orderFacts) error {
	var id, referrer uuid.UUID
	err := tx.QueryRow(ctx, `SELECT id, referrer_customer_id FROM referrals WHERE referee_customer_id = $1 AND status = 'invited' FOR UPDATE`,
		customer).Scan(&id, &referrer)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	var rEmail, rPhone string
	if err := tx.QueryRow(ctx, `SELECT coalesce(email::text, ''), coalesce(phone, '') FROM customers WHERE id = $1`, referrer).Scan(&rEmail, &rPhone); err != nil {
		return err
	}
	flags := []string{}
	if referrer == customer {
		flags = append(flags, "self")
	}
	if rEmail != "" && strings.EqualFold(rEmail, f.email) {
		flags = append(flags, "same_email")
	}
	if p := normPhone(f.phone); p != "" && p == normPhone(rPhone) {
		flags = append(flags, "same_phone")
	}
	var a addr
	if len(f.address) > 0 && json.Unmarshal(f.address, &a) == nil && a.key() != "" {
		rows, err := tx.Query(ctx, `SELECT address1, city FROM customer_addresses WHERE customer_id = $1
			UNION SELECT coalesce(shipping_address->>'address1', ''), coalesce(shipping_address->>'city', '') FROM orders WHERE customer_id = $1`, referrer)
		if err != nil {
			return err
		}
		list, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (addr, error) {
			var x addr
			return x, r.Scan(&x.Address1, &x.City)
		})
		if err != nil {
			return err
		}
		for _, x := range list {
			if x.key() == a.key() {
				flags = append(flags, "same_address")
				break
			}
		}
	}
	status := "ordered"
	if len(flags) > 0 {
		status = "flagged"
	}
	raw, _ := json.Marshal(flags)
	if _, err := tx.Exec(ctx, `UPDATE referrals SET referee_order_id = $2, status = $3, fraud_flags = $4 WHERE id = $1`, id, orderID, status, raw); err != nil {
		return err
	}
	return s.events.Emit(ctx, tx, "referral.updated", outbox.Resource{Type: "referral", ID: id.String()}, map[string]any{"status": status})
}

// referralReward pays the referrer once the friend's order is past its
// return window (its points released).
func (s *Service) referralReward(ctx context.Context, tx db.TenantTx, orderID uuid.UUID) error {
	var id uuid.UUID
	err := tx.QueryRow(ctx, `SELECT id FROM referrals WHERE referee_order_id = $1 AND status = 'ordered' FOR UPDATE`, orderID).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	return s.payReferral(ctx, tx, id, false)
}

func (s *Service) payReferral(ctx context.Context, tx db.TenantTx, id uuid.UUID, approved bool) error {
	p, err := programIn(ctx, tx)
	if err != nil {
		return err
	}
	var referrer uuid.UUID
	if err := tx.QueryRow(ctx, `SELECT referrer_customer_id FROM referrals WHERE id = $1`, id).Scan(&referrer); err != nil {
		return err
	}
	if !approved && p.Referral.MonthlyCap > 0 {
		var n int
		if err := tx.QueryRow(ctx, `SELECT count(*) FROM referrals WHERE referrer_customer_id = $1 AND status = 'rewarded'
			AND reward_issued_at > now() - interval '30 days'`, referrer).Scan(&n); err != nil {
			return err
		}
		if n >= p.Referral.MonthlyCap {
			_, err := tx.Exec(ctx, `UPDATE referrals SET status = 'flagged', fraud_flags = fraud_flags || '["cap"]' WHERE id = $1`, id)
			return err
		}
	}
	if _, err := s.ensureAccount(ctx, tx, referrer); err != nil {
		return err
	}
	pts := p.Referral.ReferrerPoints
	if _, err := s.post(ctx, tx, Txn{CustomerID: referrer, Kind: "earn", Bucket: "available", Points: pts, Source: "referral",
		SourceKey: "referral:" + id.String(), ReferralID: &id}); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `UPDATE referrals SET status = 'rewarded', reward_points = $2, reward_issued_at = now() WHERE id = $1`, id, pts); err != nil {
		return err
	}
	if err := s.events.Emit(ctx, tx, "referral.updated", outbox.Resource{Type: "referral", ID: id.String()}, map[string]any{"status": "rewarded"}); err != nil {
		return err
	}
	if err := s.updateTier(ctx, tx, referrer, true); err != nil {
		return err
	}
	return s.email(ctx, tx, referrer, "loyalty_referral_reward", "referral:"+id.String(), map[string]string{"points": itoa(pts)})
}

// referralVoided: the friend's order was cancelled or fully refunded.
func (s *Service) referralVoided(ctx context.Context, tx db.TenantTx, orderID uuid.UUID) error {
	_, err := tx.Exec(ctx, `UPDATE referrals SET status = 'cancelled' WHERE referee_order_id = $1 AND status IN ('ordered', 'flagged')`, orderID)
	return err
}

// Referrals lists the store's referrals (newest first; status filters).
func (s *Service) Referrals(ctx context.Context, status string) ([]ReferralRow, error) {
	if err := authz.Require(ctx, authz.LoyaltyManage); err != nil {
		return nil, err
	}
	var out []ReferralRow
	err := s.inStore(ctx, func(tx db.TenantTx) error {
		rows, err := tx.Query(ctx, `SELECT r.id, r.referrer_customer_id, trim(coalesce(a.first_name, '') || ' ' || coalesce(a.last_name, '')),
			r.referee_customer_id, trim(coalesce(b.first_name, '') || ' ' || coalesce(b.last_name, '')), r.referee_order_id, r.status, r.fraud_flags,
			r.reward_points, r.reward_issued_at, r.created_at, coalesce(o.name, '')
			FROM referrals r LEFT JOIN customers a ON a.store_id = r.store_id AND a.id = r.referrer_customer_id
			LEFT JOIN customers b ON b.store_id = r.store_id AND b.id = r.referee_customer_id
			LEFT JOIN orders o ON o.store_id = r.store_id AND o.id = r.referee_order_id
			WHERE ($1 = '' OR r.status = $1) ORDER BY r.created_at DESC LIMIT 200`, status)
		if err != nil {
			return err
		}
		out, err = pgx.CollectRows(rows, func(r pgx.CollectableRow) (ReferralRow, error) {
			var x ReferralRow
			var flags []byte
			err := r.Scan(&x.ID, &x.ReferrerID, &x.ReferrerName, &x.RefereeID, &x.RefereeName, &x.RefereeOrderID, &x.Status, &flags, &x.RewardPoints,
				&x.RewardIssuedAt, &x.CreatedAt, &x.RefereeOrderRef)
			x.FraudFlags = []string{}
			_ = json.Unmarshal(flags, &x.FraudFlags)
			return x, err
		})
		return err
	})
	if out == nil {
		out = []ReferralRow{}
	}
	return out, err
}

// ReviewReferral approves a held referral (the referrer is rewarded once
// the order is past its return window) or rejects it.
func (s *Service) ReviewReferral(ctx context.Context, id uuid.UUID, approve bool) error {
	if err := authz.Require(ctx, authz.LoyaltyManage); err != nil {
		return err
	}
	return s.inStore(ctx, func(tx db.TenantTx) error {
		var status string
		var order *uuid.UUID
		err := tx.QueryRow(ctx, `SELECT status, referee_order_id FROM referrals WHERE id = $1 FOR UPDATE`, id).Scan(&status, &order)
		if errors.Is(err, pgx.ErrNoRows) {
			return errs.NotFound("referral_not_found", "Referral not found.")
		}
		if err != nil {
			return err
		}
		if status != "flagged" {
			return errs.Conflict("referral_not_held", "Only held referrals can be reviewed.")
		}
		action := "loyalty.referral_rejected"
		if approve {
			action = "loyalty.referral_approved"
			var released bool
			if order != nil {
				if err := tx.QueryRow(ctx, `SELECT NOT EXISTS (SELECT 1 FROM loyalty_transactions WHERE order_id = $1 AND kind = 'pending' AND NOT released)`,
					*order).Scan(&released); err != nil {
					return err
				}
			}
			if released && order != nil {
				if err := s.payReferral(ctx, tx, id, true); err != nil {
					return err
				}
			} else if _, err := tx.Exec(ctx, `UPDATE referrals SET status = 'ordered' WHERE id = $1`, id); err != nil {
				return err
			}
		} else if _, err := tx.Exec(ctx, `UPDATE referrals SET status = 'rejected' WHERE id = $1`, id); err != nil {
			return err
		}
		return audit.Write(ctx, tx, audit.Entry{Action: action, ResourceType: "referral", ResourceID: id.String()})
	})
}

func itoa(n int64) string {
	b, _ := json.Marshal(n)
	return string(b)
}
