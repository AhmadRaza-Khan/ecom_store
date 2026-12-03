package apps

// The ops console's side of the App Store (specs-v2/43 §6, 31): the review
// queue of listing submissions, listings (delist, the "Built for Sooquna"
// badge, the revenue share), review moderation, and the kill switch per app
// and per version.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sooquna/sooquna/internal/audit"
	"github.com/sooquna/sooquna/internal/platform/db"
	"github.com/sooquna/sooquna/internal/platform/errs"
)

// Badge criteria ("Built for Sooquna").
const (
	BadgeMinRating   = 4.5
	BadgeMinReviews  = 10
	BadgeMinInstalls = 50
	BadgeMaxAge      = 180 * 24 * time.Hour // a release in the last 6 months
)

// OpsSubmissions lists listing submissions (pending first by default).
func (s *Service) OpsSubmissions(ctx context.Context, status string) ([]Submission, error) {
	if status == "" {
		status = "pending"
	}
	return s.submissions(ctx, `WHERE s.status = $1 ORDER BY s.created_at LIMIT 200`, status)
}

// OpsAppDetail is everything a reviewer looks at.
type OpsAppDetail struct {
	Listing     PartnerListing `json:"listing"`
	Submission  *Submission    `json:"submission,omitempty"`
	Reviews     []Review       `json:"reviews"`
	Badge       []Check        `json:"badge_criteria"`
	Disabled    bool           `json:"disabled"`
	Reason      string         `json:"disabled_reason,omitempty"`
	Versions    []OpsVersion   `json:"versions"`
	OrgID       uuid.UUID      `json:"org_id"`
	Distributed string         `json:"distribution"`
}

type OpsVersion struct {
	ID             uuid.UUID  `json:"id"`
	Version        string     `json:"version"`
	Status         string     `json:"status"`
	Current        bool       `json:"current"`
	Scopes         []string   `json:"scopes"`
	Stores         int        `json:"stores"`
	ReleasedAt     *time.Time `json:"released_at,omitempty"`
	DisabledAt     *time.Time `json:"disabled_at,omitempty"`
	DisabledReason string     `json:"disabled_reason,omitempty"`
}

// OpsApp returns an app's listing, its pending submission, reviews (hidden
// too), versions and badge criteria.
func (s *Service) OpsApp(ctx context.Context, appID uuid.UUID) (OpsAppDetail, error) {
	var out OpsAppDetail
	if err := s.platform.QueryRow(ctx, `SELECT org_id, distribution, disabled_at IS NOT NULL, disabled_reason FROM partner_apps WHERE id = $1`, appID).
		Scan(&out.OrgID, &out.Distributed, &out.Disabled, &out.Reason); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return out, ErrNotFound
		}
		return out, err
	}
	var err error
	if out.Listing, err = s.partnerListing(ctx, out.OrgID, appID); err != nil {
		return out, err
	}
	for i := range out.Listing.Submissions {
		if out.Listing.Submissions[i].Status == "pending" {
			out.Submission = &out.Listing.Submissions[i]
		}
	}
	if out.Reviews, err = s.reviews(ctx, appID, true); err != nil {
		return out, err
	}
	if out.Badge, _, err = s.badgeCriteria(ctx, appID); err != nil {
		return out, err
	}
	rows, err := s.platform.Query(ctx, `SELECT v.id, v.version, v.status, v.id IS NOT DISTINCT FROM p.current_version_id,
		coalesce(ARRAY(SELECT jsonb_array_elements_text(v.manifest->'scopes')), '{}'),
		(SELECT count(*) FROM apps a WHERE a.app_version_id = v.id AND a.status = 'active'), v.released_at, v.disabled_at, v.disabled_reason
		FROM app_versions v JOIN partner_apps p ON p.id = v.partner_app_id WHERE v.partner_app_id = $1 ORDER BY v.created_at DESC LIMIT 50`, appID)
	if err != nil {
		return out, err
	}
	out.Versions, err = pgx.CollectRows(rows, func(r pgx.CollectableRow) (OpsVersion, error) {
		var v OpsVersion
		err := r.Scan(&v.ID, &v.Version, &v.Status, &v.Current, &v.Scopes, &v.Stores, &v.ReleasedAt, &v.DisabledAt, &v.DisabledReason)
		return v, err
	})
	if out.Versions == nil {
		out.Versions = []OpsVersion{}
	}
	return out, err
}

// SubmissionDecision is the reviewer's checklist and answer.
type SubmissionDecision struct {
	Approve bool `json:"approve"`
	// The manual review: the app installs and works on a test store, its
	// admin pages work embedded, the listing says what the app does, the
	// access it asks for is needed and the privacy policy covers it, and
	// (when listed in Arabic) the Arabic and right-to-left layout are right.
	InstallOK bool   `json:"install_ok"`
	ListingOK bool   `json:"listing_ok"`
	DataUseOK bool   `json:"data_use_ok"`
	ArabicOK  bool   `json:"arabic_ok"`
	Notes     string `json:"notes"`
}

// DecideSubmission approves or rejects a pending submission. Approving
// lists the app (public), records the access it was reviewed for, and
// releases the submitted version, if any.
func (s *Service) DecideSubmission(ctx context.Context, id uuid.UUID, d SubmissionDecision, actor string) (Submission, error) {
	d.Notes = strings.TrimSpace(d.Notes)
	if utf8.RuneCountInString(d.Notes) > 2000 {
		return Submission{}, fieldErr("notes", "too_long", "Keep the notes to 2,000 characters.")
	}
	list, err := s.submissions(ctx, `WHERE s.id = $1`, id)
	if err != nil {
		return Submission{}, err
	}
	if len(list) == 0 {
		return Submission{}, errs.NotFound("submission_not_found", "Submission not found.")
	}
	sub := list[0]
	if sub.Status != "pending" {
		return sub, errs.Conflict("not_in_review", "This submission isn't waiting for review.")
	}
	if d.Approve {
		var languages []string
		if err := s.platform.QueryRow(ctx, `SELECT coalesce((SELECT languages FROM app_listings WHERE app_id = $1), '{}')`, sub.AppID).Scan(&languages); err != nil {
			return sub, err
		}
		_, failed, err := s.listingChecks(ctx, sub.AppID)
		if err != nil {
			return sub, err
		}
		var missing []string
		if failed {
			missing = append(missing, "automated checks")
		}
		if !d.InstallOK {
			missing = append(missing, "install and app pages")
		}
		if !d.ListingOK {
			missing = append(missing, "listing accuracy")
		}
		if !d.DataUseOK {
			missing = append(missing, "data use and privacy policy")
		}
		if slices.Contains(languages, "ar") && !d.ArabicOK {
			missing = append(missing, "Arabic and RTL")
		}
		if len(missing) > 0 {
			return sub, errs.Invalid("review_incomplete", "Can't approve: "+strings.Join(missing, ", ")+".")
		}
	} else if d.Notes == "" {
		return sub, fieldErr("notes", "required", "Tell the developer what to fix.")
	}
	err = pgx.BeginFunc(ctx, s.platform, func(tx pgx.Tx) error {
		status := "rejected"
		if d.Approve {
			status = "approved"
		}
		tag, err := tx.Exec(ctx, `UPDATE app_listing_submissions SET status = $2, note = $3, decided_by = $4, decided_at = now() WHERE id = $1 AND status = 'pending'`,
			id, status, d.Notes, actor)
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 {
			return errs.Conflict("not_in_review", "This submission isn't waiting for review.")
		}
		if !d.Approve {
			_, err := tx.Exec(ctx, `UPDATE app_listings SET status = CASE WHEN listed_at IS NULL THEN 'rejected' ELSE 'listed' END, status_note = $2,
				version = version + 1 WHERE app_id = $1 AND status = 'in_review'`, sub.AppID, d.Notes)
			return err
		}
		if _, err := tx.Exec(ctx, `UPDATE app_listings SET status = 'listed', status_note = '', listed_at = coalesce(listed_at, now()),
			reviewed_scopes = ARRAY(SELECT DISTINCT unnest(reviewed_scopes || $2::text[])), version = version + 1 WHERE app_id = $1`,
			sub.AppID, sub.Scopes); err != nil {
			return err
		}
		_, err = tx.Exec(ctx, `UPDATE partner_apps SET distribution = 'public', version = version + 1 WHERE id = $1 AND distribution = 'unlisted'`, sub.AppID)
		return err
	})
	if err != nil {
		return sub, err
	}
	if d.Approve && sub.VersionID != nil {
		v, err := s.appVersion(ctx, sub.AppID, *sub.VersionID)
		if err != nil {
			return sub, err
		}
		if v.Status == "draft" {
			if err := s.release(ctx, sub.AppID, v); err != nil {
				return sub, err
			}
		}
	}
	s.opsAudit(ctx, "app_store.submission_"+map[bool]string{true: "approved", false: "rejected"}[d.Approve], actor, sub.AppID,
		map[string]any{"submission_id": id, "notes": d.Notes})
	list, err = s.submissions(ctx, `WHERE s.id = $1`, id)
	if err != nil || len(list) == 0 {
		return sub, err
	}
	return list[0], nil
}

func (s *Service) opsAudit(ctx context.Context, action, actor string, appID uuid.UUID, meta map[string]any) {
	audit.PlatformRecorder{Pool: s.platform, Log: s.log}.Record(ctx, audit.Event{Action: action, ActorType: "operator", ActorID: actor,
		Resource: "partner_app:" + appID.String(), Data: meta})
}

// OpsListings lists App Store listings by status ("" = every one).
func (s *Service) OpsListings(ctx context.Context, status string) ([]Listing, error) {
	if status == "" {
		return s.listings(ctx, `WHERE l.app_id IS NOT NULL ORDER BY l.updated_at DESC LIMIT 500`)
	}
	return s.listings(ctx, `WHERE l.status = $1 ORDER BY l.updated_at DESC LIMIT 500`, status)
}

// SetListingStatus delists a listed app (it becomes unlisted: stores keep
// it) or lists a delisted one again.
func (s *Service) SetListingStatus(ctx context.Context, appID uuid.UUID, status, note, actor string) (Listing, error) {
	if status != "listed" && status != "delisted" {
		return Listing{}, fieldErr("status", "invalid", "Choose listed or delisted.")
	}
	note = strings.TrimSpace(note)
	if status == "delisted" && note == "" {
		return Listing{}, fieldErr("note", "required", "Say why the app is delisted (the developer sees it).")
	}
	err := pgx.BeginFunc(ctx, s.platform, func(tx pgx.Tx) error {
		from := "listed"
		if status == "listed" {
			from = "delisted"
		}
		tag, err := tx.Exec(ctx, `UPDATE app_listings SET status = $2, status_note = $3, version = version + 1 WHERE app_id = $1 AND status = $4
			AND ($2 = 'delisted' OR listed_at IS NOT NULL)`, appID, status, note, from)
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 {
			return errs.Conflict("listing_state", "Only a listed app can be delisted, and only a delisted one listed again.")
		}
		dist, cond := "unlisted", "public"
		if status == "listed" {
			dist, cond = "public", "unlisted"
		}
		_, err = tx.Exec(ctx, `UPDATE partner_apps SET distribution = $2, version = version + 1 WHERE id = $1 AND distribution = $3`, appID, dist, cond)
		return err
	})
	if err != nil {
		return Listing{}, err
	}
	s.opsAudit(ctx, "app_store.listing_"+status, actor, appID, map[string]any{"note": note})
	return s.opsListing(ctx, appID)
}

func (s *Service) opsListing(ctx context.Context, appID uuid.UUID) (Listing, error) {
	ls, err := s.listings(ctx, `WHERE p.id = $1`, appID)
	if err != nil {
		return Listing{}, err
	}
	if len(ls) == 0 {
		return Listing{}, ErrNotFound
	}
	return ls[0], nil
}

// badgeCriteria: what "Built for Sooquna" needs. met: all pass.
func (s *Service) badgeCriteria(ctx context.Context, appID uuid.UUID) ([]Check, bool, error) {
	l, err := s.opsListing(ctx, appID)
	if err != nil {
		return nil, false, err
	}
	var embedded bool
	var released *time.Time
	var fnFailures, fnRuns int64
	if err := s.platform.QueryRow(ctx, `SELECT coalesce((v.manifest->>'embedded')::boolean, false), v.released_at FROM partner_apps p
		LEFT JOIN app_versions v ON v.id = p.current_version_id WHERE p.id = $1`, appID).Scan(&embedded, &released); err != nil {
		return nil, false, err
	}
	if err := s.platform.QueryRow(ctx, `SELECT count(*) FILTER (WHERE outcome <> 'slow'), count(*) FROM app_function_runs
		WHERE partner_app_id = $1 AND created_at > now() - interval '30 days'`, appID).Scan(&fnFailures, &fnRuns); err != nil {
		return nil, false, err
	}
	met := true
	var out []Check
	add := func(key string, ok bool, detail string) {
		st := "pass"
		if !ok {
			st, met = "fail", false
		}
		out = append(out, Check{Key: key, Status: st, Detail: detail})
	}
	add("listed", l.Status == "listed", "Listed in the App Store.")
	add("rating", l.Rating >= BadgeMinRating && l.ReviewCount >= BadgeMinReviews,
		fmt.Sprintf("Rating %.1f from %d reviews (needs %.1f from %d).", l.Rating, l.ReviewCount, BadgeMinRating, BadgeMinReviews))
	add("installs", l.Installs >= BadgeMinInstalls, fmt.Sprintf("%d stores (needs %d).", l.Installs, BadgeMinInstalls))
	add("arabic", slices.Contains(l.Languages, "ar"), "In Arabic.")
	add("embedded", embedded, "Its admin pages open inside Sooquna.")
	add("maintained", released != nil && s.now().Sub(*released) < BadgeMaxAge, "A release in the last 6 months.")
	add("functions", fnFailures == 0, fmt.Sprintf("%d failed function runs in 30 days.", fnFailures))
	return out, met, nil
}

// SetBadge grants (when the criteria are met) or removes the badge.
func (s *Service) SetBadge(ctx context.Context, appID uuid.UUID, on bool, actor string) (Listing, error) {
	if on {
		_, met, err := s.badgeCriteria(ctx, appID)
		if err != nil {
			return Listing{}, err
		}
		if !met {
			return Listing{}, errs.Invalid("badge_criteria", "The app doesn't meet the Built for Sooquna criteria yet.")
		}
	}
	tag, err := s.platform.Exec(ctx, `UPDATE app_listings SET built_for_sooquna = $2, built_for_at = CASE WHEN $2 THEN now() END, version = version + 1
		WHERE app_id = $1`, appID, on)
	if err != nil {
		return Listing{}, err
	}
	if tag.RowsAffected() == 0 {
		return Listing{}, errListingNotFound
	}
	s.opsAudit(ctx, "app_store.badge", actor, appID, map[string]any{"on": on})
	return s.opsListing(ctx, appID)
}

// SetRevenueShare sets the developer's share past the free threshold.
func (s *Service) SetRevenueShare(ctx context.Context, appID uuid.UUID, percent float64, actor string) (Listing, error) {
	if percent < 0 || percent > 100 {
		return Listing{}, fieldErr("revenue_share_percent", "invalid", "Give a share from 0 to 100.")
	}
	if _, err := s.platform.Exec(ctx, `INSERT INTO app_listings (app_id, revenue_share_percent) VALUES ($1, $2)
		ON CONFLICT (app_id) DO UPDATE SET revenue_share_percent = excluded.revenue_share_percent, version = app_listings.version + 1`, appID, percent); err != nil {
		return Listing{}, err
	}
	s.opsAudit(ctx, "app_store.revenue_share", actor, appID, map[string]any{"percent": percent})
	return s.opsListing(ctx, appID)
}

// SetReviewHidden hides (or shows) a merchant's review.
func (s *Service) SetReviewHidden(ctx context.Context, reviewID uuid.UUID, hidden bool, actor string) error {
	var appID uuid.UUID
	err := s.platform.QueryRow(ctx, `UPDATE app_reviews SET hidden = $2 WHERE id = $1 RETURNING app_id`, reviewID, hidden).Scan(&appID)
	if errors.Is(err, pgx.ErrNoRows) {
		return errs.NotFound("review_not_found", "Review not found.")
	}
	if err != nil {
		return err
	}
	s.opsAudit(ctx, "app_store.review_hidden", actor, appID, map[string]any{"review_id": reviewID, "hidden": hidden})
	return nil
}

// ---------- the kill switch ----------

// KillResult: what switching an app off (or on) did.
type KillResult struct {
	Disabled      bool `json:"disabled"`
	Stores        int  `json:"stores"`
	TokensRevoked int  `json:"tokens_revoked"`
	Failed        int  `json:"failed"` // stores to retry (the switch is set; run it again)
}

// SetAppDisabled switches a partner app off everywhere, or back on. Off:
// installs, app pages, theme blocks and embeds, checkout extensions,
// pixels, functions, assets and the proxy stop at once (they check
// disabled_at); then every store's access tokens are revoked, its webhooks
// stop and its charges end. On: those parts work again; tokens stay
// revoked, so merchants open the app again to reconnect it (a new OAuth
// exchange), and the app asks again for any charge.
func (s *Service) SetAppDisabled(ctx context.Context, appID uuid.UUID, disabled bool, reason, actor string) (KillResult, error) {
	reason = strings.TrimSpace(reason)
	if disabled && reason == "" {
		return KillResult{}, fieldErr("reason", "required", "Say why the app is switched off (the developer and merchants see it).")
	}
	if utf8.RuneCountInString(reason) > 500 {
		return KillResult{}, fieldErr("reason", "too_long", "Keep the reason to 500 characters.")
	}
	var at *time.Time
	q := `UPDATE partner_apps SET disabled_at = NULL, disabled_reason = '', version = version + 1 WHERE id = $1 RETURNING disabled_at`
	args := []any{appID}
	if disabled {
		q = `UPDATE partner_apps SET disabled_at = coalesce(disabled_at, now()), disabled_reason = $2, version = version + 1 WHERE id = $1 RETURNING disabled_at`
		args = append(args, reason)
	}
	if err := s.platform.QueryRow(ctx, q, args...).Scan(&at); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return KillResult{}, ErrNotFound
		}
		return KillResult{}, err
	}
	res := KillResult{Disabled: disabled}
	rows, err := s.platform.Query(ctx, `SELECT store_id FROM apps WHERE partner_app_id = $1 AND status = 'active'`, appID)
	if err != nil {
		return res, err
	}
	stores, err := pgx.CollectRows(rows, pgx.RowTo[uuid.UUID])
	if err != nil {
		return res, err
	}
	res.Stores = len(stores)
	for _, storeID := range stores {
		n, err := s.killInStore(ctx, storeID, appID, disabled, reason)
		if err != nil {
			s.log.WarnContext(ctx, "apps: kill switch in a store", "store_id", storeID, "app", appID, "error", err)
			res.Failed++
			continue
		}
		res.TokensRevoked += n
	}
	s.opsAudit(ctx, map[bool]string{true: "app_store.app_disabled", false: "app_store.app_enabled"}[disabled], actor, appID,
		map[string]any{"reason": reason, "stores": res.Stores, "tokens_revoked": res.TokensRevoked, "failed": res.Failed})
	return res, nil
}

func (s *Service) killInStore(ctx context.Context, storeID, partnerID uuid.UUID, disabled bool, reason string) (int, error) {
	sctx, err := s.forStore(ctx, storeID)
	if err != nil {
		return 0, err
	}
	sctx = audit.WithActor(sctx, audit.Actor{Type: "system", Name: "Sooquna"})
	revoked := 0
	err = s.tdb.WithStore(sctx, storeID, func(tx db.TenantTx) error {
		var appRow uuid.UUID
		err := tx.QueryRow(sctx, `SELECT id FROM apps WHERE partner_app_id = $1 AND status = 'active'`, partnerID).Scan(&appRow)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		action := "app.enabled_by_sooquna"
		if disabled {
			action = "app.disabled_by_sooquna"
			tag, err := tx.Exec(sctx, `UPDATE api_tokens SET revoked_at = now() WHERE app_id = $1 AND revoked_at IS NULL`, appRow)
			if err != nil {
				return err
			}
			revoked = int(tag.RowsAffected())
			if _, err := tx.Exec(sctx, `UPDATE webhook_subscriptions SET status = 'disabled', disabled_at = now() WHERE app_id = $1 AND status = 'active'`,
				appRow); err != nil {
				return err
			}
			if err := endCharges(sctx, tx, appRow); err != nil {
				return err
			}
		} else if _, err := tx.Exec(sctx, `UPDATE webhook_subscriptions SET status = 'active', disabled_at = NULL, failure_since = NULL
			WHERE app_id = $1 AND status = 'disabled' AND source = 'manifest'`, appRow); err != nil {
			return err
		}
		return audit.Write(sctx, tx, audit.Entry{Action: action, ResourceType: "app", ResourceID: appRow.String(),
			Metadata: map[string]any{"reason": reason, "tokens_revoked": revoked}})
	})
	if err != nil {
		return 0, err
	}
	s.bumpStorefront(ctx, storeID)
	if s.pixelsChanged != nil {
		s.pixelsChanged(ctx, storeID)
	}
	return revoked, nil
}

// SetVersionDisabled switches one version off (or on). Stores running it
// lose its extensions at once; if it's the released version, the newest
// earlier version that's on becomes the released one and stores move to it
// (those it would need more access from wait for the merchant).
func (s *Service) SetVersionDisabled(ctx context.Context, versionID uuid.UUID, disabled bool, reason, actor string) (OpsVersion, error) {
	reason = strings.TrimSpace(reason)
	if disabled && reason == "" {
		return OpsVersion{}, fieldErr("reason", "required", "Say why the version is switched off.")
	}
	var appID uuid.UUID
	var fallback *uuid.UUID
	err := pgx.BeginFunc(ctx, s.platform, func(tx pgx.Tx) error {
		var current bool
		err := tx.QueryRow(ctx, `UPDATE app_versions v SET disabled_at = CASE WHEN $2 THEN coalesce(v.disabled_at, now()) END,
			disabled_reason = CASE WHEN $2 THEN $3 ELSE '' END FROM partner_apps p WHERE v.id = $1 AND p.id = v.partner_app_id
			RETURNING v.partner_app_id, v.id IS NOT DISTINCT FROM p.current_version_id`, versionID, disabled, reason).Scan(&appID, &current)
		if errors.Is(err, pgx.ErrNoRows) {
			return errVersionNotFound
		}
		if err != nil || !disabled || !current {
			return err
		}
		var id uuid.UUID
		var raw []byte
		err = tx.QueryRow(ctx, `SELECT id, manifest FROM app_versions WHERE partner_app_id = $1 AND status = 'released' AND disabled_at IS NULL
			AND id <> $2 ORDER BY released_at DESC LIMIT 1`, appID, versionID).Scan(&id, &raw)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil // nothing to go back to: stores keep the app without this version's extensions
		}
		if err != nil {
			return err
		}
		var m Manifest
		if err := json.Unmarshal(raw, &m); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `UPDATE partner_apps SET current_version_id = $2, name = $3, app_url = $4, redirect_urls = $5, scopes = $6,
			api_version = $7, version = version + 1 WHERE id = $1`, appID, id, m.Name, m.AppURL, m.RedirectURLs, m.Scopes, m.APIVersion); err != nil {
			return err
		}
		fallback = &id
		_, err = s.jobs.InsertTx(ctx, tx, UpgradeArgs{PartnerAppID: appID, VersionID: id}, nil)
		return err
	})
	if err != nil {
		return OpsVersion{}, err
	}
	// Stores' pages drop the version's blocks and embeds.
	rows, err := s.platform.Query(ctx, `SELECT store_id FROM apps WHERE app_version_id = $1 AND status = 'active'`, versionID)
	if err == nil {
		stores, _ := pgx.CollectRows(rows, pgx.RowTo[uuid.UUID])
		for _, st := range stores {
			s.bumpStorefront(ctx, st)
			if s.pixelsChanged != nil {
				s.pixelsChanged(ctx, st)
			}
		}
	}
	s.opsAudit(ctx, map[bool]string{true: "app_store.version_disabled", false: "app_store.version_enabled"}[disabled], actor, appID,
		map[string]any{"version_id": versionID, "reason": reason, "fallback_version_id": fallback})
	d, err := s.OpsApp(ctx, appID)
	if err != nil {
		return OpsVersion{}, err
	}
	for _, v := range d.Versions {
		if v.ID == versionID {
			return v, nil
		}
	}
	return OpsVersion{}, errVersionNotFound
}

// OpsPartnerApps searches partner apps (name, handle, client id).
func (s *Service) OpsPartnerApps(ctx context.Context, q string) ([]PartnerApp, error) {
	q = strings.TrimSpace(q)
	// nosemgrep: sql-string-concat -- partnerCols is a fixed column list; the search is $1
	rows, err := s.platform.Query(ctx, `SELECT `+partnerCols+` FROM partner_apps p WHERE $1 = '' OR p.name ILIKE '%' || $1 || '%' OR p.handle = $1 OR p.client_id = $1
		ORDER BY p.disabled_at IS NULL, p.created_at DESC LIMIT 200`, likeEscape(q))
	if err != nil {
		return nil, err
	}
	out, err := pgx.CollectRows(rows, s.scanPartner)
	if out == nil {
		out = []PartnerApp{}
	}
	return out, err
}
