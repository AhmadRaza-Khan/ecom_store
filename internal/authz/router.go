package authz

import (
	"log/slog"
	"net/http"
	"sort"
	"strings"
	"sync"

	"github.com/go-chi/chi/v5"
	"github.com/go-chi/chi/v5/middleware"

	"github.com/sooquna/sooquna/internal/audit"
	"github.com/sooquna/sooquna/internal/identity"
	"github.com/sooquna/sooquna/internal/platform/errs"
	"github.com/sooquna/sooquna/internal/platform/httpx"
	"github.com/sooquna/sooquna/internal/tenancy"
)

// Decl is the access declaration every Admin API route must make (deny by
// default; specs 03 §1). Exactly one of the access fields is set.
type Decl struct {
	Permission    Permission // store routes: required permission
	AnyMember     bool       // store routes open to every member (e.g. /me/permissions)
	Authenticated bool       // non-store routes: any signed-in user (e.g. accept invitation)
	Public        bool       // no authentication (public catalog data, e.g. plans)
	// NoAudit marks a mutating route that intentionally writes no store audit row
	// (it audits elsewhere, e.g. platform events). Needs a reason in Why.
	NoAudit bool
	Why     string
}

func (d Decl) valid() bool {
	n := 0
	if d.Permission != "" {
		n++
	}
	if d.AnyMember {
		n++
	}
	if d.Authenticated {
		n++
	}
	if d.Public {
		n++
	}
	return n == 1 && (d.Permission == "" || d.Permission.Valid()) && (!d.NoAudit || d.Why != "")
}

// Registry records route declarations; the coverage test compares it with the
// routes actually mounted.
type Registry struct {
	mu    sync.Mutex
	decls map[string]Decl
}

func NewRegistry() *Registry { return &Registry{decls: map[string]Decl{}} }

func key(method, pattern string) string { return method + " " + pattern }

// Lookup returns the declaration of a mounted route.
func (r *Registry) Lookup(method, pattern string) (Decl, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	d, ok := r.decls[key(method, pattern)]
	return d, ok
}

// Routes lists declared routes (for docs and tests), sorted.
func (r *Registry) Routes() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make([]string, 0, len(r.decls))
	for k := range r.decls {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// Router registers declared routes on a chi router mounted at prefix.
type Router struct {
	r      chi.Router
	prefix string
	reg    *Registry
	ids    *identity.Service
	log    *slog.Logger
	filter RouteFilter
}

func (r *Registry) Router(cr chi.Router, prefix string, ids *identity.Service, log *slog.Logger) *Router {
	return &Router{r: cr, prefix: strings.TrimRight(prefix, "/"), reg: r, ids: ids, log: log}
}

// RouteFilter decides which declared routes a filtered router mounts (the
// public Admin API mounts a subset of the store routes) and may add
// middleware that runs before the declaration is enforced.
type RouteFilter func(method, pattern string, d Decl) (mw []func(http.Handler) http.Handler, ok bool)

// FilteredRouter is a Router that mounts only the routes f accepts.
func (r *Registry) FilteredRouter(cr chi.Router, prefix string, ids *identity.Service, log *slog.Logger, f RouteFilter) *Router {
	rt := r.Router(cr, prefix, ids, log)
	rt.filter = f
	return rt
}

func (rt *Router) Get(p string, d Decl, h http.HandlerFunc)    { rt.handle(http.MethodGet, p, d, h) }
func (rt *Router) Post(p string, d Decl, h http.HandlerFunc)   { rt.handle(http.MethodPost, p, d, h) }
func (rt *Router) Patch(p string, d Decl, h http.HandlerFunc)  { rt.handle(http.MethodPatch, p, d, h) }
func (rt *Router) Put(p string, d Decl, h http.HandlerFunc)    { rt.handle(http.MethodPut, p, d, h) }
func (rt *Router) Delete(p string, d Decl, h http.HandlerFunc) { rt.handle(http.MethodDelete, p, d, h) }

func (rt *Router) handle(method, pattern string, d Decl, h http.HandlerFunc) {
	if !d.valid() {
		panic("authz: invalid route declaration for " + method + " " + rt.prefix + pattern)
	}
	mw := make([]func(http.Handler) http.Handler, 0, 2)
	if rt.filter != nil {
		var ok bool
		if mw, ok = rt.filter(method, pattern, d); !ok {
			return
		}
	}
	rt.reg.mu.Lock()
	rt.reg.decls[key(method, rt.prefix+pattern)] = d
	rt.reg.mu.Unlock()
	rt.r.With(append(mw, rt.enforce(method, d))...).Method(method, pattern, h)
}

// enforce checks the declaration before the handler runs (services check
// again: defence in depth), and verifies mutating routes wrote an audit row.
func (rt *Router) enforce(method string, d Decl) func(http.Handler) http.Handler {
	mutating := method != http.MethodGet && method != http.MethodHead
	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			ctx := r.Context()
			if !supportGuard(w, r, mutating, d) {
				return
			}
			if !frozenGuard(w, r, mutating, d) {
				return
			}
			if d.Permission != "" {
				if err := Require(ctx, d.Permission); err != nil {
					httpx.WriteError(w, r, err)
					return
				}
				if StepUp[d.Permission] {
					if err := RequireStepUp(ctx, rt.ids); err != nil {
						httpx.WriteError(w, r, err)
						return
					}
				}
			}
			if d.AnyMember {
				if _, ok := FromContext(ctx); !ok {
					httpx.WriteError(w, r, ErrForbidden)
					return
				}
			}
			if !mutating || d.NoAudit {
				next.ServeHTTP(w, r)
				return
			}
			ctx = audit.WithCounter(ctx)
			ww := middleware.NewWrapResponseWriter(w, r.ProtoMajor)
			next.ServeHTTP(ww, r.WithContext(ctx))
			if ww.Status() < 300 && audit.Count(ctx) == 0 {
				rt.log.ErrorContext(ctx, "mutating admin route succeeded without an audit event",
					slog.String("route", method+" "+chi.RouteContext(ctx).RoutePattern()))
			}
		})
	}
}

// ErrStoreFrozen: a frozen store's admin is billing-only (specs 29 §2).
var ErrStoreFrozen = errs.Forbidden("store_frozen", "Your store is frozen for an unpaid bill. Pay it in Settings > Billing to keep working.")

// frozenGuard: in a store frozen for an unpaid bill, only billing changes;
// everything else can still be looked at.
func frozenGuard(w http.ResponseWriter, r *http.Request, mutating bool, d Decl) bool {
	if !mutating || d.Permission == "" || d.Permission == BillingView || d.Permission == BillingManage {
		return true
	}
	if sc, ok := tenancy.FromContext(r.Context()); ok && sc.AdminAccess() == tenancy.AdminBillingOnly {
		httpx.WriteError(w, r, ErrStoreFrozen)
		return false
	}
	return true
}
