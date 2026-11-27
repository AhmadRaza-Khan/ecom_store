package notify

// Push notifications to staff devices (specs-v2/44, 23 §6). Every admin
// notification (new order, return requested…) can also go to the phones of
// the staff who see it: the installed admin through Web Push (RFC 8030,
// encrypted per RFC 8291, VAPID per RFC 8292), and the Sooquna merchant app
// through Expo's push service. Push is per device and per notification
// type (user_notification_prefs.push); a few types are on by default.

import (
	"bytes"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"crypto/ecdh"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/hkdf"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/riverqueue/river"

	"github.com/sooquna/sooquna/internal/authz"
	"github.com/sooquna/sooquna/internal/platform/db"
	"github.com/sooquna/sooquna/internal/platform/ids"
	"github.com/sooquna/sooquna/internal/platform/jobs"
)

// PushConfig: VAPID keys for Web Push (generate once: cmd/vapidkeys) and
// an optional Expo access token (Expo's "enhanced security" for push).
type PushConfig struct {
	VAPIDPublic  string `env:"VAPID_PUBLIC_KEY"`  // base64url, uncompressed P-256 point
	VAPIDPrivate string `env:"VAPID_PRIVATE_KEY"` // base64url, 32-byte scalar
	VAPIDSubject string `env:"VAPID_SUBJECT" envDefault:"mailto:support@sooquna.com"`
	ExpoToken    string `env:"EXPO_ACCESS_TOKEN"`
	ExpoURL      string `env:"EXPO_PUSH_URL" envDefault:"https://exp.host/--/api/v2/push/send"`
}

// PushTypes are the notifications a device can get, with their default.
var PushTypes = []struct {
	Type string `json:"type"`
	On   bool   `json:"default"`
}{
	{"new_order", true}, {"whatsapp_order", true}, {"inbox_message", true}, {"return_requested", true},
	{"cod_declined", true}, {"cod_address_change", true}, {"contact_form", true},
	{"order_cancelled_by_customer", true}, {"order_changed_by_customer", true}, {"order_customer_refund", true},
	{"whatsapp_quality", true}, {"whatsapp_limit", true}, {"whatsapp_account", true},
	{"cod_confirmed", false}, {"review_submitted", false}, {"comment_pending", false},
	{"campaign_sent", false}, {"broadcast_sent", false}, {"broadcast_approved", false}, {"broadcast_rejected", false},
	{"domain_connected", false}, {"domain_disconnected", false},
}

func pushDefault(typ string) (on, known bool) {
	for _, t := range PushTypes {
		if t.Type == typ {
			return t.On, true
		}
	}
	return false, false
}

// SetPush configures the push senders.
func (s *Service) SetPush(c PushConfig) {
	s.push = c
	if c.VAPIDPrivate == "" {
		return
	}
	raw, err := base64.RawURLEncoding.DecodeString(strings.TrimRight(c.VAPIDPrivate, "="))
	if err != nil {
		s.log.Error("push: invalid VAPID_PRIVATE_KEY", "error", err)
		return
	}
	key, err := ecdsa.ParseRawPrivateKey(elliptic.P256(), raw)
	if err != nil {
		s.log.Error("push: invalid VAPID_PRIVATE_KEY", "error", err)
		return
	}
	s.vapid = key
	if s.push.VAPIDPublic == "" {
		pub, _ := key.PublicKey.Bytes()
		s.push.VAPIDPublic = base64.RawURLEncoding.EncodeToString(pub)
	}
}

// PushMessage is a push without an in-app notification (e.g. a WhatsApp
// message: the inbox already shows it).
type PushMessage struct {
	Type       string
	UserID     *uuid.UUID       // nil: every staff member holding Permission
	Permission authz.Permission //
	Title      string
	Body       string
	Link       string // admin path, e.g. /inbox?c=…
}

// PushArgs sends one notification to the devices of the staff who get it.
type PushArgs struct {
	jobs.Store
	NotificationID *uuid.UUID   `json:"notification_id,omitempty"`
	Message        *PushMessage `json:"message,omitempty"`
}

func (PushArgs) Kind() string { return "notify.push" }
func (PushArgs) InsertOpts() river.InsertOpts {
	return river.InsertOpts{MaxAttempts: 3, Queue: river.QueueDefault}
}

// Push queues a push without an in-app notification, in tx.
func (s *Service) Push(ctx context.Context, tx db.TenantTx, m PushMessage) error {
	if s.jobs == nil {
		return nil
	}
	_, err := jobs.InsertForStore(ctx, s.jobs, tx, PushArgs{Store: jobs.Store{ID: tx.StoreID()}, Message: &m}, nil)
	return err
}

func (s *Service) queuePush(ctx context.Context, tx db.TenantTx, id uuid.UUID) error {
	if s.jobs == nil {
		return nil
	}
	var n int
	if err := tx.QueryRow(ctx, `SELECT count(*) FROM push_subscriptions`).Scan(&n); err != nil || n == 0 {
		return err // nobody has a device: no job
	}
	_, err := jobs.InsertForStore(ctx, s.jobs, tx, PushArgs{Store: jobs.Store{ID: tx.StoreID()}, NotificationID: &id}, nil)
	return err
}

type PushWorker struct {
	river.WorkerDefaults[PushArgs]
	Notify *Service
}

func (w *PushWorker) Work(ctx context.Context, j *river.Job[PushArgs]) error {
	return w.Notify.deliverPush(ctx, j.Args)
}

type pushSub struct {
	id                                  uuid.UUID
	user                                uuid.UUID
	provider, endpoint, p256dh, authKey string
}

// payload is what a device gets: the service worker and the app show it.
type pushPayload struct {
	Title string `json:"title"`
	Body  string `json:"body,omitempty"`
	Link  string `json:"link,omitempty"` // admin path
	Type  string `json:"type"`
	Store string `json:"store_id"`
	Tag   string `json:"tag,omitempty"`
}

func (s *Service) deliverPush(ctx context.Context, a PushArgs) error {
	var m PushMessage
	var tag string
	if err := s.tdb.WithStore(ctx, a.ID, func(tx db.TenantTx) error {
		if a.Message != nil {
			m = *a.Message
			return nil
		}
		var vars []byte
		var perm string
		err := tx.QueryRow(ctx, `SELECT type, user_id, title, body, link, permission, vars FROM admin_notifications WHERE id = $1`, *a.NotificationID).
			Scan(&m.Type, &m.UserID, &m.Title, &m.Body, &m.Link, &perm, &vars)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		m.Permission, tag = authz.Permission(perm), a.NotificationID.String()
		var v map[string]string
		if err == nil && json.Unmarshal(vars, &v) == nil && len(v) > 0 {
			locale := "en"
			if sc, err := s.storeInfo(ctx, a.ID); err == nil {
				locale = sc
			}
			args := make([]string, 0, len(v)*2)
			for k, x := range v {
				args = append(args, k, x)
			}
			if key := m.Type + ".title"; Messages.T(locale, key) != key {
				m.Title = Messages.T(locale, key, args...)
			}
		}
		return err
	}); err != nil || m.Type == "" {
		return err
	}
	users, err := s.pushRecipients(ctx, a.ID, m)
	if err != nil || len(users) == 0 {
		return err
	}
	var subs []pushSub
	if err := s.tdb.WithStore(ctx, a.ID, func(tx db.TenantTx) error {
		rows, err := tx.Query(ctx, `SELECT p.id, p.user_id, p.provider, p.endpoint, p.p256dh, p.auth FROM push_subscriptions p
			WHERE p.user_id = ANY($1) AND coalesce((SELECT u.push FROM user_notification_prefs u WHERE u.user_id = p.user_id AND u.type = $2), $3)`,
			users, m.Type, defaultOn(m.Type))
		if err != nil {
			return err
		}
		subs, err = pgx.CollectRows(rows, func(r pgx.CollectableRow) (pushSub, error) {
			var x pushSub
			return x, r.Scan(&x.id, &x.user, &x.provider, &x.endpoint, &x.p256dh, &x.authKey)
		})
		return err
	}); err != nil {
		return err
	}
	p := pushPayload{Title: m.Title, Body: m.Body, Link: adminPath(m.Link), Type: m.Type, Store: a.ID.String(), Tag: tag}
	var expo []pushSub
	for _, sub := range subs {
		switch sub.provider {
		case "webpush":
			s.pushResult(ctx, a.ID, sub.id, s.sendWebPush(ctx, sub, p))
		case "expo":
			expo = append(expo, sub)
		}
	}
	if len(expo) > 0 {
		for i, err := range s.sendExpo(ctx, expo, p) {
			s.pushResult(ctx, a.ID, expo[i].id, err)
		}
	}
	return nil
}

func defaultOn(typ string) bool {
	if typ == "test" { // the caller asked for it
		return true
	}
	on, _ := pushDefault(typ)
	return on
}

// adminPath turns an admin link (absolute or a path) into a path.
func adminPath(link string) string {
	if u, err := url.Parse(link); err == nil && u.IsAbs() {
		out := u.Path
		if u.RawQuery != "" {
			out += "?" + u.RawQuery
		}
		return out
	}
	return link
}

func (s *Service) pushRecipients(ctx context.Context, storeID uuid.UUID, m PushMessage) ([]uuid.UUID, error) {
	if m.UserID != nil {
		return []uuid.UUID{*m.UserID}, nil
	}
	if s.authz == nil {
		return nil, nil
	}
	return s.authz.MembersWith(ctx, storeID, m.Permission)
}

var errGone = errors.New("push: subscription gone")

// pushResult forgets dead devices and counts failures.
func (s *Service) pushResult(ctx context.Context, storeID, subID uuid.UUID, err error) {
	q := `UPDATE push_subscriptions SET last_used_at = now(), failures = 0 WHERE id = $1`
	switch {
	case errors.Is(err, errGone):
		q = `DELETE FROM push_subscriptions WHERE id = $1`
	case err != nil:
		q = `UPDATE push_subscriptions SET failures = failures + 1 WHERE id = $1`
		s.log.InfoContext(ctx, "push failed", "error", err)
	}
	if e := s.tdb.WithStore(ctx, storeID, func(tx db.TenantTx) error {
		if _, err := tx.Exec(ctx, q, subID); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `DELETE FROM push_subscriptions WHERE id = $1 AND failures >= 10`, subID)
		return err
	}); e != nil {
		s.log.WarnContext(ctx, "push bookkeeping", "error", e)
	}
}

func (s *Service) storeInfo(ctx context.Context, storeID uuid.UUID) (string, error) {
	if s.stores == nil {
		return "en", nil
	}
	info, err := s.info(ctx, storeID)
	if err != nil {
		return "en", err
	}
	return cmpStr(info.Locale, "en"), nil
}

// ---------- Web Push ----------

var pushClient = &http.Client{Timeout: 10 * time.Second}

// SetPushHTTPClient replaces the client push services are called with (tests).
func (s *Service) SetPushHTTPClient(c *http.Client) { s.pushHTTP = c }

func (s *Service) pushDo(req *http.Request) (*http.Response, error) {
	if s.pushHTTP != nil {
		return s.pushHTTP.Do(req)
	}
	return pushClient.Do(req)
}

func (s *Service) sendWebPush(ctx context.Context, sub pushSub, p pushPayload) error {
	if s.vapid == nil {
		return errors.New("push: VAPID keys not configured")
	}
	body, err := json.Marshal(p)
	if err != nil {
		return err
	}
	msg, err := encryptWebPush(body, sub.p256dh, sub.authKey)
	if err != nil {
		return errGone // keys we can't use: the browser must subscribe again
	}
	u, err := url.Parse(sub.endpoint)
	if err != nil || u.Scheme != "https" {
		return errGone
	}
	jwt, err := vapidJWT(s.vapid, u.Scheme+"://"+u.Host, s.push.VAPIDSubject, time.Now())
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, sub.endpoint, bytes.NewReader(msg)) //nolint:gosec // the browser's push service URL (https), stored when it subscribed
	if err != nil {
		return err
	}
	req.Header.Set("Content-Encoding", "aes128gcm")
	req.Header.Set("Content-Type", "application/octet-stream")
	req.Header.Set("TTL", "86400")
	req.Header.Set("Urgency", "high")
	req.Header.Set("Authorization", "vapid t="+jwt+", k="+s.push.VAPIDPublic)
	res, err := s.pushDo(req)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(res.Body, 4096))
	switch {
	case res.StatusCode == http.StatusNotFound || res.StatusCode == http.StatusGone:
		return errGone
	case res.StatusCode >= 300:
		return fmt.Errorf("push: %s answered %d", u.Host, res.StatusCode)
	}
	return nil
}

// encryptWebPush encrypts a message for a browser subscription (RFC 8291,
// aes128gcm, one record).
func encryptWebPush(plain []byte, p256dh, authSecret string) ([]byte, error) {
	b64 := func(s string) ([]byte, error) {
		return base64.RawURLEncoding.DecodeString(strings.TrimRight(strings.NewReplacer("+", "-", "/", "_").Replace(s), "="))
	}
	uaRaw, err := b64(p256dh)
	if err != nil {
		return nil, err
	}
	secret, err := b64(authSecret)
	if err != nil || len(secret) != 16 {
		return nil, errors.New("push: bad auth secret")
	}
	uaPub, err := ecdh.P256().NewPublicKey(uaRaw)
	if err != nil {
		return nil, err
	}
	asPriv, err := ecdh.P256().GenerateKey(rand.Reader)
	if err != nil {
		return nil, err
	}
	shared, err := asPriv.ECDH(uaPub)
	if err != nil {
		return nil, err
	}
	asRaw := asPriv.PublicKey().Bytes()
	prkKey, err := hkdf.Extract(sha256.New, shared, secret)
	if err != nil {
		return nil, err
	}
	ikm, err := hkdf.Expand(sha256.New, prkKey, "WebPush: info\x00"+string(uaRaw)+string(asRaw), 32)
	if err != nil {
		return nil, err
	}
	salt := make([]byte, 16)
	if _, err := rand.Read(salt); err != nil {
		return nil, err
	}
	prk, err := hkdf.Extract(sha256.New, ikm, salt)
	if err != nil {
		return nil, err
	}
	cek, err := hkdf.Expand(sha256.New, prk, "Content-Encoding: aes128gcm\x00", 16)
	if err != nil {
		return nil, err
	}
	nonce, err := hkdf.Expand(sha256.New, prk, "Content-Encoding: nonce\x00", 12)
	if err != nil {
		return nil, err
	}
	block, err := aes.NewCipher(cek)
	if err != nil {
		return nil, err
	}
	gcm, err := cipher.NewGCM(block)
	if err != nil {
		return nil, err
	}
	sealed := gcm.Seal(nil, nonce, append(slices.Clone(plain), 0x02), nil) // 0x02: the last record
	var out bytes.Buffer
	out.Write(salt)
	_ = binary.Write(&out, binary.BigEndian, uint32(4096))
	out.WriteByte(65) // the length of an uncompressed P-256 point (asRaw)
	out.Write(asRaw)
	out.Write(sealed)
	return out.Bytes(), nil
}

// vapidJWT signs the push service's audience (RFC 8292, ES256).
func vapidJWT(key *ecdsa.PrivateKey, aud, sub string, now time.Time) (string, error) {
	enc := base64.RawURLEncoding
	head := enc.EncodeToString([]byte(`{"typ":"JWT","alg":"ES256"}`))
	claims, err := json.Marshal(map[string]any{"aud": aud, "exp": now.Add(12 * time.Hour).Unix(), "sub": sub})
	if err != nil {
		return "", err
	}
	unsigned := head + "." + enc.EncodeToString(claims)
	h := sha256.Sum256([]byte(unsigned))
	r, sv, err := ecdsa.Sign(rand.Reader, key, h[:])
	if err != nil {
		return "", err
	}
	sig := make([]byte, 64)
	r.FillBytes(sig[:32])
	sv.FillBytes(sig[32:])
	return unsigned + "." + enc.EncodeToString(sig), nil
}

// ---------- Expo (the merchant app) ----------

func (s *Service) sendExpo(ctx context.Context, subs []pushSub, p pushPayload) []error {
	errsOut := make([]error, len(subs))
	msgs := make([]map[string]any, len(subs))
	for i, sub := range subs {
		m := map[string]any{"to": sub.endpoint, "title": p.Title, "body": p.Body, "priority": "high", "channelId": "default",
			"data": map[string]string{"link": p.Link, "type": p.Type, "store_id": p.Store}}
		if p.Type == "new_order" {
			m["sound"], m["channelId"] = "cha_ching.wav", "orders" // the app's new-order sound
		} else {
			m["sound"] = "default"
		}
		msgs[i] = m
	}
	raw, err := json.Marshal(msgs)
	if err != nil {
		return fill(errsOut, err)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, s.push.ExpoURL, bytes.NewReader(raw))
	if err != nil {
		return fill(errsOut, err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	if s.push.ExpoToken != "" {
		req.Header.Set("Authorization", "Bearer "+s.push.ExpoToken)
	}
	res, err := s.pushDo(req)
	if err != nil {
		return fill(errsOut, err)
	}
	defer res.Body.Close()
	var out struct {
		Data []struct {
			Status  string `json:"status"`
			Message string `json:"message"`
			Details struct {
				Error string `json:"error"`
			} `json:"details"`
		} `json:"data"`
	}
	if res.StatusCode >= 300 || json.NewDecoder(io.LimitReader(res.Body, 1<<20)).Decode(&out) != nil {
		return fill(errsOut, fmt.Errorf("push: expo answered %d", res.StatusCode))
	}
	for i := range subs {
		if i >= len(out.Data) {
			break
		}
		switch d := out.Data[i]; {
		case d.Status == "ok":
		case d.Details.Error == "DeviceNotRegistered":
			errsOut[i] = errGone
		default:
			errsOut[i] = errors.New("push: expo: " + cmpStr(d.Message, d.Details.Error))
		}
	}
	return errsOut
}

func fill(out []error, err error) []error {
	for i := range out {
		out[i] = err
	}
	return out
}

// ---------- devices and preferences (the signed-in staff member) ----------

// PushDevice is a device that gets pushes.
type PushDevice struct {
	ID         uuid.UUID  `json:"id"`
	Platform   string     `json:"platform"`
	Provider   string     `json:"provider"`
	DeviceName string     `json:"device_name"`
	AppVersion string     `json:"app_version"`
	LastUsedAt *time.Time `json:"last_used_at"`
	CreatedAt  time.Time  `json:"created_at"`
}

type SubscribeInput struct {
	Platform string `json:"platform"` // web | ios | android
	Provider string `json:"provider"` // webpush | expo
	Endpoint string `json:"endpoint"` // the push service URL, or the Expo push token
	Keys     struct {
		P256dh string `json:"p256dh"`
		Auth   string `json:"auth"`
	} `json:"keys"`
	AppVersion string `json:"app_version"`
	DeviceName string `json:"device_name"`
}

func (in *SubscribeInput) validate() error {
	in.Endpoint, in.DeviceName = strings.TrimSpace(in.Endpoint), strings.TrimSpace(in.DeviceName)
	if len(in.DeviceName) > 120 {
		in.DeviceName = in.DeviceName[:120]
	}
	if len(in.AppVersion) > 32 {
		in.AppVersion = in.AppVersion[:32]
	}
	switch in.Provider {
	case "webpush":
		u, err := url.Parse(in.Endpoint)
		if err != nil || u.Scheme != "https" || u.Host == "" || len(in.Endpoint) > 1024 || in.Keys.P256dh == "" || in.Keys.Auth == "" ||
			len(in.Keys.P256dh) > 200 || len(in.Keys.Auth) > 100 {
			return pushErr("endpoint", "This browser's push subscription isn't valid.")
		}
		in.Platform = "web"
	case "expo":
		expo := strings.HasPrefix(in.Endpoint, "ExponentPushToken[") || strings.HasPrefix(in.Endpoint, "ExpoPushToken[")
		if !expo || len(in.Endpoint) > 200 {
			return pushErr("endpoint", "This isn't an Expo push token.")
		}
		if in.Platform != "ios" && in.Platform != "android" {
			return pushErr("platform", "Choose ios or android.")
		}
	default:
		return pushErr("provider", "Choose webpush or expo.")
	}
	return nil
}

// Subscribe registers the caller's device in this store (again: refreshed).
func (s *Service) Subscribe(ctx context.Context, userID uuid.UUID, in SubscribeInput) (PushDevice, error) {
	if err := in.validate(); err != nil {
		return PushDevice{}, err
	}
	var d PushDevice
	err := s.tdb.WithStore(ctx, storeOf(ctx), func(tx db.TenantTx) error {
		return tx.QueryRow(ctx, `INSERT INTO push_subscriptions (store_id, id, user_id, platform, provider, endpoint, p256dh, auth, app_version, device_name)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10)
			ON CONFLICT (store_id, endpoint) DO UPDATE SET user_id = $3, platform = $4, provider = $5, p256dh = $7, auth = $8, app_version = $9,
			  device_name = $10, failures = 0
			RETURNING id, platform, provider, device_name, app_version, last_used_at, created_at`,
			tx.StoreID(), ids.New(), userID, in.Platform, in.Provider, in.Endpoint, in.Keys.P256dh, in.Keys.Auth, in.AppVersion, in.DeviceName).
			Scan(&d.ID, &d.Platform, &d.Provider, &d.DeviceName, &d.AppVersion, &d.LastUsedAt, &d.CreatedAt)
	})
	return d, err
}

// Unsubscribe forgets one of the caller's devices (by endpoint or id).
func (s *Service) Unsubscribe(ctx context.Context, userID uuid.UUID, endpoint string, id *uuid.UUID) error {
	return s.tdb.WithStore(ctx, storeOf(ctx), func(tx db.TenantTx) error {
		_, err := tx.Exec(ctx, `DELETE FROM push_subscriptions WHERE user_id = $1 AND (endpoint = $2 OR id = $3)`, userID, endpoint, id)
		return err
	})
}

// Devices lists the caller's devices in this store.
func (s *Service) Devices(ctx context.Context, userID uuid.UUID) ([]PushDevice, error) {
	out := []PushDevice{}
	err := s.tdb.WithStore(ctx, storeOf(ctx), func(tx db.TenantTx) error {
		rows, err := tx.Query(ctx, `SELECT id, platform, provider, device_name, app_version, last_used_at, created_at FROM push_subscriptions
			WHERE user_id = $1 ORDER BY created_at DESC`, userID)
		if err != nil {
			return err
		}
		out, err = pgx.CollectRows(rows, func(r pgx.CollectableRow) (PushDevice, error) {
			var d PushDevice
			return d, r.Scan(&d.ID, &d.Platform, &d.Provider, &d.DeviceName, &d.AppVersion, &d.LastUsedAt, &d.CreatedAt)
		})
		return err
	})
	return out, err
}

// PushPref is one notification type's push switch for the caller.
type PushPref struct {
	Type string `json:"type"`
	Push bool   `json:"push"`
}

func (s *Service) PushPrefs(ctx context.Context, userID uuid.UUID) ([]PushPref, error) {
	out := make([]PushPref, 0, len(PushTypes))
	err := s.tdb.WithStore(ctx, storeOf(ctx), func(tx db.TenantTx) error {
		rows, err := tx.Query(ctx, `SELECT type, push FROM user_notification_prefs WHERE user_id = $1`, userID)
		if err != nil {
			return err
		}
		set := map[string]bool{}
		for rows.Next() {
			var t string
			var on bool
			if err := rows.Scan(&t, &on); err != nil {
				rows.Close()
				return err
			}
			set[t] = on
		}
		rows.Close()
		for _, t := range PushTypes {
			on, ok := set[t.Type]
			if !ok {
				on = t.On
			}
			out = append(out, PushPref{Type: t.Type, Push: on})
		}
		return rows.Err()
	})
	return out, err
}

func (s *Service) SetPushPrefs(ctx context.Context, userID uuid.UUID, in map[string]bool) ([]PushPref, error) {
	for t := range in {
		if _, ok := pushDefault(t); !ok {
			return nil, pushErr("type", "Unknown notification type "+t+".")
		}
	}
	if err := s.tdb.WithStore(ctx, storeOf(ctx), func(tx db.TenantTx) error {
		for t, on := range in {
			if _, err := tx.Exec(ctx, `INSERT INTO user_notification_prefs (store_id, user_id, type, push) VALUES ($1, $2, $3, $4)
				ON CONFLICT (store_id, user_id, type) DO UPDATE SET push = $4`, tx.StoreID(), userID, t, on); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		return nil, err
	}
	return s.PushPrefs(ctx, userID)
}

// TestPush sends a test notification to the caller's devices.
func (s *Service) TestPush(ctx context.Context, userID uuid.UUID) error {
	return s.tdb.WithStore(ctx, storeOf(ctx), func(tx db.TenantTx) error {
		return s.Push(ctx, tx, PushMessage{Type: "test", UserID: &userID, Title: "Sooquna", Body: Messages.T("en", "push.test_body"), Link: "/"})
	})
}

func pushErr(field, msg string) error {
	return waFieldErr(field, msg)
}
