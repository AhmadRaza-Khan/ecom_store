package ai

import (
	"context"
	"fmt"
	"math"
	"time"

	"github.com/sooquna/sooquna/internal/ai/router"
	"github.com/sooquna/sooquna/internal/platform/db"
	"github.com/sooquna/sooquna/internal/platform/errs"
	"github.com/sooquna/sooquna/internal/platform/ratelimit"
)

// Metering and limits (brief section 9, and Ahmad's rule: no unlimited AI
// on any plan). Credits come from real token usage; every plan has a
// monthly and a daily cap; requests are rate limited per store, user and
// client IP; one job runs per store at a time.

var (
	ErrAIOff       = errs.Invalid("ai_unavailable", "The AI builder isn't available for this store right now.")
	ErrJobRunning  = errs.Conflict("ai_job_running", "The AI is already working on something in this store. Wait for it to finish, or stop it.")
	ErrOutOfCredit = errs.Invalid("ai_out_of_credits", "You've used this month's AI credits. They renew on the 1st, or upgrade your plan for more.")
	ErrDailyCap    = errs.Invalid("ai_daily_cap", "You've used today's AI credits. More are available tomorrow.")
)

// Credits is the merchant's view: no model names, no tokens.
type Credits struct {
	Plan         string  `json:"plan"`
	MonthlyCap   int64   `json:"monthly_cap"`
	UsedMonth    float64 `json:"used_month"`
	LeftMonth    float64 `json:"left_month"`
	DailyCap     int64   `json:"daily_cap"`
	UsedToday    float64 `json:"used_today"`
	LeftToday    float64 `json:"left_today"`
	RenewsAt     string  `json:"renews_at"`
	Enabled      bool    `json:"enabled"`
	ConfirmAbove int64   `json:"confirm_above"`
}

// planKey is the store's plan for credit caps; trials have their own cap.
func (s *Service) planKey(ctx context.Context) string {
	if s.Billing == nil {
		return "trial"
	}
	sub, err := s.Billing.Subscription(ctx, current(ctx).ID)
	if err != nil {
		return "trial"
	}
	if sub.Status == "trialing" || sub.Status == "trial" {
		return "trial"
	}
	if sub.Plan.Key == "" {
		return "trial"
	}
	return sub.Plan.Key
}

func monthStart(now time.Time) time.Time {
	return time.Date(now.Year(), now.Month(), 1, 0, 0, 0, 0, time.UTC)
}

func dayStart(now time.Time) time.Time {
	return time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, time.UTC)
}

// Credits returns what's left this month and today.
func (s *Service) Credits(ctx context.Context) (Credits, error) {
	plan := s.planKey(ctx)
	now := time.Now().UTC()
	c := Credits{Plan: plan, MonthlyCap: s.Config.MonthlyCredits(plan), DailyCap: s.Config.DailyCredits(plan),
		RenewsAt: monthStart(now).AddDate(0, 1, 0).Format(time.RFC3339), Enabled: s.Enabled(ctx),
		ConfirmAbove: s.Config.Credits.EstimateConfirmOver}
	err := s.inStore(ctx, func(tx db.TenantTx) error {
		var err error
		if c.UsedMonth, err = creditsUsed(ctx, tx, monthStart(now)); err != nil {
			return err
		}
		c.UsedToday, err = creditsUsed(ctx, tx, dayStart(now))
		return err
	})
	c.LeftMonth = math.Max(0, float64(c.MonthlyCap)-c.UsedMonth)
	c.LeftToday = math.Max(0, math.Min(float64(c.DailyCap)-c.UsedToday, c.LeftMonth))
	return c, err
}

// spendable is how many credits a job may still use right now.
func (c Credits) spendable() float64 { return math.Min(c.LeftMonth, c.LeftToday) }

func (c Credits) err() error {
	if c.LeftMonth <= 0 {
		return ErrOutOfCredit
	}
	if c.LeftToday <= 0 {
		return ErrDailyCap
	}
	return nil
}

// rateLimit applies the per-store, per-user and per-IP limits.
func (s *Service) rateLimit(ctx context.Context, userID, ip string) error {
	rl := s.Config.RateLimits
	checks := []struct {
		key string
		n   int
	}{
		{"ai:store:" + current(ctx).ID.String(), rl.StorePerMinute},
		{"ai:user:" + userID, rl.UserPerMinute},
	}
	if ip != "" {
		checks = append(checks, struct {
			key string
			n   int
		}{"ai:ip:" + ip, rl.IPPerMinute})
	}
	for _, c := range checks {
		res, err := s.limiter.Allow(ctx, c.key, ratelimit.PerMinute(c.n, c.n))
		if err != nil {
			return errs.Internal(err)
		}
		if !res.Allowed {
			return errs.RateLimited("ai_rate_limited", "Too many AI requests. Wait a moment and try again.", res.RetryAfter)
		}
	}
	return nil
}

// Estimate is what a job will roughly cost, shown before expensive jobs.
type Estimate struct {
	Task    string  `json:"task_type"`
	Items   int     `json:"items"`
	Credits float64 `json:"credits"`
	Confirm bool    `json:"needs_confirmation"`
	Batch   bool    `json:"background"`
}

// estimate: the job's budget ceiling in credits (bulk jobs scale with
// items). It's an upper bound, not a promise.
func (s *Service) estimate(job router.Job) Estimate {
	d := router.Route(s.Config, job, "", router.History{})
	cost := d.Budget.MaxCostUSD
	if job.Task == router.BulkContent && job.Items > 1 {
		perItem := s.Config.Budget(router.ProductDescription).MaxCostUSD / 3 // a description pair costs well under the single-job ceiling
		if d.Batch && s.Config.BatchDiscount > 0 {
			perItem *= s.Config.BatchDiscount
		}
		cost = math.Min(cost*float64(max(1, job.Items/10)), perItem*float64(job.Items))
	}
	credits := s.Config.CreditsFor(cost)
	expensive := job.Task == router.BulkContent || job.Task == router.Redesign // brief section 9: ask before bulk and redesign jobs
	return Estimate{Task: job.Task, Items: job.Items, Credits: credits, Batch: d.Batch,
		Confirm: expensive && credits > float64(s.Config.Credits.EstimateConfirmOver)}
}

func (e Estimate) String() string {
	return fmt.Sprintf("%s: about %.0f credits at most", e.Task, e.Credits)
}
