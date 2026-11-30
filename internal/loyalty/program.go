// Package loyalty is the store's points program and referrals
// (specs-v2/50): points earned on orders and actions, pending until the
// order can no longer be returned; rewards redeemed for single-use discount
// codes bound to the customer (in their account or at checkout); tiers with
// earn multipliers; points expiry; referrals with fraud checks.
package loyalty

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sooquna/sooquna/internal/audit"
	"github.com/sooquna/sooquna/internal/authz"
	"github.com/sooquna/sooquna/internal/discounts"
	"github.com/sooquna/sooquna/internal/platform/db"
	"github.com/sooquna/sooquna/internal/platform/errs"
	"github.com/sooquna/sooquna/internal/platform/money"
)

// EarnRules: how points are earned.
type EarnRules struct {
	PointsName      string            `json:"points_name"`       // "points" (shown to customers); Arabic in PointsNameAR
	PointsNameAR    string            `json:"points_name_ar"`    //
	PointsPerUnit   int64             `json:"points_per_unit"`   // per 1 unit of the store currency spent
	Rounding        string            `json:"rounding"`          // floor | round | ceil
	IncludeShipping bool              `json:"include_shipping"`  // shipping earns too
	IncludeTax      bool              `json:"include_tax"`       // tax earns too
	ReleaseAfter    string            `json:"release_after"`     // fulfilled | delivered
	ReturnDays      int               `json:"return_days"`       // then this many days (the return window)
	SignupBonus     int64             `json:"signup_bonus"`      // joining (signing in to their rewards)
	FirstOrderBonus int64             `json:"first_order_bonus"` // with the first order's points
	BirthdayBonus   int64             `json:"birthday_bonus"`    // each year, on the birthday they gave
	ReviewBonus     int64             `json:"review_bonus"`      // a published product review
	Social          map[string]Social `json:"social"`            // instagram, tiktok, x, facebook, snapchat, youtube
}

// Social: points for following the store (honour based, once per network).
type Social struct {
	URL    string `json:"url"`
	Points int64  `json:"points"`
}

// Reward is one entry of the rewards catalog.
type Reward struct {
	ID          string     `json:"id"`
	Title       string     `json:"title"`
	TitleAR     string     `json:"title_ar,omitempty"`
	Kind        string     `json:"kind"` // fixed_amount | percentage | free_shipping | free_product
	Points      int64      `json:"points"`
	Value       string     `json:"value,omitempty"`      // amount ("25.00") or percent ("10")
	VariantID   *uuid.UUID `json:"variant_id,omitempty"` // free_product
	MinOrder    string     `json:"min_order,omitempty"`  // minimum order to use the code
	ExpiresDays int        `json:"expires_days"`         // the code is valid this long
	Combines    bool       `json:"combines"`             // combines with other discounts
	Enabled     bool       `json:"enabled"`
	MinTier     string     `json:"min_tier,omitempty"` // exclusive to a tier and above
}

// Tier is a VIP level.
type Tier struct {
	Key          string `json:"key"`
	Name         string `json:"name"`
	NameAR       string `json:"name_ar,omitempty"`
	Threshold    string `json:"threshold"`  // spend (an amount) or points, by the program's basis
	Multiplier   int64  `json:"multiplier"` // percent: 125 earns 1.25×
	Perks        string `json:"perks"`      // shown to customers
	PerksAR      string `json:"perks_ar,omitempty"`
	FreeShipping bool   `json:"free_shipping"` // shown; set up as a discount for the tier's segment
}

// TierRules: what tiers are measured on, and over what period.
type TierRules struct {
	Basis        string `json:"basis"`         // spend | points
	PeriodMonths int    `json:"period_months"` // 0 = lifetime; else the last N months, renewed yearly
}

// Expiry: unused points expire after months without activity.
type Expiry struct {
	InactiveMonths int `json:"inactive_months"` // 0 = never
	ReminderDays   int `json:"reminder_days"`   // warn this long before
}

// Referral: give your friends a discount, get points when they order.
type Referral struct {
	Enabled        bool   `json:"enabled"`
	FriendKind     string `json:"friend_kind"`  // fixed_amount | percentage
	FriendValue    string `json:"friend_value"` // "20.00" or "10"
	FriendMinOrder string `json:"friend_min_order,omitempty"`
	ReferrerPoints int64  `json:"referrer_points"`
	MonthlyCap     int    `json:"monthly_cap"` // rewards per referrer per 30 days (0 = no cap)
}

// Launcher: the storefront's rewards button.
type Launcher struct {
	Enabled  bool   `json:"enabled"`
	Position string `json:"position"` // start | end (bottom corner)
}

type Program struct {
	Enabled   bool       `json:"enabled"`
	Name      string     `json:"name"`
	Earn      EarnRules  `json:"earn"`
	Rewards   []Reward   `json:"rewards"`
	Tiers     []Tier     `json:"tiers"`
	TierRules TierRules  `json:"tier_rules"`
	Expiry    Expiry     `json:"expiry"`
	Referral  Referral   `json:"referral"`
	Launcher  Launcher   `json:"launcher"`
	Version   int        `json:"version"`
	UpdatedAt *time.Time `json:"updated_at"`
}

// Default is a sensible starting program (off until the merchant turns it on).
func Default() Program {
	return Program{Name: "Rewards", Earn: EarnRules{PointsName: "points", PointsNameAR: "نقاط", PointsPerUnit: 1, Rounding: "floor",
		ReleaseAfter: "fulfilled", ReturnDays: 14, SignupBonus: 100, Social: map[string]Social{}},
		Rewards:   []Reward{{ID: "r1", Title: "Discount", Kind: "fixed_amount", Points: 500, Value: "25.00", ExpiresDays: 90, Enabled: true}},
		Tiers:     []Tier{},
		TierRules: TierRules{Basis: "spend", PeriodMonths: 12},
		Expiry:    Expiry{InactiveMonths: 12, ReminderDays: 14},
		Referral:  Referral{FriendKind: "percentage", FriendValue: "10", ReferrerPoints: 250, MonthlyCap: 10},
		Launcher:  Launcher{Enabled: true, Position: "end"}}
}

var (
	ErrOff       = errs.Invalid("loyalty_off", "The rewards program isn't on.")
	ErrNoReward  = errs.NotFound("reward_not_found", "That reward isn't available.")
	ErrNotEnough = errs.Invalid("not_enough_points", "You don't have enough points for this reward yet.")
	ErrVersion   = errs.Conflict("version_conflict", "This was changed by someone else. Reload to see their changes.")
	socials      = []string{"instagram", "tiktok", "x", "facebook", "snapchat", "youtube"}
	reRewardID   = regexp.MustCompile(`^[a-z0-9_-]{1,40}$`)
)

func fieldErr(field, msg string) error {
	return errs.Invalid("invalid_program", msg, errs.FieldError{Field: field, Code: "invalid", Message: msg})
}

func programIn(ctx context.Context, tx db.TenantTx) (Program, error) {
	p := Default()
	var earn, rewards, tiers, expiry, referral, launcher []byte
	var at time.Time
	var name string
	err := tx.QueryRow(ctx, `SELECT enabled, name, earn_rules, rewards, tiers, expiry, referral, launcher, version, updated_at FROM loyalty_programs`).
		Scan(&p.Enabled, &name, &earn, &rewards, &tiers, &expiry, &referral, &launcher, &p.Version, &at)
	if errors.Is(err, pgx.ErrNoRows) {
		return p, nil
	}
	if err != nil {
		return p, err
	}
	if name != "" {
		p.Name = name
	}
	p.UpdatedAt = &at
	var rules struct {
		EarnRules
		TierRules *TierRules `json:"tier_rules"`
	}
	rules.EarnRules = p.Earn
	_ = json.Unmarshal(earn, &rules)
	p.Earn = rules.EarnRules
	if rules.TierRules != nil {
		p.TierRules = *rules.TierRules
	}
	p.Rewards, p.Tiers = []Reward{}, []Tier{}
	_ = json.Unmarshal(rewards, &p.Rewards)
	_ = json.Unmarshal(tiers, &p.Tiers)
	_ = json.Unmarshal(expiry, &p.Expiry)
	_ = json.Unmarshal(referral, &p.Referral)
	_ = json.Unmarshal(launcher, &p.Launcher)
	if p.Earn.Social == nil {
		p.Earn.Social = map[string]Social{}
	}
	return p, nil
}

// Program returns the store's program (the default until saved).
func (s *Service) Program(ctx context.Context) (Program, error) {
	var p Program
	err := s.inStore(ctx, func(tx db.TenantTx) error {
		var err error
		p, err = programIn(ctx, tx)
		return err
	})
	return p, err
}

// rewardDiscount turns a reward into its discount (type and input).
func rewardDiscount(r Reward) (string, discounts.Input) {
	in := discounts.Input{Method: "code", Title: r.Title}
	if r.Combines {
		in.CombinesWith.Order, in.CombinesWith.Product, in.CombinesWith.Shipping = true, true, true
	}
	if r.MinOrder != "" {
		in.MinRequirement = discounts.MinRequirement{Type: "amount", Amount: r.MinOrder}
	} else {
		in.MinRequirement = discounts.MinRequirement{Type: "none"}
	}
	switch r.Kind {
	case "free_shipping":
		in.Shipping = discounts.ShippingView{} // every country
		return "shipping", in
	case "free_product":
		in.ValueType, in.Value = "percentage", "100"
		if r.VariantID != nil {
			in.AppliesTo = discounts.Items{VariantIDs: []uuid.UUID{*r.VariantID}, OncePerOrder: true}
		}
		return "product", in
	case "percentage":
		in.ValueType, in.Value = "percentage", r.Value
		in.AppliesTo = discounts.Items{All: true}
		return "order", in
	default:
		in.ValueType, in.Value = "fixed_amount", r.Value
		in.AppliesTo = discounts.Items{All: true}
		return "order", in
	}
}

func (p *Program) clean(ctx context.Context, tx db.TenantTx, disc *discounts.Service, currency string) error {
	p.Name = strings.TrimSpace(p.Name)
	if p.Name == "" || utf8.RuneCountInString(p.Name) > 60 {
		return fieldErr("name", "Name the program (60 characters at most).")
	}
	e := &p.Earn
	e.PointsName, e.PointsNameAR = strings.TrimSpace(e.PointsName), strings.TrimSpace(e.PointsNameAR)
	if e.PointsName == "" {
		e.PointsName = "points"
	}
	if utf8.RuneCountInString(e.PointsName) > 30 || utf8.RuneCountInString(e.PointsNameAR) > 30 {
		return fieldErr("earn.points_name", "Keep the points' name under 30 characters.")
	}
	if e.PointsPerUnit < 0 || e.PointsPerUnit > 1000 {
		return fieldErr("earn.points_per_unit", "Give 0 to 1,000 points per unit spent.")
	}
	if !slices.Contains([]string{"floor", "round", "ceil"}, e.Rounding) {
		return fieldErr("earn.rounding", "Choose how points are rounded.")
	}
	if e.ReleaseAfter != "fulfilled" && e.ReleaseAfter != "delivered" {
		return fieldErr("earn.release_after", "Points become available after fulfilment or delivery.")
	}
	if e.ReturnDays < 0 || e.ReturnDays > 365 {
		return fieldErr("earn.return_days", "Wait 0 to 365 days.")
	}
	for k, v := range map[string]int64{"signup_bonus": e.SignupBonus, "first_order_bonus": e.FirstOrderBonus, "birthday_bonus": e.BirthdayBonus,
		"review_bonus": e.ReviewBonus} {
		if v < 0 || v > 1_000_000 {
			return fieldErr("earn."+k, "Give 0 to 1,000,000 points.")
		}
	}
	if e.Social == nil {
		e.Social = map[string]Social{}
	}
	for k, v := range e.Social {
		if !slices.Contains(socials, k) {
			return fieldErr("earn.social", "Unknown social network.")
		}
		if v.Points <= 0 || strings.TrimSpace(v.URL) == "" {
			delete(e.Social, k)
			continue
		}
		if !strings.HasPrefix(v.URL, "https://") || utf8.RuneCountInString(v.URL) > 300 {
			return fieldErr("earn.social."+k+".url", "Give the profile's https:// address.")
		}
		if v.Points > 1_000_000 {
			return fieldErr("earn.social."+k+".points", "Give 0 to 1,000,000 points.")
		}
	}

	if len(p.Rewards) > 30 {
		return fieldErr("rewards", "Offer 30 rewards at most.")
	}
	seen := map[string]bool{}
	for i := range p.Rewards {
		r := &p.Rewards[i]
		f := fmt.Sprintf("rewards.%d.", i)
		r.Title, r.TitleAR = strings.TrimSpace(r.Title), strings.TrimSpace(r.TitleAR)
		if !reRewardID.MatchString(r.ID) || seen[r.ID] {
			return fieldErr(f+"id", "Every reward needs its own id.")
		}
		seen[r.ID] = true
		if r.Title == "" || utf8.RuneCountInString(r.Title) > 80 || utf8.RuneCountInString(r.TitleAR) > 80 {
			return fieldErr(f+"title", "Name the reward (80 characters at most).")
		}
		if r.Points <= 0 || r.Points > 10_000_000 {
			return fieldErr(f+"points", "A reward costs 1 to 10,000,000 points.")
		}
		if !slices.Contains([]string{"fixed_amount", "percentage", "free_shipping", "free_product"}, r.Kind) {
			return fieldErr(f+"kind", "Choose what the reward gives.")
		}
		if r.Kind == "free_product" && r.VariantID == nil {
			return fieldErr(f+"variant_id", "Choose the free product.")
		}
		if r.ExpiresDays <= 0 {
			r.ExpiresDays = 90
		}
		if r.ExpiresDays > 730 {
			return fieldErr(f+"expires_days", "Codes are valid 730 days at most.")
		}
		if r.MinTier != "" && !slices.ContainsFunc(p.Tiers, func(t Tier) bool { return t.Key == r.MinTier }) {
			return fieldErr(f+"min_tier", "That tier doesn't exist.")
		}
		typ, in := rewardDiscount(*r)
		if err := disc.CheckReward(ctx, tx, typ, in); err != nil {
			var e *errs.Error
			if errors.As(err, &e) {
				return fieldErr(f+"value", e.Message)
			}
			return err
		}
	}

	if p.TierRules.Basis != "spend" && p.TierRules.Basis != "points" {
		return fieldErr("tier_rules.basis", "Tiers are measured by spend or points.")
	}
	if p.TierRules.PeriodMonths < 0 || p.TierRules.PeriodMonths > 36 {
		return fieldErr("tier_rules.period_months", "Measure over 0 (lifetime) to 36 months.")
	}
	if len(p.Tiers) > 10 {
		return fieldErr("tiers", "Use 10 tiers at most.")
	}
	var last int64 = -1
	keys := map[string]bool{}
	for i := range p.Tiers {
		t := &p.Tiers[i]
		f := fmt.Sprintf("tiers.%d.", i)
		t.Name, t.NameAR, t.Perks, t.PerksAR = strings.TrimSpace(t.Name), strings.TrimSpace(t.NameAR), strings.TrimSpace(t.Perks), strings.TrimSpace(t.PerksAR)
		if !reRewardID.MatchString(t.Key) || keys[t.Key] {
			return fieldErr(f+"key", "Every tier needs its own key (lowercase letters and digits).")
		}
		keys[t.Key] = true
		if t.Name == "" || utf8.RuneCountInString(t.Name) > 40 {
			return fieldErr(f+"name", "Name the tier (40 characters at most).")
		}
		if t.Multiplier == 0 {
			t.Multiplier = 100
		}
		if t.Multiplier < 100 || t.Multiplier > 1000 {
			return fieldErr(f+"multiplier", "The earn multiplier is 1× to 10×.")
		}
		if utf8.RuneCountInString(t.Perks) > 300 || utf8.RuneCountInString(t.PerksAR) > 300 {
			return fieldErr(f+"perks", "Keep perks under 300 characters.")
		}
		th, err := p.threshold(*t, currency)
		if err != nil || th < 0 {
			return fieldErr(f+"threshold", "Enter the spend or points needed.")
		}
		if th <= last {
			return fieldErr(f+"threshold", "List tiers from the lowest threshold to the highest.")
		}
		last = th
	}

	if p.Expiry.InactiveMonths < 0 || p.Expiry.InactiveMonths > 60 {
		return fieldErr("expiry.inactive_months", "Points expire after 0 (never) to 60 months without activity.")
	}
	if p.Expiry.ReminderDays < 0 || p.Expiry.ReminderDays > 90 {
		return fieldErr("expiry.reminder_days", "Remind 0 to 90 days before.")
	}

	r := &p.Referral
	if r.FriendKind != "fixed_amount" && r.FriendKind != "percentage" {
		return fieldErr("referral.friend_kind", "Choose the friend's reward.")
	}
	friend := Reward{Kind: r.FriendKind, Value: r.FriendValue, MinOrder: r.FriendMinOrder, Title: "Referral"}
	typ, in := rewardDiscount(friend)
	if err := disc.CheckReward(ctx, tx, typ, in); err != nil {
		var e *errs.Error
		if errors.As(err, &e) {
			return fieldErr("referral.friend_value", e.Message)
		}
		return err
	}
	if r.ReferrerPoints < 0 || r.ReferrerPoints > 1_000_000 {
		return fieldErr("referral.referrer_points", "Give 0 to 1,000,000 points.")
	}
	if r.MonthlyCap < 0 || r.MonthlyCap > 1000 {
		return fieldErr("referral.monthly_cap", "Cap at 0 (none) to 1,000 a month.")
	}
	if p.Launcher.Position != "start" && p.Launcher.Position != "end" {
		p.Launcher.Position = "end"
	}
	return nil
}

// threshold is a tier's threshold in points or minor units.
func (p Program) threshold(t Tier, currency string) (int64, error) {
	if p.TierRules.Basis == "points" {
		var n int64
		_, err := fmt.Sscan(strings.TrimSpace(t.Threshold), &n)
		return n, err
	}
	m, err := money.Parse(strings.TrimSpace(t.Threshold), currency)
	if err != nil {
		return 0, err
	}
	return m.Amount, nil
}

// SaveProgram saves the program (loyalty.manage).
func (s *Service) SaveProgram(ctx context.Context, in Program) (Program, error) {
	if err := authz.Require(ctx, authz.LoyaltyManage); err != nil {
		return Program{}, err
	}
	var out Program
	err := s.inStore(ctx, func(tx db.TenantTx) error {
		cur, err := programIn(ctx, tx)
		if err != nil {
			return err
		}
		if cur.UpdatedAt != nil && cur.Version != in.Version {
			return ErrVersion
		}
		if err := in.clean(ctx, tx, s.discounts, current(ctx).Currency); err != nil {
			return err
		}
		earn, _ := json.Marshal(struct {
			EarnRules
			TierRules TierRules `json:"tier_rules"`
		}{in.Earn, in.TierRules})
		rewards, _ := json.Marshal(in.Rewards)
		tiers, _ := json.Marshal(in.Tiers)
		expiry, _ := json.Marshal(in.Expiry)
		referral, _ := json.Marshal(in.Referral)
		launcher, _ := json.Marshal(in.Launcher)
		if _, err := tx.Exec(ctx, `INSERT INTO loyalty_programs (store_id, enabled, name, earn_rules, rewards, tiers, expiry, referral, launcher)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9)
			ON CONFLICT (store_id) DO UPDATE SET enabled = $2, name = $3, earn_rules = $4, rewards = $5, tiers = $6, expiry = $7, referral = $8,
			launcher = $9, version = loyalty_programs.version + 1`,
			tx.StoreID(), in.Enabled, in.Name, earn, rewards, tiers, expiry, referral, launcher); err != nil {
			return err
		}
		if out, err = programIn(ctx, tx); err != nil {
			return err
		}
		return audit.Write(ctx, tx, audit.Entry{Action: "loyalty.program_updated", ResourceType: "store", ResourceID: tx.StoreID().String(),
			Metadata: map[string]any{"enabled": in.Enabled, "rewards": len(in.Rewards), "tiers": len(in.Tiers), "referrals": in.Referral.Enabled}})
	})
	return out, err
}
