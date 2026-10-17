package controls

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/sooquna/sooquna/internal/platform/errs"
)

// Audience narrows an announcement; empty fields match everyone.
type Audience struct {
	Plans     []string    `json:"plans,omitempty"`
	Countries []string    `json:"countries,omitempty"`
	Statuses  []string    `json:"statuses,omitempty"`
	Stores    []uuid.UUID `json:"stores,omitempty"`
}

func (a Audience) Matches(t Target) bool {
	if len(a.Stores) > 0 && !slices.Contains(a.Stores, t.StoreID) {
		return false
	}
	if len(a.Plans) > 0 && !slices.Contains(a.Plans, t.Plan) {
		return false
	}
	if len(a.Countries) > 0 && !slices.ContainsFunc(a.Countries, func(c string) bool { return strings.EqualFold(c, t.Country) }) {
		return false
	}
	if len(a.Statuses) > 0 && !slices.Contains(a.Statuses, string(t.Status)) {
		return false
	}
	return true
}

type Announcement struct {
	ID          uuid.UUID  `json:"id"`
	Title       string     `json:"title"`
	Body        string     `json:"body"`
	LinkURL     string     `json:"link_url"`
	LinkLabel   string     `json:"link_label"`
	Tone        string     `json:"tone"`
	Placement   string     `json:"placement"` // banner | feed
	Dismissible bool       `json:"dismissible"`
	StartsAt    time.Time  `json:"starts_at"`
	EndsAt      *time.Time `json:"ends_at"`
}

// Announcements lists what a member of the store sees now, newest first,
// without the ones they dismissed.
func (s *Service) Announcements(ctx context.Context, t Target, userID uuid.UUID) ([]Announcement, error) {
	rows, err := s.platform.Query(ctx, `SELECT a.id, a.title, a.body, a.link_url, a.link_label, a.tone, a.placement, a.dismissible,
		a.starts_at, a.ends_at, a.audience
		FROM announcements a
		WHERE a.starts_at <= now() AND (a.ends_at IS NULL OR a.ends_at > now())
		  AND NOT EXISTS (SELECT 1 FROM announcement_dismissals d WHERE d.announcement_id = a.id AND d.user_id = $1 AND a.dismissible)
		ORDER BY a.starts_at DESC LIMIT 50`, userID)
	if err != nil {
		return nil, err
	}
	out := []Announcement{}
	defer rows.Close()
	for rows.Next() {
		var a Announcement
		var raw []byte
		if err := rows.Scan(&a.ID, &a.Title, &a.Body, &a.LinkURL, &a.LinkLabel, &a.Tone, &a.Placement, &a.Dismissible, &a.StartsAt, &a.EndsAt, &raw); err != nil {
			return nil, err
		}
		var aud Audience
		_ = json.Unmarshal(raw, &aud)
		if aud.Matches(t) {
			out = append(out, a)
		}
	}
	return out, rows.Err()
}

var errNoAnnouncement = errs.NotFound("announcement_not_found", "Announcement not found.")

// Dismiss hides an announcement for the user (everywhere they work).
func (s *Service) Dismiss(ctx context.Context, id, userID uuid.UUID) error {
	tag, err := s.platform.Exec(ctx, `INSERT INTO announcement_dismissals (announcement_id, user_id)
		SELECT id, $2 FROM announcements WHERE id = $1 AND dismissible ON CONFLICT DO NOTHING`, id, userID)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		var exists bool
		if err := s.platform.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM announcements WHERE id = $1 AND dismissible)`, id).Scan(&exists); err != nil {
			return err
		}
		if !exists {
			return errNoAnnouncement
		}
	}
	return nil
}
