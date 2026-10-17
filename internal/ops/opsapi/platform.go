package opsapi

import (
	"encoding/json"
	"net/http"
	"net/http/httputil"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sooquna/sooquna/internal/controls"
	"github.com/sooquna/sooquna/internal/platform/errs"
	"github.com/sooquna/sooquna/internal/platform/ids"
)

// ---------- feature flags ----------

var flagKeyRe = regexp.MustCompile(`^[a-z][a-z0-9_.]{1,79}$`)

func (s *Service) httpFlags(_ http.ResponseWriter, r *http.Request, _ Operator) (any, error) {
	list, err := s.rows(r, `SELECT key, description, enabled, rules, updated_by, created_at, updated_at, version FROM feature_flags ORDER BY key`)
	return map[string]any{"data": list}, err
}

func (s *Service) httpSaveFlag(_ http.ResponseWriter, r *http.Request, o Operator) (any, error) {
	key := chiParam(r, "key")
	if !flagKeyRe.MatchString(key) {
		return nil, errs.Invalid("invalid_key", "Flag keys are lowercase letters, digits, _ and . (e.g. checkout.new_flow).")
	}
	var in struct {
		Description string         `json:"description"`
		Enabled     bool           `json:"enabled"`
		Rules       controls.Rules `json:"rules"`
	}
	if err := readJSON(r, &in); err != nil {
		return nil, err
	}
	if in.Rules.Percentage < 0 || in.Rules.Percentage > 100 {
		return nil, errs.Invalid("invalid_rules", "Percentage is 0 to 100.")
	}
	rules, _ := json.Marshal(in.Rules)
	_, err := s.d.Platform.Exec(r.Context(), `INSERT INTO feature_flags (key, description, enabled, rules, updated_by) VALUES ($1, $2, $3, $4, $5)
		ON CONFLICT (key) DO UPDATE SET description = excluded.description, enabled = excluded.enabled, rules = excluded.rules,
		  updated_by = excluded.updated_by, version = feature_flags.version + 1`, key, in.Description, in.Enabled, rules, o.Email)
	return nil, err
}

func (s *Service) httpDeleteFlag(_ http.ResponseWriter, r *http.Request, _ Operator) (any, error) {
	tag, err := s.d.Platform.Exec(r.Context(), `DELETE FROM feature_flags WHERE key = $1`, chiParam(r, "key"))
	if err == nil && tag.RowsAffected() == 0 {
		err = errs.NotFound("not_found", "Flag not found.")
	}
	return nil, err
}

// ---------- announcements ----------

func (s *Service) httpAnnouncements(_ http.ResponseWriter, r *http.Request, _ Operator) (any, error) {
	list, err := s.rows(r, `SELECT a.id, a.title, a.body, a.link_url, a.link_label, a.tone, a.placement, a.audience, a.starts_at, a.ends_at,
		a.dismissible, a.created_by, a.updated_at, a.version,
		(SELECT count(*) FROM announcement_dismissals d WHERE d.announcement_id = a.id) AS dismissals
		FROM announcements a ORDER BY a.starts_at DESC LIMIT 200`)
	return map[string]any{"data": list}, err
}

func (s *Service) httpSaveAnnouncement(_ http.ResponseWriter, r *http.Request, o Operator) (any, error) {
	var in struct {
		Title       string            `json:"title"`
		Body        string            `json:"body"`
		LinkURL     string            `json:"link_url"`
		LinkLabel   string            `json:"link_label"`
		Tone        string            `json:"tone"`
		Placement   string            `json:"placement"`
		Audience    controls.Audience `json:"audience"`
		StartsAt    *time.Time        `json:"starts_at"`
		EndsAt      *time.Time        `json:"ends_at"`
		Dismissible bool              `json:"dismissible"`
		Version     int               `json:"version"`
	}
	if err := readJSON(r, &in); err != nil {
		return nil, err
	}
	in.Title = strings.TrimSpace(in.Title)
	if in.Title == "" || len(in.Title) > 200 || len(in.Body) > 4000 {
		return nil, errs.Invalid("invalid_announcement", "Give a title (up to 200 characters) and a body up to 4,000.")
	}
	if in.LinkURL != "" && !strings.HasPrefix(in.LinkURL, "https://") {
		return nil, errs.Invalid("invalid_link", "Links must start with https://.")
	}
	if in.Tone == "" {
		in.Tone = "info"
	}
	if in.Placement == "" {
		in.Placement = "banner"
	}
	starts := s.now()
	if in.StartsAt != nil {
		starts = *in.StartsAt
	}
	if in.EndsAt != nil && !in.EndsAt.After(starts) {
		return nil, errs.Invalid("invalid_dates", "It must end after it starts.")
	}
	aud, _ := json.Marshal(in.Audience)
	if aid := chiParam(r, "aid"); aid != "" {
		id, err := uuid.Parse(aid)
		if err != nil {
			return nil, errs.NotFound("not_found", "Announcement not found.")
		}
		tag, err := s.d.Platform.Exec(r.Context(), `UPDATE announcements SET title = $2, body = $3, link_url = $4, link_label = $5, tone = $6,
			placement = $7, audience = $8, starts_at = $9, ends_at = $10, dismissible = $11, version = version + 1
			WHERE id = $1 AND version = $12`, id, in.Title, in.Body, in.LinkURL, in.LinkLabel, in.Tone, in.Placement, aud, starts, in.EndsAt,
			in.Dismissible, in.Version)
		if err != nil {
			return nil, errs.Invalid("invalid_announcement", "Check the tone (info, success, warning, critical) and placement (banner, feed).")
		}
		if tag.RowsAffected() == 0 {
			return nil, errs.Conflict("version_conflict", "Someone changed this announcement. Reload and try again.")
		}
		return map[string]any{"id": id}, nil
	}
	id := ids.New()
	_, err := s.d.Platform.Exec(r.Context(), `INSERT INTO announcements (id, title, body, link_url, link_label, tone, placement, audience,
		starts_at, ends_at, dismissible, created_by) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12)`,
		id, in.Title, in.Body, in.LinkURL, in.LinkLabel, in.Tone, in.Placement, aud, starts, in.EndsAt, in.Dismissible, o.Email)
	if err != nil {
		return nil, errs.Invalid("invalid_announcement", "Check the tone (info, success, warning, critical) and placement (banner, feed).")
	}
	return map[string]any{"id": id}, nil
}

func (s *Service) httpEndAnnouncement(_ http.ResponseWriter, r *http.Request, _ Operator) (any, error) {
	id, err := uuidArg(r, "aid")
	if err != nil {
		return nil, err
	}
	_, err = s.d.Platform.Exec(r.Context(), `UPDATE announcements SET ends_at = now(), starts_at = least(starts_at, now() - interval '1 second'),
		version = version + 1 WHERE id = $1 AND (ends_at IS NULL OR ends_at > now())`, id)
	return nil, err
}

// ---------- maintenance ----------

func (s *Service) httpMaintenance(_ http.ResponseWriter, r *http.Request, _ Operator) (any, error) {
	var m controls.Maintenance
	err := s.setting(r.Context(), "maintenance", &m)
	return m, err
}

func (s *Service) httpSetMaintenance(_ http.ResponseWriter, r *http.Request, o Operator) (any, error) {
	var in controls.Maintenance
	if err := readJSON(r, &in); err != nil {
		return nil, err
	}
	if len(in.Message) > 500 {
		return nil, errs.Invalid("invalid_message", "Keep the message under 500 characters.")
	}
	return in, s.saveSetting(r.Context(), "maintenance", in, o.Email)
}

// ---------- jobs ----------

func (s *Service) httpJobs(_ http.ResponseWriter, r *http.Request, _ Operator) (any, error) {
	states, err := s.rows(r, `SELECT state::text AS state, count(*) AS jobs FROM river_job GROUP BY state ORDER BY state`)
	if err != nil {
		return nil, err
	}
	kinds, err := s.rows(r, `SELECT kind, count(*) FILTER (WHERE state IN ('available', 'scheduled', 'retryable')) AS waiting,
		count(*) FILTER (WHERE state = 'running') AS running, count(*) FILTER (WHERE state = 'discarded' AND finalized_at > now() - interval '1 day') AS discarded_24h,
		min(scheduled_at) FILTER (WHERE state = 'available') AS oldest_waiting
		FROM river_job GROUP BY kind ORDER BY 4 DESC, 2 DESC LIMIT 100`)
	if err != nil {
		return nil, err
	}
	failed, err := s.rows(r, `SELECT id, kind, state::text AS state, attempt, max_attempts, errors[array_upper(errors, 1)] ->> 'error' AS last_error,
		coalesce(finalized_at, scheduled_at) AS at, args ->> 'store_id' AS store_id
		FROM river_job WHERE state IN ('discarded', 'retryable') ORDER BY coalesce(finalized_at, scheduled_at) DESC LIMIT 100`)
	if err != nil {
		return nil, err
	}
	return map[string]any{"states": states, "kinds": kinds, "failed": failed, "river_ui": s.cfg.RiverUIURL != ""}, nil
}

func (s *Service) httpRetryJob(_ http.ResponseWriter, r *http.Request, _ Operator) (any, error) {
	id, err := strconv.ParseInt(chiParam(r, "jid"), 10, 64)
	if err != nil {
		return nil, errs.NotFound("not_found", "Job not found.")
	}
	if _, err := s.d.Jobs.JobRetry(r.Context(), id); err != nil {
		return nil, errs.Invalid("retry_failed", err.Error())
	}
	return nil, nil
}

// httpRiverUI embeds the job dashboard (riverui on loopback); changes need
// the jobs permission, everyone else gets it read-only.
func (s *Service) httpRiverUI(w http.ResponseWriter, r *http.Request, o Operator) (any, error) {
	if s.cfg.RiverUIURL == "" {
		return nil, errs.NotFound("river_ui_off", "The job dashboard isn't configured (OPS_RIVER_UI_URL).")
	}
	if r.Method != http.MethodGet && r.Method != http.MethodHead && !o.Can(PermJobsManage) {
		return nil, errs.Forbidden("read_only", "The job dashboard is read-only for your role.")
	}
	target, err := url.Parse(s.cfg.RiverUIURL)
	if err != nil {
		return nil, err
	}
	proxy := httputil.NewSingleHostReverseProxy(target)
	req := r.Clone(r.Context())
	req.URL.Path = "/" + chiParam(r, "*")
	req.Header.Del("Authorization")
	req.Header.Del("X-Ops-Reauth")
	proxy.ServeHTTP(w, req)
	return streamed, nil
}

// ---------- health ----------

func (s *Service) httpWebhooksHealth(_ http.ResponseWriter, r *http.Request, _ Operator) (any, error) {
	byTopic, err := s.rows(r, `SELECT topic, count(*) AS deliveries, count(*) FILTER (WHERE success) AS delivered,
		round(avg(latency_ms)) AS avg_latency_ms FROM webhook_deliveries WHERE created_at > now() - interval '24 hours'
		GROUP BY topic ORDER BY 2 DESC LIMIT 60`)
	if err != nil {
		return nil, err
	}
	failing, err := s.rows(r, `SELECT w.store_id, st.handle::text AS handle, w.id, w.topic, w.endpoint, w.status, w.failure_since, w.disabled_at,
		coalesce(a.name, '') AS app
		FROM webhook_subscriptions w JOIN stores st ON st.id = w.store_id LEFT JOIN apps a ON a.store_id = w.store_id AND a.id = w.app_id
		WHERE w.failure_since IS NOT NULL OR w.status = 'disabled' ORDER BY coalesce(w.disabled_at, w.failure_since) DESC LIMIT 200`)
	return map[string]any{"by_topic": byTopic, "failing": failing}, err
}

func (s *Service) httpEmailHealth(_ http.ResponseWriter, r *http.Request, _ Operator) (any, error) {
	byStatus, err := s.rows(r, `SELECT channel, status::text AS status, count(*) AS messages FROM messages
		WHERE created_at > now() - interval '7 days' GROUP BY channel, status ORDER BY channel, 3 DESC`)
	if err != nil {
		return nil, err
	}
	daily, err := s.rows(r, `SELECT date_trunc('day', created_at) AS day, count(*) AS sent,
		count(*) FILTER (WHERE status::text IN ('bounced', 'complained', 'failed')) AS problems
		FROM messages WHERE created_at > now() - interval '14 days' AND channel = 'email' GROUP BY 1 ORDER BY 1`)
	if err != nil {
		return nil, err
	}
	var suppressed int64
	_ = s.d.Platform.QueryRow(r.Context(), `SELECT count(*) FROM suppressions`).Scan(&suppressed)
	return map[string]any{"by_status": byStatus, "daily": daily, "suppressions": suppressed}, nil
}

// ---------- catalogs ----------

func (s *Service) httpLibraryThemes(_ http.ResponseWriter, r *http.Request, _ Operator) (any, error) {
	list, err := s.rows(r, `SELECT t.key, t.version, t.name, t.is_default, t.latest, t.created_at,
		(SELECT count(*) FROM themes th WHERE th.library_key = t.key AND th.library_version = t.version) AS installs
		FROM library_themes t ORDER BY t.key, t.created_at DESC`)
	return map[string]any{"data": list}, err
}

// httpUpdateLibraryTheme publishes a version (latest: new stores and
// "update available" use it) and/or makes the theme the default.
func (s *Service) httpUpdateLibraryTheme(_ http.ResponseWriter, r *http.Request, _ Operator) (any, error) {
	ctx := r.Context()
	key := chiParam(r, "tid")
	var in struct {
		Version string `json:"version"`
		Latest  bool   `json:"latest"`
		Default bool   `json:"default"`
	}
	if err := readJSON(r, &in); err != nil {
		return nil, err
	}
	return nil, pgx.BeginFunc(ctx, s.d.Platform, func(tx pgx.Tx) error {
		var ok bool
		if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM library_themes WHERE key = $1 AND version = $2)`, key, in.Version).Scan(&ok); err != nil {
			return err
		}
		if !ok {
			return errs.NotFound("not_found", "Theme version not found.")
		}
		if in.Latest {
			if _, err := tx.Exec(ctx, `UPDATE library_themes SET latest = false WHERE key = $1 AND latest`, key); err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, `UPDATE library_themes SET latest = true WHERE key = $1 AND version = $2`, key, in.Version); err != nil {
				return err
			}
		}
		if in.Default {
			if _, err := tx.Exec(ctx, `UPDATE library_themes SET is_default = (key = $1)`, key); err != nil {
				return err
			}
		}
		return nil
	})
}

func (s *Service) httpTaxonomy(_ http.ResponseWriter, r *http.Request, _ Operator) (any, error) {
	q := strings.TrimSpace(r.URL.Query().Get("q"))
	list, err := s.rows(r, `SELECT c.id, c.parent_id, c.level, c.name_en, c.names, c.full_name_en,
		(SELECT count(*) FROM products p WHERE p.category_id = c.id AND p.deleted_at IS NULL) AS products
		FROM taxonomy_categories c WHERE ($1 = '' AND c.level = 0) OR ($1 <> '' AND (c.full_name_en ILIKE '%' || $1 || '%'
		  OR c.full_names::text ILIKE '%' || $1 || '%'))
		ORDER BY c.full_name_en LIMIT 200`, q)
	if err != nil {
		return nil, err
	}
	var total int64
	_ = s.d.Platform.QueryRow(r.Context(), `SELECT count(*) FROM taxonomy_categories`).Scan(&total)
	// Translated names per language (the phrasebooks: names/<code>.json).
	translated, err := s.rows(r, `SELECT key AS language, count(*) AS names FROM taxonomy_categories, jsonb_object_keys(names) key
		WHERE $1::text IS NOT NULL GROUP BY key ORDER BY key`, "")
	return map[string]any{"data": list, "total": total, "translated": translated}, err
}

func (s *Service) httpTaxRates(_ http.ResponseWriter, r *http.Request, _ Operator) (any, error) {
	list, err := s.rows(r, `SELECT id, country, region, rate, name, names, effective_from, effective_to FROM tax_rates
		WHERE $1 = '' OR country = upper($1) ORDER BY country, region, effective_from DESC`, r.URL.Query().Get("country"))
	return map[string]any{"data": list}, err
}

func (s *Service) httpProviders(_ http.ResponseWriter, r *http.Request, _ Operator) (any, error) {
	var avail controls.ProviderAvailability
	if err := s.setting(r.Context(), "provider_availability", &avail); err != nil {
		return nil, err
	}
	usage, err := s.rows(r, `SELECT 'payments' AS kind, provider AS name, count(*) FILTER (WHERE enabled) AS enabled_stores FROM payment_providers GROUP BY provider
		UNION ALL SELECT 'couriers', carrier, count(*) FILTER (WHERE enabled) FROM carrier_accounts GROUP BY carrier`)
	if err != nil {
		return nil, err
	}
	return map[string]any{"payments": s.d.Services.Payments.Catalog(), "couriers": s.d.Services.Couriers.Catalog(), "rules": avail, "usage": usage}, nil
}

func (s *Service) httpSaveProviders(_ http.ResponseWriter, r *http.Request, o Operator) (any, error) {
	var in controls.ProviderAvailability
	if err := readJSON(r, &in); err != nil {
		return nil, err
	}
	for _, rules := range []map[string]controls.ProviderRule{in.Payments, in.Couriers} {
		for name, rule := range rules {
			for _, c := range rule.DisabledCountries {
				if len(c) != 2 {
					return nil, errs.Invalid("invalid_country", "Countries are two-letter codes ("+name+").")
				}
			}
		}
	}
	return in, s.saveSetting(r.Context(), "provider_availability", in, o.Email)
}
