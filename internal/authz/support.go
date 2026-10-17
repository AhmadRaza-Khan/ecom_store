package authz

import (
	"context"
	"errors"
	"net/http"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sooquna/sooquna/internal/audit"
	"github.com/sooquna/sooquna/internal/platform/db"
	"github.com/sooquna/sooquna/internal/platform/errs"
	"github.com/sooquna/sooquna/internal/platform/httpx"
	"github.com/sooquna/sooquna/internal/tenancy"
)

// Support is a Sooquna support session acting in a store as one of its
// staff (specs 31 "Login as store staff"). The ops console starts it with a
// reason and ticket, for 30 minutes, read-only unless a second operator
// approved writing. Every request runs as the staff member's access, the
// activity log names Sooquna support, and the admin shows a banner.
type Support struct {
	SessionID uuid.UUID `json:"session_id"`
	Operator  string    `json:"operator"` // first name shown to the merchant
	Mode      string    `json:"mode"`     // read | write
	ExpiresAt time.Time `json:"expires_at"`
}

func (s Support) Writable() bool { return s.Mode == "write" }

type supportKey struct{}

// WithSupport marks the request as a support session (set by the ops
// console's API before the admin routes run; never from a client header).
func WithSupport(ctx context.Context, s Support) context.Context {
	return context.WithValue(ctx, supportKey{}, s)
}

func SupportFrom(ctx context.Context) (Support, bool) {
	s, ok := ctx.Value(supportKey{}).(Support)
	return s, ok
}

var (
	ErrSupportReadOnly = errs.Forbidden("support_read_only", "This support session is read-only.")
	ErrSupportDenied   = errs.Forbidden("support_access_denied", "The store doesn't allow support access, or the session has ended.")
	ErrSupportStepUp   = errs.Forbidden("support_not_allowed", "Support sessions can't do this. Ask the store owner.")
)

// Support access settings (store_settings.support_access).
const (
	SupportAccessDefault = "default" // allowed on trial and development stores
	SupportAccessAllowed = "allowed"
	SupportAccessDenied  = "denied"
)

// SupportAccessAllowed is the merchant's opt-in: on by default while the
// store is on trial (or a development store), and whatever the owner chose
// otherwise.
func SupportAccessAllowedFor(setting string, status tenancy.Status, development bool) bool {
	switch setting {
	case SupportAccessAllowed:
		return true
	case SupportAccessDenied:
		return false
	default:
		return development || status == tenancy.StatusTrial || status == tenancy.StatusProvisioning
	}
}

// SupportAccessSetting reads a store's choice.
func SupportAccessSetting(ctx context.Context, tx db.TenantTx) (string, error) {
	var v string
	err := tx.QueryRow(ctx, `SELECT support_access FROM store_settings`).Scan(&v)
	if errors.Is(err, pgx.ErrNoRows) {
		return SupportAccessDefault, nil
	}
	return v, err
}

// loadSupport validates a support session for the store and turns the
// effective access into support's.
func (s *Service) loadSupport(ctx context.Context, sc tenancy.StoreContext, e *Effective, sup Support) error {
	if time.Now().After(sup.ExpiresAt) {
		return ErrSupportDenied
	}
	var setting string
	if err := s.tdb.WithStore(ctx, sc.ID, func(tx db.TenantTx) error {
		var err error
		setting, err = SupportAccessSetting(ctx, tx)
		return err
	}); err != nil {
		return err
	}
	// The owner can withdraw access mid-session: it ends at once.
	if !SupportAccessAllowedFor(setting, sc.Status, sc.Development) {
		return ErrSupportDenied
	}
	e.Support = &sup
	return nil
}

func supportActor(ctx context.Context, e Effective) audit.Actor {
	a := audit.ActorFrom(ctx)
	a.Type, a.ID, a.Name = "ops", e.Support.SessionID.String(), "Sooquna support ("+e.Support.Operator+") as "+e.ActorName
	return a
}

// supportGuard runs in every admin route: support sessions are read-only
// unless approved for writing, and never make step-up changes (payments,
// staff, apps, ownership): those stay with the merchant. Reading those
// settings is fine; that's most of troubleshooting.
func supportGuard(w http.ResponseWriter, r *http.Request, mutating bool, d Decl) bool {
	e, ok := FromContext(r.Context())
	if !ok || e.Support == nil {
		return true
	}
	if mutating && d.Permission != "" && StepUp[d.Permission] {
		httpx.WriteError(w, r, ErrSupportStepUp)
		return false
	}
	if mutating && !e.Support.Writable() {
		httpx.WriteError(w, r, ErrSupportReadOnly)
		return false
	}
	return true
}

// SupportAccess is the owner's support-access choice and what it means now.
type SupportAccess struct {
	Setting string `json:"setting"` // default | allowed | denied
	Allowed bool   `json:"allowed"` // whether Sooquna support can open a session now
}

func (s *Service) SupportAccess(ctx context.Context) (SupportAccess, error) {
	sc, _ := tenancy.FromContext(ctx)
	var out SupportAccess
	err := s.tdb.WithStore(ctx, sc.ID, func(tx db.TenantTx) error {
		var err error
		out.Setting, err = SupportAccessSetting(ctx, tx)
		return err
	})
	out.Allowed = SupportAccessAllowedFor(out.Setting, sc.Status, sc.Development)
	return out, err
}

// SetSupportAccess is owner-only: it decides who outside the team may see the store.
func (s *Service) SetSupportAccess(ctx context.Context, setting string) (SupportAccess, error) {
	e, _ := FromContext(ctx)
	if !e.Owner() || e.Support != nil {
		return SupportAccess{}, ErrOwnerOnly
	}
	if setting != SupportAccessDefault && setting != SupportAccessAllowed && setting != SupportAccessDenied {
		return SupportAccess{}, errs.Invalid("invalid_setting", "Choose default, allowed or denied.",
			errs.FieldError{Field: "setting", Code: "invalid", Message: "Choose default, allowed or denied."})
	}
	sc, _ := tenancy.FromContext(ctx)
	err := s.tdb.WithStore(ctx, sc.ID, func(tx db.TenantTx) error {
		before, err := SupportAccessSetting(ctx, tx)
		if err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO store_settings (store_id, support_access) VALUES ($1, $2)
			ON CONFLICT (store_id) DO UPDATE SET support_access = excluded.support_access`, sc.ID, setting); err != nil {
			return err
		}
		return audit.Write(ctx, tx, audit.Entry{Action: "store.support_access_changed", ResourceType: "store", ResourceID: sc.ID.String(),
			Changes: map[string]audit.Change{"support_access": {From: before, To: setting}}})
	})
	if err != nil {
		return SupportAccess{}, err
	}
	return s.SupportAccess(ctx)
}

func (s *Service) httpSupportAccess(w http.ResponseWriter, r *http.Request) {
	out, err := s.SupportAccess(r.Context())
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	ok(w, http.StatusOK, out)
}

func (s *Service) httpSetSupportAccess(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Setting string `json:"setting"`
	}
	if err := httpx.DecodeJSON(w, r, &in, 0); err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	out, err := s.SetSupportAccess(r.Context(), in.Setting)
	if err != nil {
		httpx.WriteError(w, r, err)
		return
	}
	ok(w, http.StatusOK, out)
}
