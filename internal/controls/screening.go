package controls

import (
	"context"
	"encoding/json"
	"errors"
	"net/netip"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sooquna/sooquna/internal/platform/errs"
	"github.com/sooquna/sooquna/internal/platform/ids"
)

// ErrBlocked is deliberately vague: it doesn't say which detail matched.
var ErrBlocked = errs.Forbidden("signup_blocked", "We can't create an account with these details. If you think this is a mistake, contact support.")

// CheckSignup refuses blocklisted emails, email domains and IP addresses.
func (s *Service) CheckSignup(ctx context.Context, email string, ip netip.Addr) error {
	email = strings.ToLower(strings.TrimSpace(email))
	_, domain, _ := strings.Cut(email, "@")
	var blocked bool
	err := s.platform.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM blocklist_entries WHERE
		(kind = 'email' AND value = $1) OR (kind = 'email_domain' AND (value = $2 OR $2 LIKE '%.' || value)) OR (kind = 'ip' AND value = $3))`,
		email, domain, ipText(ip)).Scan(&blocked)
	if err != nil {
		// Screening never takes signup down: log and let it through.
		s.log.WarnContext(ctx, "signup screening unavailable", "error", err)
		return nil
	}
	if blocked {
		return ErrBlocked
	}
	return nil
}

// DomainBlocked reports a blocklisted custom domain (connecting it is refused).
func (s *Service) DomainBlocked(ctx context.Context, host string) bool {
	host = strings.ToLower(strings.TrimSuffix(strings.TrimSpace(host), "."))
	var blocked bool
	err := s.platform.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM blocklist_entries WHERE kind = 'domain' AND ($1 = value OR $1 LIKE '%.' || value))`, host).Scan(&blocked)
	return err == nil && blocked
}

func ipText(ip netip.Addr) string {
	if !ip.IsValid() {
		return ""
	}
	return ip.String()
}

// RaiseFlag records a trust signal. A store has one open flag per source:
// repeated signals add up to its score (capped at 100) and keep the details
// of the latest one.
func (s *Service) RaiseFlag(ctx context.Context, storeID uuid.UUID, source string, score int, details map[string]any) error {
	raw, _ := json.Marshal(details)
	score = max(0, min(score, 100))
	_, err := s.platform.Exec(ctx, `INSERT INTO trust_flags (id, store_id, source, score, details) VALUES ($1, $2, $3, $4, $5)
		ON CONFLICT (store_id, source) WHERE status IN ('open', 'reviewing')
		DO UPDATE SET score = least(100, trust_flags.score + excluded.score / 2), details = excluded.details`,
		ids.New(), storeID, source, score, raw)
	return err
}

// ScreenNewStore runs the signup checks on a store that was just created:
// a name with prohibited keywords, or an owner who ran a store we took down.
// It flags for review; it never blocks (false positives cost merchants).
func (s *Service) ScreenNewStore(ctx context.Context, storeID uuid.UUID, name, ownerEmail string) {
	if hits := s.keywordHits(ctx, name); len(hits) > 0 {
		if err := s.RaiseFlag(ctx, storeID, "signup_keywords", 40, map[string]any{"store_name": name, "keywords": hits}); err != nil {
			s.log.WarnContext(ctx, "raise trust flag", "error", err)
		}
	}
	var prior int
	err := s.platform.QueryRow(ctx, `SELECT count(*) FROM trust_flags f JOIN stores st ON st.id = f.store_id
		JOIN store_members m ON m.store_id = st.id AND m.kind = 'owner'
		JOIN users u ON u.id = m.user_id
		WHERE f.status = 'actioned' AND lower(u.email) = lower($1) AND st.id <> $2`, ownerEmail, storeID).Scan(&prior)
	if err != nil {
		s.log.WarnContext(ctx, "repeat offender check", "error", err)
		return
	}
	if prior > 0 {
		if err := s.RaiseFlag(ctx, storeID, "repeat_owner", 70, map[string]any{"owner_email": ownerEmail, "prior_actioned_stores": prior}); err != nil {
			s.log.WarnContext(ctx, "raise trust flag", "error", err)
		}
	}
}

// Keywords are platform_settings["prohibited_keywords"]: {"keywords": [...]}.
func (s *Service) prohibitedKeywords(ctx context.Context) []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.kwAt.IsZero() && s.now().Sub(s.kwAt) < 5*time.Minute {
		return s.keywords
	}
	var raw []byte
	err := s.platform.QueryRow(ctx, `SELECT value FROM platform_settings WHERE key = 'prohibited_keywords'`).Scan(&raw)
	var v struct {
		Keywords []string `json:"keywords"`
	}
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return s.keywords
	}
	_ = json.Unmarshal(raw, &v)
	kws := make([]string, 0, len(v.Keywords))
	for _, k := range v.Keywords {
		if k = strings.ToLower(strings.TrimSpace(k)); k != "" {
			kws = append(kws, k)
		}
	}
	s.keywords, s.kwAt = kws, s.now()
	return kws
}

func (s *Service) keywordHits(ctx context.Context, text string) []string {
	text = " " + strings.ToLower(text) + " "
	var hits []string
	for _, k := range s.prohibitedKeywords(ctx) {
		if strings.Contains(text, k) {
			hits = append(hits, k)
		}
	}
	return hits
}
