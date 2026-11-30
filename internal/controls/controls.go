// Package controls is what Sooquna staff steer the platform with (specs 31),
// as merchants and signup see it: feature flags, announcements, maintenance
// mode, blocklists and trust & safety signals. The ops console writes these
// tables; this package only reads them (plus dismissals and trust flags).
package controls

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/json"
	"errors"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sooquna/sooquna/internal/platform/netsafe"
	"github.com/sooquna/sooquna/internal/tenancy"
)

// cacheTTL bounds how long a change in the console takes to apply.
const cacheTTL = 15 * time.Second

type Service struct {
	platform *pgxpool.Pool
	log      *slog.Logger
	now      func() time.Time

	mu       sync.Mutex
	flags    map[string]Flag
	flagsAt  time.Time
	maint    Maintenance
	maintAt  time.Time
	keywords []string
	kwAt     time.Time
	prov     ProviderAvailability
	provAt   time.Time

	// Google Safe Browsing (safebrowsing.go); no key: off.
	sbKey  string
	sbURL  string
	sbHTTP *netsafe.Client
}

func NewService(platform *pgxpool.Pool, log *slog.Logger) *Service {
	return &Service{platform: platform, log: log, now: time.Now}
}

// ---------- feature flags ----------

// Rules target a flag beyond its global default.
type Rules struct {
	Stores     []uuid.UUID `json:"stores,omitempty"`  // always on for these
	Exclude    []uuid.UUID `json:"exclude,omitempty"` // always off for these
	Plans      []string    `json:"plans,omitempty"`
	Countries  []string    `json:"countries,omitempty"`
	Percentage int         `json:"percentage,omitempty"` // of matching stores, stable per store
}

type Flag struct {
	Key     string `json:"key"`
	Enabled bool   `json:"enabled"` // on for every store (exclusions aside)
	Rules   Rules  `json:"rules"`
}

// Target is what flags and announcements are matched against.
type Target struct {
	StoreID     uuid.UUID
	Plan        string
	Country     string
	Status      tenancy.Status
	Development bool
}

func (s *Service) loadFlags(ctx context.Context) (map[string]Flag, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.flags != nil && s.now().Sub(s.flagsAt) < cacheTTL {
		return s.flags, nil
	}
	rows, err := s.platform.Query(ctx, `SELECT key, enabled, rules FROM feature_flags`)
	if err != nil {
		return nil, err
	}
	out := map[string]Flag{}
	for rows.Next() {
		var f Flag
		var raw []byte
		if err := rows.Scan(&f.Key, &f.Enabled, &raw); err != nil {
			rows.Close()
			return nil, err
		}
		_ = json.Unmarshal(raw, &f.Rules)
		out[f.Key] = f
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, err
	}
	s.flags, s.flagsAt = out, s.now()
	return out, nil
}

// Evaluate decides one flag for a target.
func (f Flag) Evaluate(t Target) bool {
	if slices.Contains(f.Rules.Exclude, t.StoreID) {
		return false
	}
	if slices.Contains(f.Rules.Stores, t.StoreID) || f.Enabled {
		return true
	}
	targeted := len(f.Rules.Plans) > 0 || len(f.Rules.Countries) > 0 || f.Rules.Percentage > 0
	if !targeted {
		return false
	}
	if len(f.Rules.Plans) > 0 && !slices.Contains(f.Rules.Plans, t.Plan) {
		return false
	}
	if len(f.Rules.Countries) > 0 && !slices.ContainsFunc(f.Rules.Countries, func(c string) bool { return strings.EqualFold(c, t.Country) }) {
		return false
	}
	if f.Rules.Percentage > 0 && f.Rules.Percentage < 100 {
		return bucket(f.Key, t.StoreID) < f.Rules.Percentage
	}
	return true
}

// bucket places a store in 0..99 for a flag: stable, and independent between
// flags (the same stores don't get every experiment).
func bucket(key string, store uuid.UUID) int {
	h := sha256.Sum256(append([]byte(key+":"), store[:]...))
	return int(binary.BigEndian.Uint32(h[:4]) % 100)
}

// Enabled reports one flag for a target; unknown flags are off.
func (s *Service) Enabled(ctx context.Context, key string, t Target) bool {
	flags, err := s.loadFlags(ctx)
	if err != nil {
		s.log.WarnContext(ctx, "feature flags unavailable", "error", err)
		return false
	}
	f, ok := flags[key]
	return ok && f.Evaluate(t)
}

// EnabledFor lists the flags that are on for a target.
func (s *Service) EnabledFor(ctx context.Context, t Target) ([]string, error) {
	flags, err := s.loadFlags(ctx)
	if err != nil {
		return nil, err
	}
	out := []string{}
	for k, f := range flags {
		if f.Evaluate(t) {
			out = append(out, k)
		}
	}
	slices.Sort(out)
	return out, nil
}

// TargetOf reads a store's plan for targeting.
func (s *Service) TargetOf(ctx context.Context, sc tenancy.StoreContext) Target {
	t := Target{StoreID: sc.ID, Country: sc.Country, Status: sc.Status, Development: sc.Development}
	err := s.platform.QueryRow(ctx, `SELECT p.key FROM subscriptions su JOIN plans p ON p.id = su.plan_id WHERE su.store_id = $1`, sc.ID).Scan(&t.Plan)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		s.log.WarnContext(ctx, "store plan for targeting", "error", err)
	}
	return t
}

// InvalidateCache makes the next read hit the database (tests, the console).
func (s *Service) InvalidateCache() {
	s.mu.Lock()
	s.flags, s.maintAt, s.kwAt, s.provAt = nil, time.Time{}, time.Time{}, time.Time{}
	s.mu.Unlock()
}

// ResetCache drops the cached flags, so the next check reads the console's
// current values (tests).
func (s *Service) ResetCache() {
	s.mu.Lock()
	s.flags = nil
	s.mu.Unlock()
}
