// Package tenancy resolves which store a request belongs to and carries that
// StoreContext through the request. Tenant DB access itself is db.TenantDB.
package tenancy

import (
	"context"
	"log/slog"

	"github.com/google/uuid"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/trace"

	"github.com/sooquna/sooquna/internal/platform/otel"
)

// Status is the store lifecycle state (stores.status).
type Status string

const (
	StatusProvisioning Status = "provisioning"
	StatusTrial        Status = "trial"
	StatusActive       Status = "active"
	StatusPaused       Status = "paused" // merchant paused plan
	StatusFrozen       Status = "frozen" // unpaid bill
	StatusClosed       Status = "closed" // retained 90 days, then purged
)

var transitions = map[Status][]Status{
	StatusProvisioning: {StatusTrial, StatusActive, StatusClosed},
	StatusTrial:        {StatusActive, StatusPaused, StatusFrozen, StatusClosed},
	StatusActive:       {StatusPaused, StatusFrozen, StatusClosed},
	StatusPaused:       {StatusActive, StatusFrozen, StatusClosed},
	StatusFrozen:       {StatusActive, StatusClosed},
	StatusClosed:       {},
}

func (s Status) Valid() bool {
	_, ok := transitions[s]
	return ok
}

// CanTransitionTo reports whether the lifecycle allows s -> next.
func (s Status) CanTransitionTo(next Status) bool {
	for _, t := range transitions[s] {
		if t == next {
			return true
		}
	}
	return false
}

// StorefrontMode is what the storefront shows for a store's status.
type StorefrontMode int

const (
	StorefrontUnavailable StorefrontMode = iota // 404: provisioning or closed
	StorefrontOpen
	StorefrontOpeningSoon // paused
	StorefrontPassword    // frozen
)

// AdminAccess is how much of the admin a store's status allows.
type AdminAccess int

const (
	AdminNone         AdminAccess = iota // closed
	AdminFull                            // trial, active
	AdminReadMostly                      // paused
	AdminBillingOnly                     // frozen
	AdminProvisioning                    // wizard progress screen only
)

// StoreContext is the cached, request-scoped view of a store.
type StoreContext struct {
	ID            uuid.UUID `json:"id"`
	Handle        string    `json:"handle"`
	Name          string    `json:"name"`
	Status        Status    `json:"status"`
	CellID        string    `json:"cell_id"`
	Currency      string    `json:"currency"`
	Timezone      string    `json:"timezone"`
	PrimaryLocale string    `json:"primary_locale"`
	OrgID         uuid.UUID `json:"org_id"`
	Development   bool      `json:"is_development"`
	Country       string    `json:"country"` // ISO 3166-1 alpha-2
	// PrimaryHost is where the storefront lives ("" before provisioning);
	// other hosts redirect to it.
	PrimaryHost string `json:"primary_host"`
	// NoRedirectHosts serve the store as they are (market domains, domains
	// set not to redirect, 22 §1).
	NoRedirectHosts []string `json:"no_redirect_hosts,omitempty"`
}

func (sc StoreContext) StorefrontMode() StorefrontMode {
	switch sc.Status {
	case StatusTrial, StatusActive:
		return StorefrontOpen
	case StatusPaused:
		return StorefrontOpeningSoon
	case StatusFrozen:
		return StorefrontPassword
	default:
		return StorefrontUnavailable
	}
}

func (sc StoreContext) AdminAccess() AdminAccess {
	switch sc.Status {
	case StatusTrial, StatusActive:
		return AdminFull
	case StatusPaused:
		return AdminReadMostly
	case StatusFrozen:
		return AdminBillingOnly
	case StatusProvisioning:
		return AdminProvisioning
	default:
		return AdminNone
	}
}

type ctxKey struct{}

// NewContext attaches sc to ctx and tags logs and the current span with store_id.
func NewContext(ctx context.Context, sc StoreContext) context.Context {
	trace.SpanFromContext(ctx).SetAttributes(attribute.String("store_id", sc.ID.String()))
	ctx = otel.WithLogAttrs(ctx, slog.String("store_id", sc.ID.String()))
	return context.WithValue(ctx, ctxKey{}, sc)
}

// FromContext returns the request's store, set by the tenancy middleware.
func FromContext(ctx context.Context) (StoreContext, bool) {
	sc, ok := ctx.Value(ctxKey{}).(StoreContext)
	return sc, ok
}
