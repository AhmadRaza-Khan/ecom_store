package notify

// The store's WhatsApp number health (specs-v2/58, 31). Meta rates each
// number's quality (GREEN, YELLOW, RED) from customers blocking and
// reporting it, and caps the business-started conversations it may open a
// day (TIER_250, TIER_1K…). A drop throttles or stops sending, so staff are
// told at once: from Meta's webhooks when the merchant's app subscribes to
// them, and from a daily check otherwise. Template reviews arriving by
// webhook update the template list straight away.

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/riverqueue/river"

	"github.com/sooquna/sooquna/internal/authz"
	"github.com/sooquna/sooquna/internal/platform/db"
)

// waAccountEvent is the value of Meta's account webhooks:
// phone_number_quality_update, account_update, message_template_status_update.
type waAccountEvent struct {
	Event            string `json:"event"`
	CurrentLimit     string `json:"current_limit"`
	TemplateName     string `json:"message_template_name"`
	TemplateLanguage string `json:"message_template_language"`
	Reason           string `json:"reason"`
	BanInfo          struct {
		State string `json:"waba_ban_state"`
	} `json:"ban_info"`
}

var qualityRank = map[string]int{"GREEN": 3, "YELLOW": 2, "RED": 1}

// limitRank orders Meta's messaging limits (higher: more chats a day).
func limitRank(l string) int {
	return map[string]int{"TIER_50": 1, "TIER_250": 2, "TIER_1K": 3, "TIER_10K": 4, "TIER_100K": 5, "TIER_UNLIMITED": 6}[strings.ToUpper(l)]
}

func (s *Service) accountEvent(ctx context.Context, tx db.TenantTx, r waRow, field string, ev waAccountEvent) error {
	switch field {
	case "phone_number_quality_update":
		quality := r.quality
		switch strings.ToUpper(ev.Event) {
		case "FLAGGED":
			quality = "YELLOW"
		case "UNFLAGGED":
			quality = "GREEN"
		}
		return s.setHealth(ctx, tx, r, quality, cmpStr(ev.CurrentLimit, r.limit))
	case "account_update":
		if e := strings.ToUpper(ev.Event); strings.Contains(e, "RESTRICT") || strings.Contains(e, "DISABLE") || ev.BanInfo.State != "" {
			return s.Notify(ctx, tx, AdminNotification{Type: "whatsapp_account", Permission: authz.SettingsNotifications, Severity: "critical",
				Title: "Meta restricted your WhatsApp Business account. Messages may not go out: check WhatsApp Manager.",
				Vars:  map[string]string{"event": strings.ToLower(cmpStr(ev.BanInfo.State, ev.Event))}})
		}
	case "message_template_status_update":
		return s.templateReviewed(ctx, tx, r, ev)
	}
	return nil
}

// templateReviewed applies a template review to the stored states.
func (s *Service) templateReviewed(ctx context.Context, tx db.TenantTx, r waRow, ev waAccountEvent) error {
	status := strings.ToUpper(ev.Event)
	if status == "" || ev.TemplateName == "" {
		return nil
	}
	changed := false
	for k, st := range r.templates {
		if st.Name != ev.TemplateName {
			continue
		}
		if st.Languages == nil {
			st.Languages = map[string]string{}
		}
		st.Languages[ev.TemplateLanguage] = status
		if status == "REJECTED" {
			st.Reason = strings.ToLower(strings.ReplaceAll(ev.Reason, "_", " "))
		}
		r.templates[k], changed = st, true
	}
	if !changed {
		return nil
	}
	raw, err := json.Marshal(r.templates)
	if err != nil {
		return err
	}
	_, err = tx.Exec(ctx, `UPDATE whatsapp_settings SET templates = $1`, raw)
	return err
}

// setHealth stores the number's quality and limit, telling staff when
// either drops.
func (s *Service) setHealth(ctx context.Context, tx db.TenantTx, r waRow, quality, limit string) error {
	quality, limit = strings.ToUpper(quality), strings.ToUpper(limit)
	if _, ok := qualityRank[quality]; !ok && quality != "UNKNOWN" {
		quality = r.quality
	}
	if _, err := tx.Exec(ctx, `UPDATE whatsapp_settings SET quality_rating = $1, messaging_limit = $2, quality_checked_at = now()`, quality, limit); err != nil {
		return err
	}
	worse := r.quality != "" && qualityRank[quality] > 0 && qualityRank[quality] < qualityRank[r.quality]
	lower := r.limit != "" && limitRank(limit) > 0 && limitRank(limit) < limitRank(r.limit)
	if !worse && !lower {
		return nil
	}
	typ, sev := "whatsapp_quality", "warning"
	title := "Your WhatsApp number's quality dropped to " + strings.ToLower(quality) +
		". Customers are blocking or reporting your messages: send fewer marketing messages, and only to people who asked."
	if quality == "RED" {
		sev = "critical"
	}
	if !worse {
		typ, title = "whatsapp_limit", "Meta lowered your WhatsApp messaging limit to "+humanLimit(limit)+" new conversations a day."
	}
	return s.Notify(ctx, tx, AdminNotification{Type: typ, Permission: authz.SettingsNotifications, Severity: sev, Title: title,
		Vars: map[string]string{"quality": strings.ToLower(quality), "limit": humanLimit(limit)}})
}

func humanLimit(l string) string {
	v := strings.TrimPrefix(strings.ToUpper(l), "TIER_")
	if v == "UNLIMITED" {
		return "unlimited"
	}
	return strings.ReplaceAll(v, "K", ",000")
}

// CheckWhatsAppHealth asks Meta for the number's quality and limit.
func (s *Service) CheckWhatsAppHealth(ctx context.Context, storeID uuid.UUID) error {
	var res struct {
		Quality string `json:"quality_rating"`
		Limit   string `json:"messaging_limit_tier"`
	}
	if err := s.WhatsAppGraph(ctx, storeID, http.MethodGet, "/{phone}?fields=quality_rating,messaging_limit_tier", nil, &res); err != nil {
		return err
	}
	return s.tdb.WithStore(ctx, storeID, func(tx db.TenantTx) error {
		r, err := loadWA(ctx, tx)
		if err != nil {
			return err
		}
		return s.setHealth(ctx, tx, r, res.Quality, cmpStr(res.Limit, r.limit))
	})
}

// HealthArgs checks every connected number once a day.
type HealthArgs struct{}

func (HealthArgs) Kind() string { return "notify.whatsapp_health" }

func HealthJob() *river.PeriodicJob {
	return river.NewPeriodicJob(river.PeriodicInterval(6*time.Hour),
		func() (river.JobArgs, *river.InsertOpts) { return HealthArgs{}, nil }, nil)
}

type HealthWorker struct {
	river.WorkerDefaults[HealthArgs]
	Notify *Service
	Pool   *pgxpool.Pool // platform role: across stores
}

func (w *HealthWorker) Work(ctx context.Context, _ *river.Job[HealthArgs]) error {
	rows, err := w.Pool.Query(ctx, `SELECT store_id FROM whatsapp_settings WHERE status = 'connected' AND enabled
		AND (quality_checked_at IS NULL OR quality_checked_at < now() - interval '20 hours')`)
	if err != nil {
		return err
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[uuid.UUID])
	if err != nil {
		return err
	}
	for _, id := range ids {
		if err := w.Notify.CheckWhatsAppHealth(ctx, id); err != nil {
			w.Notify.log.WarnContext(ctx, "whatsapp health check", "store_id", id, "error", err)
		}
	}
	return nil
}

func clipStr(s string, n int) string {
	if len(s) > n {
		return s[:n]
	}
	return s
}
