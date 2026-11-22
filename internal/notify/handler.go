package notify

import (
	"context"
	"encoding/json"
	"net/http"
	"strconv"
	"time"

	"github.com/go-chi/chi/v5"
	"github.com/google/uuid"

	"github.com/sooquna/sooquna/internal/audit"
	"github.com/sooquna/sooquna/internal/authz"
	"github.com/sooquna/sooquna/internal/notify/notifydb"
	"github.com/sooquna/sooquna/internal/platform/db"
	"github.com/sooquna/sooquna/internal/platform/errs"
	"github.com/sooquna/sooquna/internal/platform/httpx"
	"github.com/sooquna/sooquna/internal/platform/i18n"
	"github.com/sooquna/sooquna/internal/tenancy"
)

// Types merchants can switch off (account and security emails cannot).
var ConfigurableTypes = []string{"trial_ending", "trial_ended", "collaborator_request", "transfer_accepted", "inventory_low_stock",
	"shipping_update", "out_for_delivery", "delivered", "invoice_issued"}

func (s *Service) StoreRoutes(rt *authz.Router) {
	personal := authz.Decl{AnyMember: true, NoAudit: true, Why: "personal read state, not store data"}
	rt.Get("/notifications", authz.Decl{AnyMember: true}, s.httpList)
	rt.Post("/notifications/{id}/read", personal, s.httpRead)
	rt.Post("/notifications/read-all", personal, s.httpReadAll)
	rt.Get("/notifications/settings", authz.Decl{Permission: authz.SettingsNotifications}, s.httpSettings)
	// Push on the caller's own devices (specs-v2/44).
	device := authz.Decl{AnyMember: true, NoAudit: true, Why: "the caller's own device and push choices, not store data"}
	rt.Get("/push/config", authz.Decl{AnyMember: true}, s.httpPushConfig)
	rt.Get("/push/devices", authz.Decl{AnyMember: true}, s.httpPushDevices)
	rt.Post("/push/devices", device, s.httpPushSubscribe)
	rt.Post("/push/devices/remove", device, s.httpPushUnsubscribe)
	rt.Get("/push/prefs", authz.Decl{AnyMember: true}, s.httpPushPrefs)
	rt.Put("/push/prefs", device, s.httpSetPushPrefs)
	rt.Post("/push/test", device, s.httpPushTest)
	rt.Patch("/notifications/settings", authz.Decl{Permission: authz.SettingsNotifications}, s.httpUpdateSettings)
	rt.Get("/messages", authz.Decl{Permission: authz.SettingsNotifications}, s.httpMessages)
	s.whatsAppRoutes(rt)
}

func storeOf(ctx context.Context) uuid.UUID {
	sc, _ := tenancy.FromContext(ctx)
	return sc.ID
}

func caller(r *http.Request) (authz.Effective, uuid.UUID) {
	e, _ := authz.FromContext(r.Context())
	sc, _ := tenancy.FromContext(r.Context())
	return e, sc.ID
}

func perms(e authz.Effective) []string {
	out := make([]string, len(e.Permissions))
	for i, p := range e.Permissions {
		out[i] = string(p)
	}
	return out
}

type notificationView struct {
	ID        uuid.UUID `json:"id"`
	Type      string    `json:"type"`
	Title     string    `json:"title"`
	Body      string    `json:"body"`
	Link      string    `json:"link"`
	Severity  string    `json:"severity"`
	Read      bool      `json:"read"`
	CreatedAt time.Time `json:"created_at"`
}

func (s *Service) httpList(w http.ResponseWriter, r *http.Request) {
	e, storeID := caller(r)
	ctx := r.Context()
	var rows []notifydb.ListAdminNotificationsRow
	var unread int64
	err := s.tdb.WithStore(ctx, storeID, func(tx db.TenantTx) error {
		q := notifydb.New(tx)
		var err error
		if rows, err = q.ListAdminNotifications(ctx, notifydb.ListAdminNotificationsParams{UserID: e.UserID, Permissions: perms(e), Lim: 50}); err != nil {
			return err
		}
		unread, err = q.CountUnreadAdminNotifications(ctx, notifydb.CountUnreadAdminNotificationsParams{UserID: &e.UserID, Permissions: perms(e)})
		return err
	})
	if err != nil {
		httpx.WriteError(w, r, errs.Internal(err))
		return
	}
	// Render in the viewer's language (the admin sends Accept-Language);
	// rows from before vars were stored keep their saved text.
	locale := i18n.Negotiate("", r.Header.Get("Accept-Language"))
	out := make([]notificationView, len(rows))
	for i, n := range rows {
		title := n.Title
		var vars map[string]string
		if key := n.Type + ".title"; json.Unmarshal(n.Vars, &vars) == nil && len(vars) > 0 && Messages.T(locale, key) != key {
			title = Messages.T(locale, key, flatten(vars)...)
		}
		out[i] = notificationView{ID: n.ID, Type: n.Type, Title: title, Body: n.Body, Link: n.Link, Severity: n.Severity, Read: n.Read, CreatedAt: n.CreatedAt}
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"data": out, "unread_count": unread})
}

func (s *Service) httpRead(w http.ResponseWriter, r *http.Request) {
	id, err := uuid.Parse(chi.URLParam(r, "id"))
	if err != nil {
		httpx.WriteError(w, r, errs.NotFound("not_found", "Not found."))
		return
	}
	e, storeID := caller(r)
	ctx := r.Context()
	if err := s.tdb.WithStore(ctx, storeID, func(tx db.TenantTx) error {
		return notifydb.New(tx).MarkAdminNotificationRead(ctx, notifydb.MarkAdminNotificationReadParams{StoreID: storeID, NotificationID: id, UserID: e.UserID})
	}); err != nil {
		httpx.WriteError(w, r, errs.NotFound("not_found", "Not found."))
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Service) httpReadAll(w http.ResponseWriter, r *http.Request) {
	e, storeID := caller(r)
	ctx := r.Context()
	if err := s.tdb.WithStore(ctx, storeID, func(tx db.TenantTx) error {
		return notifydb.New(tx).MarkAllAdminNotificationsRead(ctx, notifydb.MarkAllAdminNotificationsReadParams{UserID: e.UserID, Permissions: perms(e)})
	}); err != nil {
		httpx.WriteError(w, r, errs.Internal(err))
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Service) httpSettings(w http.ResponseWriter, r *http.Request) {
	_, storeID := caller(r)
	ctx := r.Context()
	enabled := map[string]bool{}
	for _, t := range ConfigurableTypes {
		enabled[t] = true
	}
	if err := s.tdb.WithStore(ctx, storeID, func(tx db.TenantTx) error {
		rows, err := notifydb.New(tx).ListNotificationSettings(ctx)
		for _, row := range rows {
			if _, ok := enabled[row.Type]; ok {
				enabled[row.Type] = row.Enabled
			}
		}
		return err
	}); err != nil {
		httpx.WriteError(w, r, errs.Internal(err))
		return
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"email": enabled})
}

func (s *Service) httpUpdateSettings(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Email map[string]bool `json:"email"`
	}
	if err := httpx.DecodeJSON(w, r, &in, 0); err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	allowed := map[string]bool{}
	for _, t := range ConfigurableTypes {
		allowed[t] = true
	}
	_, storeID := caller(r)
	ctx := r.Context()
	err := s.tdb.WithStore(ctx, storeID, func(tx db.TenantTx) error {
		q := notifydb.New(tx)
		for typ, on := range in.Email {
			if !allowed[typ] {
				return errs.Invalid("invalid_type", "Unknown or required notification type: "+typ)
			}
			if err := q.UpsertNotificationSetting(ctx, notifydb.UpsertNotificationSettingParams{StoreID: storeID, Type: typ, Enabled: on}); err != nil {
				return err
			}
		}
		return audit.Write(ctx, tx, audit.Entry{Action: "notifications.settings_updated", ResourceType: "notification_settings",
			Metadata: map[string]any{"email": in.Email}})
	})
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

type messageView struct {
	ID          uuid.UUID  `json:"id"`
	Type        string     `json:"type"`
	Channel     string     `json:"channel"`
	Recipient   string     `json:"recipient"`
	Subject     string     `json:"subject"`
	Status      string     `json:"status"`
	Error       *string    `json:"error,omitempty"`
	RelatedType string     `json:"related_type"`
	RelatedID   string     `json:"related_id"`
	CreatedAt   time.Time  `json:"created_at"`
	SentAt      *time.Time `json:"sent_at,omitempty"`
}

func (s *Service) httpMessages(w http.ResponseWriter, r *http.Request) {
	_, storeID := caller(r)
	ctx := r.Context()
	q := r.URL.Query()
	p := notifydb.ListMessagesParams{Lim: 100}
	if v := q.Get("related_type"); v != "" {
		p.RelatedType = &v
	}
	if v := q.Get("related_id"); v != "" {
		p.RelatedID = &v
	}
	if l, err := strconv.Atoi(q.Get("limit")); err == nil && l > 0 && l <= 250 {
		p.Lim = int32(l) //nolint:gosec // bounded
	}
	var rows []notifydb.Message
	if err := s.tdb.WithStore(ctx, storeID, func(tx db.TenantTx) error {
		var err error
		rows, err = notifydb.New(tx).ListMessages(ctx, p)
		return err
	}); err != nil {
		httpx.WriteError(w, r, errs.Internal(err))
		return
	}
	pii := authz.CanSeePII(ctx)
	out := make([]messageView, len(rows))
	for i, m := range rows {
		rcpt := m.Recipient
		if !pii {
			if m.Channel == "email" {
				rcpt = authz.MaskEmail(rcpt)
			} else {
				rcpt = authz.MaskPhone(rcpt)
			}
		}
		out[i] = messageView{ID: m.ID, Type: m.Type, Channel: m.Channel, Recipient: rcpt, Subject: m.Subject, Status: string(m.Status), Error: m.Error,
			RelatedType: m.RelatedType, RelatedID: m.RelatedID, CreatedAt: m.CreatedAt, SentAt: m.SentAt}
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"data": out})
}

// ---------- push (the caller's devices) ----------

func (s *Service) httpPushConfig(w http.ResponseWriter, r *http.Request) {
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"web_push_key": s.push.VAPIDPublic, "web_push": s.vapid != nil,
		"types": PushTypes})
}

func (s *Service) httpPushDevices(w http.ResponseWriter, r *http.Request) {
	e, _ := caller(r)
	list, err := s.Devices(r.Context(), e.UserID)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"data": list})
}

func (s *Service) httpPushSubscribe(w http.ResponseWriter, r *http.Request) {
	e, _ := caller(r)
	var in SubscribeInput
	if err := httpx.DecodeJSON(w, r, &in, 8<<10); err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	d, err := s.Subscribe(r.Context(), e.UserID, in)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, d)
}

func (s *Service) httpPushUnsubscribe(w http.ResponseWriter, r *http.Request) {
	e, _ := caller(r)
	var in struct {
		Endpoint string     `json:"endpoint"`
		ID       *uuid.UUID `json:"id"`
	}
	if err := httpx.DecodeJSON(w, r, &in, 4<<10); err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	if err := s.Unsubscribe(r.Context(), e.UserID, in.Endpoint, in.ID); err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (s *Service) httpPushPrefs(w http.ResponseWriter, r *http.Request) {
	e, _ := caller(r)
	list, err := s.PushPrefs(r.Context(), e.UserID)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"data": list})
}

func (s *Service) httpSetPushPrefs(w http.ResponseWriter, r *http.Request) {
	e, _ := caller(r)
	var in map[string]bool
	if err := httpx.DecodeJSON(w, r, &in, 8<<10); err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	list, err := s.SetPushPrefs(r.Context(), e.UserID, in)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	httpx.WriteJSON(w, http.StatusOK, map[string]any{"data": list})
}

func (s *Service) httpPushTest(w http.ResponseWriter, r *http.Request) {
	e, _ := caller(r)
	if err := s.TestPush(r.Context(), e.UserID); err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	w.WriteHeader(http.StatusAccepted)
}
