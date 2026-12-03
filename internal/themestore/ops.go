package themestore

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sooquna/sooquna/internal/platform/errs"
	"github.com/sooquna/sooquna/internal/theme/themepkg"
)

// Sooquna's review in the ops console (specs-v2/47 §3, 31's review queue).
// Audit for these is written by the ops API (every ops route is audited).

// Queue: versions by status (pending: the review queue, oldest first).
func (s *Service) Queue(ctx context.Context, status string) ([]Version, error) {
	if status == "" {
		status = "pending"
	}
	vs, err := s.versions(ctx, `v.status = $1`, status)
	if status == "pending" {
		for i, j := 0, len(vs)-1; i < j; i, j = i+1, j-1 {
			vs[i], vs[j] = vs[j], vs[i]
		}
	}
	return vs, err
}

// VersionDetail: a submission with its listing's demo stores (where the
// reviewer runs Lighthouse and the accessibility check).
func (s *Service) VersionDetail(ctx context.Context, id uuid.UUID) (Version, Listing, error) {
	// nosemgrep: sql-string-concat -- versionCols is a constant; the id is $1
	v, err := scanVersion(s.pool.QueryRow(ctx, `SELECT `+versionCols+` WHERE v.id = $1`, id))
	if errors.Is(err, pgx.ErrNoRows) {
		return v, Listing{}, errs.NotFound("version_not_found", "No such theme version.")
	}
	if err != nil {
		return v, Listing{}, err
	}
	l, err := s.getListing(ctx, `l.id = $1`, v.ListingID)
	v.DemoPresets = l.Presets
	return v, l, err
}

// Decision: the reviewer's checklist. Approval needs every item.
type Decision struct {
	Approve          bool   `json:"approve"`
	LighthouseMobile int    `json:"lighthouse_mobile"` // on the demo store
	AxeSerious       int    `json:"axe_serious"`       // serious or critical accessibility issues
	ArabicQuality    bool   `json:"arabic_quality"`    // Arabic copy and RTL layout read right
	DemoOK           bool   `json:"demo_ok"`           // every preset's demo store works
	Notes            string `json:"notes"`             // to the partner (required to reject)
}

// MinLighthouse: the theme store's mobile performance bar.
const MinLighthouse = 85

// Decide approves or rejects a version in review. An approved version
// becomes the theme's latest (stores see the update), and a draft listing
// is listed.
func (s *Service) Decide(ctx context.Context, id uuid.UUID, d Decision, actor string) (Version, error) {
	d.Notes = strings.TrimSpace(d.Notes)
	v, l, err := s.VersionDetail(ctx, id)
	if err != nil {
		return v, err
	}
	if v.Status != "pending" {
		return v, errs.Conflict("not_in_review", "This version isn't waiting for review.")
	}
	if d.Approve {
		var missing []string
		if themepkg.ReviewFailed(v.Checks) {
			missing = append(missing, "automated checks")
		}
		if d.LighthouseMobile < MinLighthouse {
			missing = append(missing, fmt.Sprintf("Lighthouse mobile %d (needs %d)", d.LighthouseMobile, MinLighthouse))
		}
		if d.AxeSerious > 0 {
			missing = append(missing, "accessibility")
		}
		if !d.ArabicQuality {
			missing = append(missing, "Arabic and RTL")
		}
		if !d.DemoOK {
			missing = append(missing, "demo stores")
		}
		if len(missing) > 0 {
			return v, errs.Invalid("review_incomplete", "Can't approve: "+strings.Join(missing, ", ")+".")
		}
	} else if d.Notes == "" {
		return v, fieldErr("notes", "required", "Tell the partner what to fix.")
	}
	review, _ := json.Marshal(map[string]any{"lighthouse_mobile": d.LighthouseMobile, "axe_serious": d.AxeSerious,
		"arabic_quality": d.ArabicQuality, "demo_ok": d.DemoOK})
	status := "rejected"
	if d.Approve {
		status = "approved"
	}
	err = pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `UPDATE theme_store_versions SET status = $2, review = $3, review_notes = $4, reviewed_by = $5, reviewed_at = now()
			WHERE id = $1 AND status = 'pending'`, id, status, review, d.Notes, actor)
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 {
			return errs.Conflict("not_in_review", "This version isn't waiting for review.")
		}
		if !d.Approve {
			return dropFiles(ctx, tx, l.Handle, v.Version)
		}
		if _, err := tx.Exec(ctx, `UPDATE library_themes SET latest = false WHERE key = $1 AND latest`, l.Handle); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `UPDATE library_themes SET latest = true WHERE key = $1 AND version = $2`, l.Handle, v.Version); err != nil {
			return err
		}
		_, err = tx.Exec(ctx, `UPDATE theme_store_listings SET status = 'listed', listed_at = coalesce(listed_at, now()), status_note = '',
			version = version + 1 WHERE id = $1 AND status = 'draft'`, l.ID)
		return err
	})
	if err != nil {
		return v, err
	}
	v, _, err = s.VersionDetail(ctx, id)
	return v, err
}

// OpsListings: every listing, any status.
func (s *Service) OpsListings(ctx context.Context, status string) ([]Listing, error) {
	where, args := "true", []any{}
	if status != "" {
		where, args = "l.status = $1", []any{status}
	}
	return s.list(ctx, where, args, Filter{Sort: "newest"})
}

// OpsListing: a listing with all versions and reviews (hidden ones too).
func (s *Service) OpsListing(ctx context.Context, id uuid.UUID) (PartnerListing, []Review, error) {
	l, err := s.getListing(ctx, `l.id = $1`, id)
	if err != nil {
		return PartnerListing{}, nil, err
	}
	p, err := s.partnerListing(ctx, l)
	if err != nil {
		return p, nil, err
	}
	rs, err := s.reviews(ctx, id, true)
	return p, rs, err
}

// SetStatus lists or delists a listing. A delisted theme can't be newly
// installed or bought; stores that have it keep it (and its updates).
func (s *Service) SetStatus(ctx context.Context, id uuid.UUID, status, note string) (Listing, error) {
	if status != "listed" && status != "delisted" {
		return Listing{}, fieldErr("status", "invalid", "Choose listed or delisted.")
	}
	l, err := s.getListing(ctx, `l.id = $1`, id)
	if err != nil {
		return l, err
	}
	if status == "listed" && l.LatestVersion == "" {
		return l, errs.Conflict("no_approved_version", "Approve a version before listing the theme.")
	}
	if _, err := s.pool.Exec(ctx, `UPDATE theme_store_listings SET status = $2, status_note = $3, listed_at = coalesce(listed_at, CASE WHEN $2 = 'listed' THEN now() END),
		version = version + 1 WHERE id = $1`, id, status, strings.TrimSpace(note)); err != nil {
		return l, err
	}
	return s.getListing(ctx, `l.id = $1`, id)
}

// SetRevenueShare: the partner's percentage of future sales.
func (s *Service) SetRevenueShare(ctx context.Context, id uuid.UUID, percent float64) (Listing, error) {
	if percent < 0 || percent > 100 {
		return Listing{}, fieldErr("revenue_share_percent", "out_of_range", "Between 0 and 100.")
	}
	tag, err := s.pool.Exec(ctx, `UPDATE theme_store_listings SET revenue_share_percent = $2, version = version + 1 WHERE id = $1`, id, percent)
	if err != nil {
		return Listing{}, err
	}
	if tag.RowsAffected() == 0 {
		return Listing{}, ErrListingNotFound
	}
	return s.getListing(ctx, `l.id = $1`, id)
}

// HideReview moderates a review.
func (s *Service) HideReview(ctx context.Context, id uuid.UUID, hidden bool) error {
	tag, err := s.pool.Exec(ctx, `UPDATE theme_store_reviews SET hidden = $2 WHERE id = $1`, id, hidden)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return errs.NotFound("review_not_found", "No such review.")
	}
	return nil
}
