// Package pos is the point of sale (specs-v2/39): devices registered to a
// location with a pairing code, staff signing in on them with a PIN, the
// till's catalog and customers, selling (online and offline), shifts and
// cash, receipts and returns.
//
// Auth: a device holds a long-lived device token (only its hash is stored,
// found before the store is known through pos_device_by_token). A staff
// member signs in on the device with their PIN and gets a short session
// token bound to that device. Requests then run as that staff member, with
// their own permissions in the store, limited to the device's location.
package pos

import (
	"context"
	"errors"
	"log/slog"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sooquna/sooquna/internal/audit"
	"github.com/sooquna/sooquna/internal/authz"
	"github.com/sooquna/sooquna/internal/billing"
	"github.com/sooquna/sooquna/internal/customers"
	"github.com/sooquna/sooquna/internal/giftcards"
	"github.com/sooquna/sooquna/internal/identity"
	"github.com/sooquna/sooquna/internal/invoices"
	"github.com/sooquna/sooquna/internal/media"
	"github.com/sooquna/sooquna/internal/orders"
	"github.com/sooquna/sooquna/internal/platform/crypto"
	"github.com/sooquna/sooquna/internal/platform/db"
	"github.com/sooquna/sooquna/internal/platform/errs"
	"github.com/sooquna/sooquna/internal/platform/ids"
	"github.com/sooquna/sooquna/internal/tenancy"
)

const (
	pairingTTL   = 15 * time.Minute
	sessionTTL   = 12 * time.Hour
	maxPINErrors = 5
	pinLockout   = 5 * time.Minute
)

var (
	ErrDevice       = errs.Unauthenticated("pos_device", "This device isn't registered. Pair it again from the admin.")
	ErrSession      = errs.Unauthenticated("pos_session", "Sign in with your PIN.")
	ErrPairing      = errs.Invalid("pos_pairing_code", "That pairing code isn't valid or has expired. Make a new one in the admin.")
	ErrWrongPIN     = errs.Unauthenticated("pos_pin", "Wrong PIN.")
	ErrLocked       = errs.RateLimited("pos_pin_locked", "Too many wrong PINs. Try again in a few minutes.", pinLockout)
	ErrNotFound     = errs.NotFound("pos_not_found", "Not found.")
	ErrNoShift      = errs.Conflict("pos_no_shift", "Open a shift first.")
	ErrShiftOpen    = errs.Conflict("pos_shift_open", "This device already has an open shift.")
	ErrPlanLocation = errs.Forbidden("pos_plan_limit", "Your plan's POS locations are all in use. Upgrade to sell at another location.")
)

func fieldErr(field, code, msg string) error {
	return errs.Invalid("invalid_"+code, msg, errs.FieldError{Field: field, Code: code, Message: msg})
}

type Service struct {
	platform  *pgxpool.Pool // the device and pairing lookups (before the store is known)
	tdb       *db.TenantDB
	stores    *tenancy.Resolver
	authz     *authz.Service
	ids       *identity.Service
	orders    *orders.Service
	giftcards *giftcards.Service
	customers *customers.Service
	media     *media.Service
	billing   *billing.Service
	invoices  *invoices.Service
	pins      *identity.Hasher
	log       *slog.Logger
	now       func() time.Time
}

func NewService(platform *pgxpool.Pool, tdb *db.TenantDB, stores *tenancy.Resolver, az *authz.Service, idsvc *identity.Service, ord *orders.Service,
	gc *giftcards.Service, cust *customers.Service, ms *media.Service, bill *billing.Service, inv *invoices.Service, argon identity.Argon2Params,
	log *slog.Logger) *Service {
	return &Service{platform: platform, tdb: tdb, stores: stores, authz: az, ids: idsvc, orders: ord, giftcards: gc, customers: cust, media: ms, billing: bill, invoices: inv,
		pins: identity.NewHasher(argon), log: log, now: time.Now}
}

func (s *Service) SetClock(now func() time.Time) { s.now = now }

// ---------- request context ----------

// Device is the registered device a request comes from.
type Device struct {
	StoreID    uuid.UUID `json:"store_id"`
	ID         uuid.UUID `json:"id"`
	Name       string    `json:"name"`
	LocationID uuid.UUID `json:"location_id"`
	Location   string    `json:"location_name"`
}

// Staff is the staff member signed in on the device.
type Staff struct {
	UserID    uuid.UUID `json:"user_id"`
	Name      string    `json:"name"`
	SessionID uuid.UUID `json:"session_id"`
}

type ctxKey int

const (
	deviceKey ctxKey = iota
	staffKey
)

func DeviceFrom(ctx context.Context) (Device, bool) {
	d, ok := ctx.Value(deviceKey).(Device)
	return d, ok
}

func StaffFrom(ctx context.Context) (Staff, bool) {
	st, ok := ctx.Value(staffKey).(Staff)
	return st, ok
}

func (s *Service) inStore(ctx context.Context, fn func(tx db.TenantTx) error) error {
	sc, _ := tenancy.FromContext(ctx)
	return s.tdb.WithStore(ctx, sc.ID, fn)
}

// device finds a device by its token (before the store is known).
func (s *Service) device(ctx context.Context, token string) (Device, error) {
	if token == "" || len(token) > 200 {
		return Device{}, ErrDevice
	}
	var d Device
	err := s.platform.QueryRow(ctx, `SELECT store_id, id FROM pos_device_by_token($1)`, crypto.HashToken(token)).Scan(&d.StoreID, &d.ID)
	if errors.Is(err, pgx.ErrNoRows) {
		return Device{}, ErrDevice
	}
	if err != nil {
		return Device{}, err
	}
	err = s.tdb.WithStore(ctx, d.StoreID, func(tx db.TenantTx) error {
		return tx.QueryRow(ctx, `UPDATE pos_devices d SET last_seen_at = now() FROM locations l
			WHERE d.id = $1 AND l.store_id = d.store_id AND l.id = d.location_id RETURNING d.name, d.location_id, l.name`, d.ID).
			Scan(&d.Name, &d.LocationID, &d.Location)
	})
	return d, err
}

// staffContext runs as the staff member on the device: the store, their
// permissions limited to the device's location, and the audit actor.
func (s *Service) staffContext(ctx context.Context, d Device, st Staff) (context.Context, error) {
	sc, err := s.stores.ByID(ctx, d.StoreID)
	if err != nil {
		return ctx, err
	}
	eff, err := s.authz.Effective(ctx, d.StoreID, st.UserID)
	if errors.Is(err, authz.ErrNotMember) {
		return ctx, ErrSession
	}
	if err != nil {
		return ctx, err
	}
	if !eff.Has(authz.PosAccess) {
		return ctx, errs.Forbidden("pos_no_access", "You don't have access to the point of sale. Ask the store owner to add it to your role.")
	}
	if eff.LocationIDs != nil && !containsID(eff.LocationIDs, d.LocationID) {
		return ctx, errs.Forbidden("pos_location", "You can't sell at this location.")
	}
	eff.LocationIDs = []uuid.UUID{d.LocationID}
	ctx = tenancy.NewContext(ctx, sc)
	ctx = authz.WithEffective(ctx, eff)
	ctx = audit.WithActor(ctx, audit.Actor{Type: "user", ID: st.UserID.String(), Name: st.Name})
	ctx = context.WithValue(ctx, deviceKey, d)
	return context.WithValue(ctx, staffKey, st), nil
}

func containsID(list []uuid.UUID, id uuid.UUID) bool {
	for _, x := range list {
		if x == id {
			return true
		}
	}
	return false
}

// session finds the staff session on the device.
func (s *Service) session(ctx context.Context, d Device, token string) (Staff, error) {
	if token == "" || len(token) > 200 {
		return Staff{}, ErrSession
	}
	var st Staff
	err := s.tdb.WithStore(ctx, d.StoreID, func(tx db.TenantTx) error {
		return tx.QueryRow(ctx, `SELECT id, user_id FROM pos_sessions WHERE token_hash = $1 AND device_id = $2 AND ended_at IS NULL AND expires_at > now()`,
			crypto.HashToken(token), d.ID).Scan(&st.SessionID, &st.UserID)
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return Staff{}, ErrSession
	}
	if err != nil {
		return Staff{}, err
	}
	u, err := s.ids.UserByID(ctx, st.UserID)
	if err != nil {
		return Staff{}, ErrSession
	}
	st.Name = firstNonEmpty(u.Name, u.Email)
	return st, nil
}

func firstNonEmpty(v ...string) string {
	for _, x := range v {
		if strings.TrimSpace(x) != "" {
			return x
		}
	}
	return ""
}

// ---------- pairing ----------

// pairingAlphabet: no 0/O, 1/I/L, so codes read aloud and type cleanly.
const pairingAlphabet = "23456789ABCDEFGHJKMNPQRSTUVWXYZ"

func newPairingCode() string {
	b := crypto.RandomBytes(8)
	out := make([]byte, 0, 9)
	for i, c := range b {
		if i == 4 {
			out = append(out, '-')
		}
		out = append(out, pairingAlphabet[int(c)%len(pairingAlphabet)])
	}
	return string(out)
}

func normalizeCode(c string) string {
	c = strings.ToUpper(strings.ReplaceAll(strings.ReplaceAll(strings.TrimSpace(c), " ", ""), "-", ""))
	if len(c) != 8 {
		return ""
	}
	return c[:4] + "-" + c[4:]
}

type PairingCode struct {
	Code       string    `json:"code"`
	ExpiresAt  time.Time `json:"expires_at"`
	LocationID uuid.UUID `json:"location_id"`
	Name       string    `json:"name"`
}

// CreatePairingCode (admin): a code to register a device at a location.
func (s *Service) CreatePairingCode(ctx context.Context, locationID uuid.UUID, name string) (PairingCode, error) {
	if err := authz.Require(ctx, authz.PosManage); err != nil {
		return PairingCode{}, err
	}
	name = strings.TrimSpace(name)
	if name == "" || len(name) > 100 {
		return PairingCode{}, fieldErr("name", "required", "Name the device (for example, \"Front counter\").")
	}
	sc, _ := tenancy.FromContext(ctx)
	if err := s.checkPlanLocation(ctx, sc.ID, locationID); err != nil {
		return PairingCode{}, err
	}
	code := newPairingCode()
	pc := PairingCode{Code: code, ExpiresAt: s.now().Add(pairingTTL), LocationID: locationID, Name: name}
	e, _ := authz.FromContext(ctx)
	err := s.inStore(ctx, func(tx db.TenantTx) error {
		var active bool
		if err := tx.QueryRow(ctx, `SELECT is_active FROM locations WHERE id = $1`, locationID).Scan(&active); err != nil || !active {
			return fieldErr("location_id", "invalid", "Choose an active location.")
		}
		if _, err := tx.Exec(ctx, `INSERT INTO pos_pairing_codes (store_id, id, location_id, name, code_hash, expires_at, created_by)
			VALUES ($1, $2, $3, $4, $5, $6, $7)`, tx.StoreID(), ids.New(), locationID, name, crypto.HashToken(code), pc.ExpiresAt, e.UserID); err != nil {
			return err
		}
		return audit.Write(ctx, tx, audit.Entry{Action: "pos.pairing_code_created", ResourceType: "location", ResourceID: locationID.String(),
			Metadata: map[string]any{"name": name}})
	})
	return pc, err
}

// checkPlanLocation: the plan's POS locations (29) — a new location counts
// once it has a device.
func (s *Service) checkPlanLocation(ctx context.Context, storeID, locationID uuid.UUID) error {
	limit, err := s.billing.Limit(ctx, storeID, "pos_locations")
	if err != nil {
		return err
	}
	var used int64
	var here bool
	err = s.tdb.WithStore(ctx, storeID, func(tx db.TenantTx) error {
		return tx.QueryRow(ctx, `SELECT count(DISTINCT location_id), coalesce(bool_or(location_id = $1), false) FROM pos_devices WHERE revoked_at IS NULL`, locationID).
			Scan(&used, &here)
	})
	if err != nil {
		return err
	}
	if !here && used >= limit {
		return ErrPlanLocation
	}
	return nil
}

type Registered struct {
	DeviceToken string    `json:"device_token"`
	Device      Device    `json:"device"`
	StoreName   string    `json:"store_name"`
	Currency    string    `json:"currency"`
	Country     string    `json:"country"`
	Locale      string    `json:"locale"`
	Registered  time.Time `json:"registered_at"`
}

// Register: the device enters the pairing code and gets its device token
// (shown once; the device keeps it in secure storage).
func (s *Service) Register(ctx context.Context, code, platform, appVersion string) (Registered, error) {
	code = normalizeCode(code)
	if code == "" {
		return Registered{}, ErrPairing
	}
	var storeID, pairID uuid.UUID
	err := s.platform.QueryRow(ctx, `SELECT store_id, id FROM pos_pairing_by_code($1)`, crypto.HashToken(code)).Scan(&storeID, &pairID)
	if errors.Is(err, pgx.ErrNoRows) {
		return Registered{}, ErrPairing
	}
	if err != nil {
		return Registered{}, err
	}
	sc, err := s.stores.ByID(ctx, storeID)
	if err != nil {
		return Registered{}, err
	}
	token := crypto.NewToken()
	out := Registered{DeviceToken: token, StoreName: sc.Name, Currency: sc.Currency, Country: sc.Country, Locale: sc.PrimaryLocale, Registered: s.now()}
	ctx = tenancy.NewContext(ctx, sc)
	ctx = audit.WithActor(ctx, audit.Actor{Type: "system", Name: "POS device"})
	err = s.tdb.WithStore(ctx, storeID, func(tx db.TenantTx) error {
		var loc uuid.UUID
		var name string
		var by *uuid.UUID
		err := tx.QueryRow(ctx, `UPDATE pos_pairing_codes SET used_at = now() WHERE id = $1 AND used_at IS NULL AND expires_at > now()
			RETURNING location_id, name, created_by`, pairID).Scan(&loc, &name, &by)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrPairing
		}
		if err != nil {
			return err
		}
		id := ids.New()
		if _, err := tx.Exec(ctx, `INSERT INTO pos_devices (store_id, id, location_id, name, device_token_hash, platform, app_version, created_by, last_seen_at)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8, now())`, tx.StoreID(), id, loc, name, crypto.HashToken(token), clip(platform, 30), clip(appVersion, 30), by); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `UPDATE pos_pairing_codes SET device_id = $2 WHERE id = $1`, pairID, id); err != nil {
			return err
		}
		out.Device = Device{StoreID: storeID, ID: id, Name: name, LocationID: loc}
		if err := tx.QueryRow(ctx, `SELECT name FROM locations WHERE id = $1`, loc).Scan(&out.Device.Location); err != nil {
			return err
		}
		return audit.Write(ctx, tx, audit.Entry{Action: "pos.device_registered", ResourceType: "pos_device", ResourceID: id.String(),
			Metadata: map[string]any{"name": name, "location_id": loc, "platform": clip(platform, 30)}})
	})
	return out, err
}

func clip(s string, n int) string {
	s = strings.TrimSpace(s)
	if len(s) > n {
		return s[:n]
	}
	return s
}

// ---------- staff PINs and sessions ----------

// SetPIN sets the signed-in staff member's own POS PIN (4–6 digits), or
// another member's with pos.manage.
func (s *Service) SetPIN(ctx context.Context, userID uuid.UUID, pin string) error {
	e, ok := authz.FromContext(ctx)
	if !ok {
		return authz.ErrForbidden
	}
	if userID != e.UserID {
		if err := authz.Require(ctx, authz.PosManage); err != nil {
			return err
		}
	}
	if len(pin) < 4 || len(pin) > 6 || strings.Trim(pin, "0123456789") != "" {
		return fieldErr("pin", "invalid", "Use 4 to 6 digits.")
	}
	if strings.Count(pin, pin[:1]) == len(pin) || isRun(pin) {
		return fieldErr("pin", "weak", "Choose a PIN that isn't all the same digit or a run like 1234.")
	}
	hash := s.pins.Hash(pin)
	return s.inStore(ctx, func(tx db.TenantTx) error {
		var member bool
		if err := tx.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM store_members WHERE user_id = $1 AND status = 'active')`, userID).Scan(&member); err != nil {
			return err
		}
		if !member {
			return ErrNotFound
		}
		if _, err := tx.Exec(ctx, `INSERT INTO pos_staff_pins (store_id, user_id, pin_hash) VALUES ($1, $2, $3)
			ON CONFLICT (store_id, user_id) DO UPDATE SET pin_hash = $3, failed_attempts = 0, locked_until = NULL, updated_at = now()`,
			tx.StoreID(), userID, hash); err != nil {
			return err
		}
		// A new PIN signs them out of every device.
		if _, err := tx.Exec(ctx, `UPDATE pos_sessions SET ended_at = now() WHERE user_id = $1 AND ended_at IS NULL`, userID); err != nil {
			return err
		}
		return audit.Write(ctx, tx, audit.Entry{Action: "pos.pin_set", ResourceType: "staff", ResourceID: userID.String()})
	})
}

// RemovePIN (pos.manage): the member can't sign in on POS devices.
func (s *Service) RemovePIN(ctx context.Context, userID uuid.UUID) error {
	if err := authz.Require(ctx, authz.PosManage); err != nil {
		return err
	}
	return s.inStore(ctx, func(tx db.TenantTx) error {
		if _, err := tx.Exec(ctx, `DELETE FROM pos_staff_pins WHERE user_id = $1`, userID); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `UPDATE pos_sessions SET ended_at = now() WHERE user_id = $1 AND ended_at IS NULL`, userID); err != nil {
			return err
		}
		return audit.Write(ctx, tx, audit.Entry{Action: "pos.pin_removed", ResourceType: "staff", ResourceID: userID.String()})
	})
}

// StaffMember is someone who can sign in on the device.
type StaffMember struct {
	UserID uuid.UUID `json:"user_id"`
	Name   string    `json:"name"`
}

// SignInList: the members with a PIN and POS access (the device's sign-in
// screen); names only.
func (s *Service) SignInList(ctx context.Context, d Device) ([]StaffMember, error) {
	var list []StaffMember
	err := s.tdb.WithStore(ctx, d.StoreID, func(tx db.TenantTx) error {
		rows, err := tx.Query(ctx, `SELECT p.user_id FROM pos_staff_pins p JOIN store_members m ON m.store_id = p.store_id AND m.user_id = p.user_id
			WHERE m.status = 'active'`)
		if err != nil {
			return err
		}
		uids, err := pgx.CollectRows(rows, pgx.RowTo[uuid.UUID])
		if err != nil {
			return err
		}
		for _, uid := range uids {
			if _, err := s.staffContext(ctx, d, Staff{UserID: uid}); err != nil {
				continue // no POS access, or not at this location
			}
			u, err := s.ids.UserByID(ctx, uid)
			if err != nil {
				continue
			}
			list = append(list, StaffMember{UserID: uid, Name: firstNonEmpty(u.Name, u.Email)})
		}
		return nil
	})
	if list == nil {
		list = []StaffMember{}
	}
	return list, err
}

type Session struct {
	Token     string      `json:"session_token"`
	ExpiresAt time.Time   `json:"expires_at"`
	Staff     StaffMember `json:"staff"`
	// Permissions at the till: what the app shows (discounts, refunds, cash).
	Permissions []authz.Permission `json:"permissions"`
}

// StartSession checks the PIN and signs the staff member in on the device.
func (s *Service) StartSession(ctx context.Context, d Device, userID uuid.UUID, pin string) (Session, error) {
	sctx, err := s.staffContext(ctx, d, Staff{UserID: userID})
	if err != nil {
		return Session{}, err
	}
	u, err := s.ids.UserByID(ctx, userID)
	if err != nil {
		return Session{}, ErrNotFound
	}
	st := Staff{UserID: userID, Name: firstNonEmpty(u.Name, u.Email)}
	var out Session
	var wrong, locked bool
	err = s.tdb.WithStore(sctx, d.StoreID, func(tx db.TenantTx) error {
		var hash string
		var failed int
		var until *time.Time
		err := tx.QueryRow(ctx, `SELECT pin_hash, failed_attempts, locked_until FROM pos_staff_pins WHERE user_id = $1 FOR UPDATE`, userID).
			Scan(&hash, &failed, &until)
		if errors.Is(err, pgx.ErrNoRows) {
			s.pins.VerifyDummy(pin)
			wrong = true
			return nil
		}
		if err != nil {
			return err
		}
		if until != nil && until.After(s.now()) {
			locked = true
			return nil
		}
		ok, _, err := s.pins.Verify(pin, hash)
		if err != nil {
			return err
		}
		if !ok {
			wrong = true
			failed++
			var lock *time.Time
			if failed >= maxPINErrors {
				t := s.now().Add(pinLockout)
				lock, failed = &t, 0
			}
			_, err := tx.Exec(ctx, `UPDATE pos_staff_pins SET failed_attempts = $2, locked_until = $3 WHERE user_id = $1`, userID, failed, lock)
			return err
		}
		if _, err := tx.Exec(ctx, `UPDATE pos_staff_pins SET failed_attempts = 0, locked_until = NULL WHERE user_id = $1`, userID); err != nil {
			return err
		}
		token := crypto.NewToken()
		out = Session{Token: token, ExpiresAt: s.now().Add(sessionTTL), Staff: StaffMember{UserID: userID, Name: st.Name}}
		st.SessionID = ids.New()
		if _, err := tx.Exec(ctx, `INSERT INTO pos_sessions (store_id, id, device_id, user_id, token_hash, expires_at) VALUES ($1, $2, $3, $4, $5, $6)`,
			tx.StoreID(), st.SessionID, d.ID, userID, crypto.HashToken(token), out.ExpiresAt); err != nil {
			return err
		}
		return audit.Write(audit.WithActor(sctx, audit.Actor{Type: "user", ID: userID.String(), Name: st.Name}), tx, audit.Entry{
			Action: "pos.signed_in", ResourceType: "pos_device", ResourceID: d.ID.String()})
	})
	switch {
	case err != nil:
		return Session{}, err
	case locked:
		return Session{}, ErrLocked
	case wrong:
		return Session{}, ErrWrongPIN
	}
	e, _ := authz.FromContext(sctx)
	out.Permissions = e.Permissions
	return out, nil
}

// EndSession signs the staff member out of the device.
func (s *Service) EndSession(ctx context.Context) error {
	st, _ := StaffFrom(ctx)
	return s.inStore(ctx, func(tx db.TenantTx) error {
		_, err := tx.Exec(ctx, `UPDATE pos_sessions SET ended_at = now() WHERE id = $1`, st.SessionID)
		if err != nil {
			return err
		}
		return audit.Write(ctx, tx, audit.Entry{Action: "pos.signed_out", ResourceType: "pos_device", ResourceID: deviceID(ctx).String()})
	})
}

func deviceID(ctx context.Context) uuid.UUID {
	d, _ := DeviceFrom(ctx)
	return d.ID
}

// ---------- devices (admin) ----------

type DeviceView struct {
	ID          uuid.UUID      `json:"id"`
	Name        string         `json:"name"`
	LocationID  uuid.UUID      `json:"location_id"`
	Location    string         `json:"location_name"`
	Platform    string         `json:"platform"`
	AppVersion  string         `json:"app_version"`
	Settings    map[string]any `json:"settings"`
	LastSeenAt  *time.Time     `json:"last_seen_at"`
	RevokedAt   *time.Time     `json:"revoked_at"`
	CreatedAt   time.Time      `json:"created_at"`
	OpenShiftID *uuid.UUID     `json:"open_shift_id"`
}

func (s *Service) Devices(ctx context.Context) ([]DeviceView, error) {
	if err := authz.Require(ctx, authz.PosManage); err != nil {
		return nil, err
	}
	var out []DeviceView
	err := s.inStore(ctx, func(tx db.TenantTx) error {
		rows, err := tx.Query(ctx, `SELECT d.id, d.name, d.location_id, l.name, d.platform, d.app_version, d.settings, d.last_seen_at, d.revoked_at, d.created_at,
			(SELECT sh.id FROM pos_shifts sh WHERE sh.device_id = d.id AND sh.closed_at IS NULL)
			FROM pos_devices d JOIN locations l ON l.store_id = d.store_id AND l.id = d.location_id ORDER BY d.revoked_at IS NOT NULL, l.name, d.name`)
		if err != nil {
			return err
		}
		out, err = pgx.CollectRows(rows, func(r pgx.CollectableRow) (DeviceView, error) {
			var v DeviceView
			return v, r.Scan(&v.ID, &v.Name, &v.LocationID, &v.Location, &v.Platform, &v.AppVersion, &v.Settings, &v.LastSeenAt, &v.RevokedAt,
				&v.CreatedAt, &v.OpenShiftID)
		})
		return err
	})
	if out == nil {
		out = []DeviceView{}
	}
	return out, err
}

type DeviceInput struct {
	Name     *string         `json:"name"`
	Settings *map[string]any `json:"settings"`
}

// UpdateDevice renames a device or changes its settings (receipt printer…).
func (s *Service) UpdateDevice(ctx context.Context, id uuid.UUID, in DeviceInput) error {
	if err := authz.Require(ctx, authz.PosManage); err != nil {
		return err
	}
	return s.inStore(ctx, func(tx db.TenantTx) error {
		if in.Name != nil {
			n := strings.TrimSpace(*in.Name)
			if n == "" || len(n) > 100 {
				return fieldErr("name", "required", "Name the device.")
			}
			if _, err := tx.Exec(ctx, `UPDATE pos_devices SET name = $2 WHERE id = $1`, id, n); err != nil {
				return err
			}
		}
		if in.Settings != nil {
			if _, err := tx.Exec(ctx, `UPDATE pos_devices SET settings = $2 WHERE id = $1`, id, cleanSettings(*in.Settings)); err != nil {
				return err
			}
		}
		return audit.Write(ctx, tx, audit.Entry{Action: "pos.device_updated", ResourceType: "pos_device", ResourceID: id.String()})
	})
}

// cleanSettings keeps the known device settings.
func cleanSettings(in map[string]any) map[string]any {
	out := map[string]any{}
	for _, k := range []string{"printer_kind", "printer_address", "paper_width", "tips_enabled", "tip_percents", "cash_drawer", "print_automatically"} {
		if v, ok := in[k]; ok {
			out[k] = v
		}
	}
	return out
}

// RevokeDevice: the device can't be used any more (lost, replaced).
func (s *Service) RevokeDevice(ctx context.Context, id uuid.UUID) error {
	if err := authz.Require(ctx, authz.PosManage); err != nil {
		return err
	}
	return s.inStore(ctx, func(tx db.TenantTx) error {
		tag, err := tx.Exec(ctx, `UPDATE pos_devices SET revoked_at = now() WHERE id = $1 AND revoked_at IS NULL`, id)
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 {
			return ErrNotFound
		}
		if _, err := tx.Exec(ctx, `UPDATE pos_sessions SET ended_at = now() WHERE device_id = $1 AND ended_at IS NULL`, id); err != nil {
			return err
		}
		return audit.Write(ctx, tx, audit.Entry{Action: "pos.device_revoked", ResourceType: "pos_device", ResourceID: id.String()})
	})
}

// PINs lists who has a POS PIN (admin).
type PINRow struct {
	UserID    uuid.UUID `json:"user_id"`
	UpdatedAt time.Time `json:"updated_at"`
	Locked    bool      `json:"locked"`
}

func (s *Service) PINs(ctx context.Context) ([]PINRow, error) {
	if err := authz.Require(ctx, authz.PosManage); err != nil {
		return nil, err
	}
	var out []PINRow
	err := s.inStore(ctx, func(tx db.TenantTx) error {
		rows, err := tx.Query(ctx, `SELECT user_id, updated_at, coalesce(locked_until > now(), false) FROM pos_staff_pins ORDER BY updated_at`)
		if err != nil {
			return err
		}
		out, err = pgx.CollectRows(rows, func(r pgx.CollectableRow) (PINRow, error) {
			var p PINRow
			return p, r.Scan(&p.UserID, &p.UpdatedAt, &p.Locked)
		})
		return err
	})
	if out == nil {
		out = []PINRow{}
	}
	return out, err
}

// isRun: consecutive digits up or down (1234, 98765).
func isRun(pin string) bool {
	up, down := true, true
	for i := 1; i < len(pin); i++ {
		up = up && pin[i] == pin[i-1]+1
		down = down && pin[i] == pin[i-1]-1
	}
	return up || down
}
