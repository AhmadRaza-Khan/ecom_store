package migrate

import (
	"context"
	"fmt"
	"strings"

	"github.com/jackc/pgx/v5"
)

// GlobalTablesWithStoreID lists non-tenant tables that legitimately carry a
// store_id column (specs 02 §6). Adding to this list needs review: these tables
// are only reachable through sooquna_platform or SECURITY DEFINER lookups.
var GlobalTablesWithStoreID = map[string]bool{
	"domains_index": true, // hostname -> store routing (02)
	// Platform-owned records about a store, managed by Sooquna (05, 29), never
	// merchant-editable data:
	"subscriptions":         true,
	"collaborator_requests": true,
	"store_transfers":       true,
	"partner_referrals":     true,
	"partner_earnings":      true,
	"user_store_visits":     true,
	// Mixes per-store and global (store_id NULL) rows; platform-managed (23).
	"suppressions": true,
	// Trust & safety signals, read and reviewed by Sooquna staff only (31).
	"trust_flags": true,
	// Platform billing (29): Sooquna's invoices, payments and checkouts for a
	// store, its billing timeline and usage snapshots, and credits. Only
	// sooquna_platform has grants on them.
	"billing_credits":   true,
	"platform_invoices": true,
	"platform_payments": true,
	"billing_checkouts": true,
	"billing_events":    true,
	"usage_records":     true,
	// Ops console records about a store (31): only sooquna_platform (ops-api)
	// has any grant on them; the app roles can't even read them. They keep a
	// tenant_isolation policy as a second layer.
	"impersonation_sessions": true,
	"store_notes":            true,
	"aup_enforcements":       true,
	"store_deletions":        true,
	// Theme store reviews (specs-v2/47): public, one per store and theme,
	// written through the theme store service; only sooquna_platform has
	// grants on them.
	"theme_store_reviews": true,
	// App function runs that failed or were slow (specs-v2/43), for the app's
	// developer: written and read through sooquna_platform only, no input kept.
	"app_function_runs": true,
	// App Store reviews (specs-v2/43): public, one per store and app, written
	// through the apps service; only sooquna_platform has grants on them.
	"app_reviews": true,
}

type RLSViolation struct {
	Table  string
	Reason string
}

func (v RLSViolation) String() string { return v.Table + ": " + v.Reason }

// CheckRLS reports every public table with a store_id column that lacks ENABLE +
// FORCE row level security and a tenant_isolation policy (USING and WITH CHECK)
// keyed on app.store_id. CI fails the build on any violation (specs 02 §3).
func CheckRLS(ctx context.Context, conn interface {
	Query(context.Context, string, ...any) (pgx.Rows, error)
}) ([]RLSViolation, error) {
	rows, err := conn.Query(ctx, `
		SELECT c.relname, c.relrowsecurity, c.relforcerowsecurity,
		       coalesce(pg_get_expr(p.polqual, p.polrelid), ''),
		       coalesce(pg_get_expr(p.polwithcheck, p.polrelid), ''),
		       p.polcmd::text, coalesce(p.polpermissive, true),
		       (SELECT count(*) FROM pg_policy o
		         WHERE o.polrelid = c.oid AND o.polname <> 'tenant_isolation' AND o.polpermissive),
		       c.relispartition,
		       has_table_privilege('sooquna_app', c.oid, 'SELECT,INSERT,UPDATE,DELETE')
		         OR has_table_privilege('sooquna_readonly', c.oid, 'SELECT')
		  FROM pg_class c
		  JOIN pg_namespace n ON n.oid = c.relnamespace AND n.nspname = 'public'
		  JOIN pg_attribute a ON a.attrelid = c.oid AND a.attname = 'store_id' AND NOT a.attisdropped
		  LEFT JOIN pg_policy p ON p.polrelid = c.oid AND p.polname = 'tenant_isolation'
		 WHERE c.relkind IN ('r', 'p')
		 ORDER BY c.relname`)
	if err != nil {
		return nil, fmt.Errorf("rls lint: %w", err)
	}
	defer rows.Close()

	var out []RLSViolation
	for rows.Next() {
		var table, using, check string
		var cmd *string
		var enabled, forced, permissive, partition, appAccess bool
		var otherPermissive int
		if err := rows.Scan(&table, &enabled, &forced, &using, &check, &cmd, &permissive, &otherPermissive, &partition, &appAccess); err != nil {
			return nil, fmt.Errorf("rls lint: %w", err)
		}
		if GlobalTablesWithStoreID[table] {
			continue
		}
		add := func(reason string) { out = append(out, RLSViolation{Table: table, Reason: reason}) }
		// Partitions are reached through their RLS-protected parent; the app
		// roles must have no direct access to them (RLS is not inherited).
		if partition {
			if appAccess {
				add("partition is directly accessible to app roles (REVOKE ALL; access via the parent only)")
			}
			continue
		}
		if !enabled {
			add("ROW LEVEL SECURITY not enabled")
		}
		if !forced {
			add("ROW LEVEL SECURITY not forced (FORCE ROW LEVEL SECURITY)")
		}
		if otherPermissive > 0 {
			// Permissive policies are OR'ed: any extra one can widen access past tenant_isolation.
			add("has other PERMISSIVE policies; additional policies must be AS RESTRICTIVE")
		}
		switch {
		case cmd == nil:
			add("missing tenant_isolation policy")
		case !permissive:
			add("tenant_isolation must be PERMISSIVE (a lone RESTRICTIVE policy denies everything)")
		case *cmd != "*":
			add("tenant_isolation policy must apply to ALL commands")
		default:
			if !isTenantExpr(using) {
				add("tenant_isolation USING must compare store_id with app.store_id, got: " + using)
			}
			if !isTenantExpr(check) {
				add("tenant_isolation WITH CHECK must compare store_id with app.store_id, got: " + check)
			}
		}
	}
	return out, rows.Err()
}

func isTenantExpr(expr string) bool {
	return strings.Contains(expr, "store_id =") && strings.Contains(expr, "current_setting('app.store_id'")
}
